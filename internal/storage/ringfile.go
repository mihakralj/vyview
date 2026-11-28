package storage

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

const (
	pageSize          = 4096
	superblockOffsetA = 0
	superblockOffsetB = pageSize
	catalogOffsetA    = 2 * pageSize           // 8 KiB
	catalogBytes      = 128 * 1024             // 128 KiB (1024 x 128 B descriptors)
	catalogOffsetB    = catalogOffsetA + catalogBytes // 136 KiB
	regionT2Offset    = 1024 * 1024            // 1 MiB exact alignment

	formatVersion  = 1
	maxCatalogCap  = 1024
	catalogRecSize = 128
	maxSeriesCap   = 760
	coreSeriesCap  = 192

	slotHeaderBytes = 128
	slotMagic       = 0x5653 // "VS"
	slotBytesFull   = 12288  // 3 x 4 KiB
	slotBytesLean   = 8192   // 2 x 4 KiB

	flagCleanShutdown = 1 << 0
)

var (
	magicBytes     = [4]byte{'V', 'Y', 'V', 'W'}
	crc32cTable    = crc32.MakeTable(crc32.Castagnoli)
	ErrCorruptFile = errors.New("vyview.ring: no valid superblock found")
	ErrLowDisk     = errors.New("vyview.ring: insufficient free disk space (< 20% headroom)")
)

type Profile uint32

const (
	ProfileFull    Profile = 1
	ProfileLean    Profile = 2
	ProfileCompact Profile = 3
)

func ParseProfile(name string) Profile {
	switch name {
	case "full":
		return ProfileFull
	case "compact":
		return ProfileCompact
	default:
		return ProfileLean
	}
}

func (p Profile) String() string {
	switch p {
	case ProfileFull:
		return "full"
	case ProfileCompact:
		return "compact"
	default:
		return "lean"
	}
}

// Options configures opening or initializing a vyview.ring file.
type Options struct {
	Path          string
	Profile       Profile
	T2Slots       int  // 0 = profile default (20160 for full/lean = 14d, 10080 for compact = 7d)
	SkipSpaceCheck bool // for tests in tempdirs
}

// Aggregate holds one 60-second statistical rollup for a single series.
type Aggregate struct {
	Min   float32
	Avg   float32
	Max   float32
	P95   float32
	Valid bool
}

// SeriesPoint is one time-aligned point returned by ReadRange.
type SeriesPoint struct {
	Timestamp time.Time
	Avg       float64
	Max       float64
	Valid     bool
}

// Health summarizes self-monitoring metrics for System -> Storage & Images.
type Health struct {
	Path           string
	Profile        string
	FileBytes      int64
	SuperblockAOK  bool
	SuperblockBOK  bool
	Generation     uint64
	SeriesCount    int
	SeriesCap      int
	T2SlotsWritten uint64
	T2Capacity     int
	TornSlots      int
	LastFlush      time.Time
	HostWriteBytes uint64
}

type regionDesc struct {
	kind      uint32
	offset    uint64
	length    uint64
	slotBytes uint32
	slotCount uint32
	stepSec   uint32
}

type superblock struct {
	version       uint32
	generation    uint64
	profile       Profile
	maxSeries     uint32
	coreCap       uint32
	flags         uint32
	createdNS     int64
	shutdownNS    int64
	t2            regionDesc
	catalogCRC32C uint32
}

type seriesEntry struct {
	id        uint16
	key       string
	keyHash   uint64
	firstSeen int64
	lastSeen  int64
	active    bool
}

// RingFile manages a single pre-allocated, 4 KiB page-aligned vyview.ring file
// using explicit pread/pwrite (zero mmap) and Castagnoli CRC32C verification.
type RingFile struct {
	mu   sync.RWMutex
	file *os.File
	path string

	sb        superblock
	sbAOK     bool
	sbBOK     bool
	fileBytes int64

	seriesByID  []*seriesEntry
	seriesByKey map[string]uint16

	t2Head    int    // next slot index to write (0..slotCount-1)
	t2Seq     uint64 // last written monotonic slot_seq (0 if empty)
	t2Count   int    // valid slots currently populated (<= slotCount)
	tornSlots int
	lastFlush time.Time

	slotBuf []byte // reused write buffer (slotBytes)
}

// DefaultDataPath auto-detects VyOS's live-boot persistence partition.
// Returns "" if neither VyOS persistence mount exists (e.g. on a developer laptop).
func DefaultDataPath() string {
	for _, base := range []string{"/usr/lib/live/mount/persistence", "/lib/live/mount/persistence"} {
		if info, err := os.Stat(base); err == nil && info.IsDir() {
			return filepath.Join(base, "vyview", "vyview.ring")
		}
	}
	return ""
}

// Open opens an existing vyview.ring (performing O(log N) crash recovery) or
// creates and pre-allocates a new fixed-size file.
func Open(opts Options) (*RingFile, error) {
	if opts.Path == "" {
		return nil, errors.New("vyview.ring: empty path")
	}
	if opts.Profile == 0 {
		opts.Profile = ProfileLean
	}
	if err := os.MkdirAll(filepath.Dir(opts.Path), 0o750); err != nil {
		return nil, err
	}

	info, statErr := os.Stat(opts.Path)
	creating := os.IsNotExist(statErr) || (statErr == nil && info.Size() == 0)

	if creating {
		return createNew(opts)
	}
	if statErr != nil {
		return nil, statErr
	}
	return openExisting(opts.Path, info.Size())
}

func createNew(opts Options) (*RingFile, error) {
	slotBytes := uint32(slotBytesLean)
	if opts.Profile == ProfileFull {
		slotBytes = slotBytesFull
	}
	slotCount := opts.T2Slots
	if slotCount <= 0 {
		if opts.Profile == ProfileCompact {
			slotCount = 10080 // 7 days at 60 s (~79 MiB)
		} else {
			slotCount = 20160 // 14 days at 60 s (~157.5 MiB lean / ~236 MiB full)
		}
	}
	t2Len := uint64(slotBytes) * uint64(slotCount)
	totalSize := int64(regionT2Offset) + int64(t2Len)

	if !opts.SkipSpaceCheck {
		if ok, avail, total := hasSpaceHeadroom(filepath.Dir(opts.Path), uint64(totalSize)); !ok {
			return nil, fmt.Errorf("%w (need %d MiB, avail %d MiB of %d MiB)", ErrLowDisk, totalSize>>20, avail>>20, total>>20)
		}
	}

	f, err := os.OpenFile(opts.Path, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o640)
	if err != nil {
		return nil, err
	}
	if err := preallocateFile(f, totalSize); err != nil {
		_ = f.Close()
		return nil, err
	}

	nowNS := time.Now().UTC().UnixNano()
	rf := &RingFile{
		file:      f,
		path:      opts.Path,
		fileBytes: totalSize,
		sb: superblock{
			version:    formatVersion,
			generation: 1,
			profile:    opts.Profile,
			maxSeries:  maxSeriesCap,
			coreCap:    coreSeriesCap,
			createdNS:  nowNS,
			t2: regionDesc{
				kind:      3,
				offset:    regionT2Offset,
				length:    t2Len,
				slotBytes: slotBytes,
				slotCount: uint32(slotCount),
				stepSec:   60,
			},
		},
		sbAOK:       true,
		sbBOK:       true,
		seriesByKey: make(map[string]uint16),
		slotBuf:     make([]byte, slotBytes),
	}

	if err := rf.writeCatalogLocked(); err != nil {
		_ = f.Close()
		return nil, err
	}
	// Write both Superblock A and B on creation so both mirrors are immediately healthy.
	if err := rf.writeSuperblockAtLocked(superblockOffsetA); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := rf.writeSuperblockAtLocked(superblockOffsetB); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return nil, err
	}
	return rf, nil
}

func openExisting(p string, fileSize int64) (*RingFile, error) {
	f, err := os.OpenFile(p, os.O_RDWR, 0o640)
	if err != nil {
		return nil, err
	}

	sbA, okA := readSuperblockAt(f, superblockOffsetA)
	sbB, okB := readSuperblockAt(f, superblockOffsetB)
	if !okA && !okB {
		_ = f.Close()
		return nil, ErrCorruptFile
	}
	chosen := sbA
	if !okA || (okB && sbB.generation > sbA.generation) {
		chosen = sbB
	}
	if chosen.version != formatVersion || chosen.t2.slotCount == 0 || chosen.t2.slotBytes < slotHeaderBytes {
		_ = f.Close()
		return nil, fmt.Errorf("%w: unsupported version %d or geometry", ErrCorruptFile, chosen.version)
	}
	expectedMin := int64(chosen.t2.offset + chosen.t2.length)
	if fileSize < expectedMin {
		_ = f.Close()
		return nil, fmt.Errorf("%w: truncated file (%d < %d)", ErrCorruptFile, fileSize, expectedMin)
	}

	rf := &RingFile{
		file:        f,
		path:        p,
		sb:          chosen,
		sbAOK:       okA,
		sbBOK:       okB,
		fileBytes:   fileSize,
		seriesByKey: make(map[string]uint16),
		slotBuf:     make([]byte, chosen.t2.slotBytes),
	}

	if err := rf.loadCatalogLocked(); err != nil {
		_ = f.Close()
		return nil, err
	}
	rf.recoverT2HeadLocked()
	return rf, nil
}

// RegisterSeries returns the stable series ID for canonical key (e.g. "iface:eth3:rx_bps"),
// allocating a new catalog entry if needed. Returns (id, true) or (0, false) if catalog is full.
func (rf *RingFile) RegisterSeries(key string, nowSec int64) (uint16, bool, error) {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	return rf.registerSeriesLocked(key, nowSec)
}

func (rf *RingFile) registerSeriesLocked(key string, nowSec int64) (uint16, bool, error) {
	if id, ok := rf.seriesByKey[key]; ok {
		if int(id) < len(rf.seriesByID) && rf.seriesByID[id] != nil {
			rf.seriesByID[id].lastSeen = nowSec
		}
		return id, true, nil
	}
	if len(rf.seriesByID) >= int(rf.sb.maxSeries) {
		return 0, false, nil
	}
	id := uint16(len(rf.seriesByID))
	entry := &seriesEntry{
		id:        id,
		key:       key,
		keyHash:   fnv1a64(key),
		firstSeen: nowSec,
		lastSeen:  nowSec,
		active:    true,
	}
	rf.seriesByID = append(rf.seriesByID, entry)
	rf.seriesByKey[key] = id
	if err := rf.writeCatalogLocked(); err != nil {
		return 0, false, err
	}
	rf.sb.generation++
	rf.sb.flags &^= flagCleanShutdown
	if err := rf.writePingPongSuperblockLocked(); err != nil {
		return 0, false, err
	}
	return id, true, nil
}

// WriteT2Slot writes one 60-second time-major slot to Region 3 and fdatasyncs.
func (rf *RingFile) WriteT2Slot(bucketUnixSec int64, values map[string]Aggregate) error {
	rf.mu.Lock()
	defer rf.mu.Unlock()

	if len(values) == 0 {
		return nil
	}
	// Register any newly discovered series first (sorted for deterministic IDs).
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	resolved := make(map[uint16]Aggregate, len(values))
	for _, k := range keys {
		agg := values[k]
		if !agg.Valid {
			continue
		}
		id, ok, err := rf.registerSeriesLocked(k, bucketUnixSec)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		resolved[id] = agg
	}
	if len(resolved) == 0 {
		return nil
	}

	buf := rf.slotBuf
	clear(buf)
	rf.t2Seq++

	binary.LittleEndian.PutUint16(buf[0:2], slotMagic)
	binary.LittleEndian.PutUint16(buf[2:4], 0) // flags
	// bytes 4..8 reserved for CRC32C
	binary.LittleEndian.PutUint64(buf[8:16], uint64(bucketUnixSec))
	binary.LittleEndian.PutUint64(buf[16:24], rf.t2Seq)

	// Valid bitmap starts at byte 24 (96 bytes = 768 bits)
	for id, agg := range resolved {
		if int(id) >= int(rf.sb.maxSeries) {
			continue
		}
		buf[24+id/8] |= 1 << (id % 8)
		off := rf.seriesOffsetInSlot(int(id))
		if rf.isFullAggSlot(int(id)) {
			binary.LittleEndian.PutUint32(buf[off:off+4], math.Float32bits(agg.Min))
			binary.LittleEndian.PutUint32(buf[off+4:off+8], math.Float32bits(agg.Avg))
			binary.LittleEndian.PutUint32(buf[off+8:off+12], math.Float32bits(agg.Max))
			binary.LittleEndian.PutUint32(buf[off+12:off+16], math.Float32bits(agg.P95))
		} else {
			binary.LittleEndian.PutUint32(buf[off:off+4], math.Float32bits(agg.Avg))
			binary.LittleEndian.PutUint32(buf[off+4:off+8], math.Float32bits(agg.Max))
		}
	}

	checksum := crc32.Checksum(buf[8:], crc32cTable)
	binary.LittleEndian.PutUint32(buf[4:8], checksum)

	slotOff := int64(rf.sb.t2.offset) + int64(rf.t2Head)*int64(rf.sb.t2.slotBytes)
	if _, err := rf.file.WriteAt(buf, slotOff); err != nil {
		return err
	}
	if err := rf.file.Sync(); err != nil {
		return err
	}

	rf.t2Head = (rf.t2Head + 1) % int(rf.sb.t2.slotCount)
	if rf.t2Count < int(rf.sb.t2.slotCount) {
		rf.t2Count++
	}
	rf.lastFlush = time.Now().UTC()
	return nil
}

// ReadRange extracts up to maxBuckets downsampled points for each requested series
// key within [since, until] from persisted T2 slots.
func (rf *RingFile) ReadRange(keys []string, since, until time.Time, maxBuckets int) map[string][]SeriesPoint {
	rf.mu.RLock()
	defer rf.mu.RUnlock()

	out := make(map[string][]SeriesPoint, len(keys))
	if rf.t2Count == 0 || len(keys) == 0 {
		return out
	}

	ids := make(map[string]uint16, len(keys))
	for _, k := range keys {
		if id, ok := rf.seriesByKey[k]; ok {
			ids[k] = id
		}
	}
	if len(ids) == 0 {
		return out
	}

	slotCount := int(rf.sb.t2.slotCount)
	oldestIdx := (rf.t2Head - rf.t2Count + slotCount) % slotCount
	sinceSec := since.Unix()
	untilSec := until.Unix()

	rawByKey := make(map[string][]SeriesPoint, len(ids))
	buf := make([]byte, rf.sb.t2.slotBytes)

	for i := 0; i < rf.t2Count; i++ {
		idx := (oldestIdx + i) % slotCount
		off := int64(rf.sb.t2.offset) + int64(idx)*int64(rf.sb.t2.slotBytes)
		if _, err := rf.file.ReadAt(buf, off); err != nil {
			continue
		}
		ts, _, ok := validateSlot(buf)
		if !ok || ts < sinceSec || ts > untilSec {
			continue
		}
		t := time.Unix(ts, 0).UTC()
		for k, id := range ids {
			if buf[24+id/8]&(1<<(id%8)) == 0 {
				continue
			}
			sOff := rf.seriesOffsetInSlot(int(id))
			var avg, maxV float32
			if rf.isFullAggSlot(int(id)) {
				avg = math.Float32frombits(binary.LittleEndian.Uint32(buf[sOff+4 : sOff+8]))
				maxV = math.Float32frombits(binary.LittleEndian.Uint32(buf[sOff+8 : sOff+12]))
			} else {
				avg = math.Float32frombits(binary.LittleEndian.Uint32(buf[sOff : sOff+4]))
				maxV = math.Float32frombits(binary.LittleEndian.Uint32(buf[sOff+4 : sOff+8]))
			}
			if math.IsNaN(float64(avg)) {
				continue
			}
			rawByKey[k] = append(rawByKey[k], SeriesPoint{
				Timestamp: t,
				Avg:       float64(avg),
				Max:       float64(maxV),
				Valid:     true,
			})
		}
	}

	for k, pts := range rawByKey {
		if maxBuckets > 0 && len(pts) > maxBuckets {
			out[k] = downsamplePoints(pts, maxBuckets)
		} else {
			out[k] = pts
		}
	}
	return out
}

// Health returns storage self-monitoring statistics.
func (rf *RingFile) Health() Health {
	rf.mu.RLock()
	defer rf.mu.RUnlock()
	return Health{
		Path:           rf.path,
		Profile:        rf.sb.profile.String(),
		FileBytes:      rf.fileBytes,
		SuperblockAOK:  rf.sbAOK,
		SuperblockBOK:  rf.sbBOK,
		Generation:     rf.sb.generation,
		SeriesCount:    len(rf.seriesByID),
		SeriesCap:      int(rf.sb.maxSeries),
		T2SlotsWritten: rf.t2Seq,
		T2Capacity:     int(rf.sb.t2.slotCount),
		TornSlots:      rf.tornSlots,
		LastFlush:      rf.lastFlush,
		HostWriteBytes: readSelfWriteBytes(),
	}
}

// Close marks CLEAN_SHUTDOWN in the ping-pong superblock, syncs, and closes the file.
func (rf *RingFile) Close() error {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	if rf.file == nil {
		return nil
	}
	rf.sb.generation++
	rf.sb.flags |= flagCleanShutdown
	rf.sb.shutdownNS = time.Now().UTC().UnixNano()
	_ = rf.writePingPongSuperblockLocked()
	_ = rf.file.Sync()
	err := rf.file.Close()
	rf.file = nil
	return err
}

func (rf *RingFile) isFullAggSlot(id int) bool {
	return rf.sb.profile == ProfileFull || id < int(rf.sb.coreCap)
}

func (rf *RingFile) seriesOffsetInSlot(id int) int {
	if rf.sb.profile == ProfileFull {
		return slotHeaderBytes + id*16
	}
	core := int(rf.sb.coreCap)
	if id < core {
		return slotHeaderBytes + id*16
	}
	return slotHeaderBytes + core*16 + (id-core)*8
}

func (rf *RingFile) writePingPongSuperblockLocked() error {
	off := int64(superblockOffsetA)
	if rf.sb.generation%2 == 0 {
		off = superblockOffsetB
	}
	if err := rf.writeSuperblockAtLocked(off); err != nil {
		return err
	}
	if off == superblockOffsetA {
		rf.sbAOK = true
	} else {
		rf.sbBOK = true
	}
	return nil
}

func (rf *RingFile) writeSuperblockAtLocked(offset int64) error {
	buf := make([]byte, pageSize)
	copy(buf[0:4], magicBytes[:])
	binary.LittleEndian.PutUint32(buf[4:8], rf.sb.version)
	binary.LittleEndian.PutUint64(buf[8:16], rf.sb.generation)
	binary.LittleEndian.PutUint32(buf[16:20], uint32(rf.sb.profile))
	binary.LittleEndian.PutUint32(buf[20:24], rf.sb.maxSeries)
	binary.LittleEndian.PutUint32(buf[24:28], rf.sb.coreCap)
	binary.LittleEndian.PutUint32(buf[28:32], rf.sb.flags)
	binary.LittleEndian.PutUint64(buf[32:40], uint64(rf.sb.createdNS))
	binary.LittleEndian.PutUint64(buf[40:48], uint64(rf.sb.shutdownNS))

	// Region 3 (T2) descriptor at offset 48 (48 bytes)
	binary.LittleEndian.PutUint32(buf[48:52], rf.sb.t2.kind)
	binary.LittleEndian.PutUint64(buf[56:64], rf.sb.t2.offset)
	binary.LittleEndian.PutUint64(buf[64:72], rf.sb.t2.length)
	binary.LittleEndian.PutUint32(buf[72:76], rf.sb.t2.slotBytes)
	binary.LittleEndian.PutUint32(buf[76:80], rf.sb.t2.slotCount)
	binary.LittleEndian.PutUint32(buf[80:84], rf.sb.t2.stepSec)

	binary.LittleEndian.PutUint32(buf[96:100], rf.sb.catalogCRC32C)

	crc := crc32.Checksum(buf[:pageSize-4], crc32cTable)
	binary.LittleEndian.PutUint32(buf[pageSize-4:], crc)
	_, err := rf.file.WriteAt(buf, offset)
	return err
}

func readSuperblockAt(f *os.File, offset int64) (superblock, bool) {
	buf := make([]byte, pageSize)
	if _, err := f.ReadAt(buf, offset); err != nil {
		return superblock{}, false
	}
	if buf[0] != 'V' || buf[1] != 'Y' || buf[2] != 'V' || buf[3] != 'W' {
		return superblock{}, false
	}
	stored := binary.LittleEndian.Uint32(buf[pageSize-4:])
	computed := crc32.Checksum(buf[:pageSize-4], crc32cTable)
	if stored != computed {
		return superblock{}, false
	}
	return superblock{
		version:    binary.LittleEndian.Uint32(buf[4:8]),
		generation: binary.LittleEndian.Uint64(buf[8:16]),
		profile:    Profile(binary.LittleEndian.Uint32(buf[16:20])),
		maxSeries:  binary.LittleEndian.Uint32(buf[20:24]),
		coreCap:    binary.LittleEndian.Uint32(buf[24:28]),
		flags:      binary.LittleEndian.Uint32(buf[28:32]),
		createdNS:  int64(binary.LittleEndian.Uint64(buf[32:40])),
		shutdownNS: int64(binary.LittleEndian.Uint64(buf[40:48])),
		t2: regionDesc{
			kind:      binary.LittleEndian.Uint32(buf[48:52]),
			offset:    binary.LittleEndian.Uint64(buf[56:64]),
			length:    binary.LittleEndian.Uint64(buf[64:72]),
			slotBytes: binary.LittleEndian.Uint32(buf[72:76]),
			slotCount: binary.LittleEndian.Uint32(buf[76:80]),
			stepSec:   binary.LittleEndian.Uint32(buf[80:84]),
		},
		catalogCRC32C: binary.LittleEndian.Uint32(buf[96:100]),
	}, true
}

func (rf *RingFile) writeCatalogLocked() error {
	buf := make([]byte, catalogBytes)
	for i, e := range rf.seriesByID {
		if i >= maxCatalogCap || e == nil {
			break
		}
		rec := buf[i*catalogRecSize : (i+1)*catalogRecSize]
		binary.LittleEndian.PutUint16(rec[0:2], e.id)
		if e.active {
			rec[5] = 1
		}
		binary.LittleEndian.PutUint64(rec[8:16], e.keyHash)
		binary.LittleEndian.PutUint64(rec[16:24], uint64(e.firstSeen))
		binary.LittleEndian.PutUint64(rec[24:32], uint64(e.lastSeen))
		keyBytes := []byte(e.key)
		if len(keyBytes) > 95 {
			keyBytes = keyBytes[:95]
		}
		copy(rec[32:], keyBytes)
	}
	rf.sb.catalogCRC32C = crc32.Checksum(buf, crc32cTable)
	if _, err := rf.file.WriteAt(buf, catalogOffsetA); err != nil {
		return err
	}
	_, err := rf.file.WriteAt(buf, catalogOffsetB)
	return err
}

func (rf *RingFile) loadCatalogLocked() error {
	buf := make([]byte, catalogBytes)
	loaded := false
	for _, off := range []int64{catalogOffsetA, catalogOffsetB} {
		if _, err := rf.file.ReadAt(buf, off); err != nil {
			continue
		}
		if crc32.Checksum(buf, crc32cTable) == rf.sb.catalogCRC32C {
			loaded = true
			break
		}
	}
	if !loaded {
		return fmt.Errorf("%w: catalog CRC mismatch", ErrCorruptFile)
	}
	rf.seriesByID = nil
	rf.seriesByKey = make(map[string]uint16)
	for i := 0; i < maxCatalogCap; i++ {
		rec := buf[i*catalogRecSize : (i+1)*catalogRecSize]
		if rec[5] == 0 {
			continue
		}
		id := binary.LittleEndian.Uint16(rec[0:2])
		key := trimNull(rec[32:128])
		if key == "" {
			continue
		}
		for len(rf.seriesByID) <= int(id) {
			rf.seriesByID = append(rf.seriesByID, nil)
		}
		rf.seriesByID[id] = &seriesEntry{
			id:        id,
			key:       key,
			keyHash:   binary.LittleEndian.Uint64(rec[8:16]),
			firstSeen: int64(binary.LittleEndian.Uint64(rec[16:24])),
			lastSeen:  int64(binary.LittleEndian.Uint64(rec[24:32])),
			active:    true,
		}
		rf.seriesByKey[key] = id
	}
	return nil
}

// recoverT2HeadLocked finds the newest valid slot via O(log N) binary search
// on monotonic slot_seq, skipping any single torn head slot.
func (rf *RingFile) recoverT2HeadLocked() {
	n := int(rf.sb.t2.slotCount)
	buf := make([]byte, rf.sb.t2.slotBytes)

	readSeq := func(idx int) (seq uint64, valid bool, torn bool) {
		off := int64(rf.sb.t2.offset) + int64(idx)*int64(rf.sb.t2.slotBytes)
		if _, err := rf.file.ReadAt(buf, off); err != nil {
			return 0, false, false
		}
		magic := binary.LittleEndian.Uint16(buf[0:2])
		if magic == 0 {
			return 0, false, false
		}
		_, s, ok := validateSlot(buf)
		if !ok {
			return 0, false, true
		}
		return s, true, false
	}

	seq0, ok0, torn0 := readSeq(0)
	if torn0 {
		rf.tornSlots++
	}
	if !ok0 {
		// Check if slot 0 was torn after wrap or ring is brand new.
		rf.t2Head = 0
		rf.t2Seq = 0
		rf.t2Count = 0
		return
	}

	// Binary search for the highest monotonic seq where seq[mid] > seq0.
	lo, hi := 0, n-1
	bestIdx := 0
	bestSeq := seq0
	for lo <= hi {
		mid := lo + (hi-lo)/2
		s, ok, torn := readSeq(mid)
		if torn {
			rf.tornSlots++
		}
		if ok && s >= bestSeq {
			bestSeq = s
			bestIdx = mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}

	// Probe immediately after bestIdx in case of a torn head write right after bestIdx.
	nextIdx := (bestIdx + 1) % n
	if _, _, tornNext := readSeq(nextIdx); tornNext {
		rf.tornSlots++
	}

	rf.t2Seq = bestSeq
	rf.t2Head = (bestIdx + 1) % n
	if bestSeq >= uint64(n) {
		rf.t2Count = n
	} else {
		rf.t2Count = int(bestSeq)
	}
}

func validateSlot(buf []byte) (unixSec int64, seq uint64, ok bool) {
	if len(buf) < slotHeaderBytes {
		return 0, 0, false
	}
	if binary.LittleEndian.Uint16(buf[0:2]) != slotMagic {
		return 0, 0, false
	}
	stored := binary.LittleEndian.Uint32(buf[4:8])
	if crc32.Checksum(buf[8:], crc32cTable) != stored {
		return 0, 0, false
	}
	unixSec = int64(binary.LittleEndian.Uint64(buf[8:16]))
	seq = binary.LittleEndian.Uint64(buf[16:24])
	if seq == 0 || unixSec <= 0 {
		return 0, 0, false
	}
	return unixSec, seq, true
}

func downsamplePoints(pts []SeriesPoint, buckets int) []SeriesPoint {
	if len(pts) <= buckets || buckets <= 0 {
		return pts
	}
	out := make([]SeriesPoint, 0, buckets)
	for b := 0; b < buckets; b++ {
		start := b * len(pts) / buckets
		end := (b + 1) * len(pts) / buckets
		if end <= start {
			end = start + 1
		}
		var sum, maxV float64
		for i := start; i < end; i++ {
			sum += pts[i].Avg
			if pts[i].Max > maxV {
				maxV = pts[i].Max
			}
		}
		out = append(out, SeriesPoint{
			Timestamp: pts[end-1].Timestamp,
			Avg:       sum / float64(end-start),
			Max:       maxV,
			Valid:     true,
		})
	}
	return out
}

func preallocateFile(f *os.File, size int64) error {
	if err := f.Truncate(size); err != nil {
		return err
	}
	// Write a zero byte at the end to ensure metadata size is committed.
	_, err := f.WriteAt([]byte{0}, size-1)
	if err == io.EOF {
		return nil
	}
	return err
}

func trimNull(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}

func fnv1a64(s string) uint64 {
	var h uint64 = 14695981039346656037
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	return h
}
