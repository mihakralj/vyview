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

	slotHeaderBytes  = 128
	slotMagic        = 0x5653 // "VS"
	slotBytesFull    = 12288  // 3 x 4 KiB
	slotBytesLean    = 8192   // 2 x 4 KiB
	slotBytesRollup  = 4096   // 1 x 4 KiB (T3/T4 compact Avg+Max for up to 480 series)
	rollupSeriesCap  = 480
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
	Path           string
	Profile        Profile
	T2Slots        int  // 0 = profile default (20160 for full/lean = 14d, 10080 for compact = 7d)
	T3Slots        int  // 0 = profile default (25920 for full/lean = 90d @ 5m, 4032 for compact = 14d)
	T4Slots        int  // 0 = profile default (17520 for full/lean = 2y @ 1h, 8760 for compact = 1y)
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
	T3SlotsWritten uint64
	T3Capacity     int
	T4SlotsWritten uint64
	T4Capacity     int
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
	t3            regionDesc
	t4            regionDesc
	catalogCRC32C uint32
}

type rollupAcc struct {
	sumAvg float64
	maxVal float64
	count  int
}

func (a *rollupAcc) add(avg, maxV float64) {
	a.sumAvg += avg
	if a.count == 0 || maxV > a.maxVal {
		a.maxVal = maxV
	}
	a.count++
}

type tierState struct {
	head int
	seq  uint64
	cnt  int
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
	t3        tierState
	t4        tierState
	t3Bucket  int64
	t3Acc     map[uint16]*rollupAcc
	t4Bucket  int64
	t4Acc     map[uint16]*rollupAcc
	tornSlots int
	lastFlush time.Time

	slotBuf   []byte // reused write buffer for T2 (slotBytes)
	rollupBuf []byte // reused write buffer for T3/T4 (4 KiB)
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
	return openExisting(opts, info.Size())
}

func defaultTierCounts(opts Options) (t2, t3, t4 int) {
	t2, t3, t4 = opts.T2Slots, opts.T3Slots, opts.T4Slots
	if t2 <= 0 {
		if opts.Profile == ProfileCompact {
			t2 = 10080 // 7d @ 60s
		} else {
			t2 = 20160 // 14d @ 60s
		}
	}
	if t3 <= 0 {
		if opts.Profile == ProfileCompact {
			t3 = 4032 // 14d @ 5m
		} else {
			t3 = 25920 // 90d @ 5m
		}
	}
	if t4 <= 0 {
		if opts.Profile == ProfileCompact {
			t4 = 8760 // 1y @ 1h
		} else {
			t4 = 17520 // 2y @ 1h
		}
	}
	return t2, t3, t4
}

func createNew(opts Options) (*RingFile, error) {
	slotBytes := uint32(slotBytesLean)
	if opts.Profile == ProfileFull {
		slotBytes = slotBytesFull
	}
	t2Slots, t3Slots, t4Slots := defaultTierCounts(opts)
	t2Len := uint64(slotBytes) * uint64(t2Slots)
	t3Off := uint64(regionT2Offset) + t2Len
	t3Len := uint64(slotBytesRollup) * uint64(t3Slots)
	t4Off := t3Off + t3Len
	t4Len := uint64(slotBytesRollup) * uint64(t4Slots)
	totalSize := int64(t4Off + t4Len)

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
				slotCount: uint32(t2Slots),
				stepSec:   60,
			},
			t3: regionDesc{
				kind:      4,
				offset:    t3Off,
				length:    t3Len,
				slotBytes: slotBytesRollup,
				slotCount: uint32(t3Slots),
				stepSec:   300,
			},
			t4: regionDesc{
				kind:      5,
				offset:    t4Off,
				length:    t4Len,
				slotBytes: slotBytesRollup,
				slotCount: uint32(t4Slots),
				stepSec:   3600,
			},
		},
		sbAOK:       true,
		sbBOK:       true,
		seriesByKey: make(map[string]uint16),
		t3Acc:       make(map[uint16]*rollupAcc),
		t4Acc:       make(map[uint16]*rollupAcc),
		slotBuf:     make([]byte, slotBytes),
		rollupBuf:   make([]byte, slotBytesRollup),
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

func openExisting(opts Options, fileSize int64) (*RingFile, error) {
	f, err := os.OpenFile(opts.Path, os.O_RDWR, 0o640)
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
	if chosen.version != formatVersion ||
		!validRegion(chosen.t2, []uint32{slotBytesLean, slotBytesFull}, fileSize, true) ||
		!validRegion(chosen.t3, []uint32{slotBytesRollup}, fileSize, false) ||
		!validRegion(chosen.t4, []uint32{slotBytesRollup}, fileSize, false) {
		_ = f.Close()
		return nil, fmt.Errorf("%w: unsupported version %d or invalid geometry", ErrCorruptFile, chosen.version)
	}

	rf := &RingFile{
		file:        f,
		path:        opts.Path,
		sb:          chosen,
		sbAOK:       okA,
		sbBOK:       okB,
		fileBytes:   fileSize,
		seriesByKey: make(map[string]uint16),
		t3Acc:       make(map[uint16]*rollupAcc),
		t4Acc:       make(map[uint16]*rollupAcc),
		slotBuf:     make([]byte, chosen.t2.slotBytes),
		rollupBuf:   make([]byte, slotBytesRollup),
	}

	if err := rf.loadCatalogLocked(); err != nil {
		_ = f.Close()
		return nil, err
	}
	rf.recoverT2HeadLocked()

	// Transparently upgrade T2-only v1 ring files in-place by appending T3 & T4 regions
	// when disk headroom allows, preserving every existing T2 slot untouched.
	if rf.sb.t3.slotCount == 0 && rf.sb.t4.slotCount == 0 {
		optsCopy := opts
		optsCopy.Profile = rf.sb.profile
		_, t3Slots, t4Slots := defaultTierCounts(optsCopy)
		t3Off := rf.sb.t2.offset + rf.sb.t2.length
		t3Len := uint64(slotBytesRollup) * uint64(t3Slots)
		t4Off := t3Off + t3Len
		t4Len := uint64(slotBytesRollup) * uint64(t4Slots)
		extraBytes := t3Len + t4Len
		canGrow := opts.SkipSpaceCheck
		if !canGrow {
			canGrow, _, _ = hasSpaceHeadroom(filepath.Dir(opts.Path), extraBytes)
		}
		if canGrow {
			newSize := int64(t4Off + t4Len)
			if err := preallocateFile(f, newSize); err == nil {
				rf.fileBytes = newSize
				rf.sb.t3 = regionDesc{kind: 4, offset: t3Off, length: t3Len, slotBytes: slotBytesRollup, slotCount: uint32(t3Slots), stepSec: 300}
				rf.sb.t4 = regionDesc{kind: 5, offset: t4Off, length: t4Len, slotBytes: slotBytesRollup, slotCount: uint32(t4Slots), stepSec: 3600}
				rf.sb.generation++
				_ = rf.writeSuperblockAtLocked(superblockOffsetA)
				_ = rf.writeSuperblockAtLocked(superblockOffsetB)
				_ = f.Sync()
			}
		}
	} else {
		if rf.sb.t3.slotCount > 0 {
			rf.t3 = rf.recoverRegionHeadLocked(rf.sb.t3)
		}
		if rf.sb.t4.slotCount > 0 {
			rf.t4 = rf.recoverRegionHeadLocked(rf.sb.t4)
		}
	}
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

	// Cascade into T3 (5-minute) and T4 (1-hour) rollup rings when enabled.
	if rf.sb.t3.slotCount > 0 {
		b3 := bucketUnixSec - (bucketUnixSec % 300)
		if rf.t3Bucket > 0 && b3 > rf.t3Bucket && len(rf.t3Acc) > 0 {
			_ = rf.writeRollupSlotLocked(rf.sb.t3, &rf.t3, rf.t3Bucket, rf.t3Acc)
			rf.t3Acc = make(map[uint16]*rollupAcc)
		}
		if rf.t3Bucket == 0 || b3 > rf.t3Bucket {
			rf.t3Bucket = b3
		}
		for id, agg := range resolved {
			if int(id) >= rollupSeriesCap {
				continue
			}
			acc := rf.t3Acc[id]
			if acc == nil {
				acc = &rollupAcc{}
				rf.t3Acc[id] = acc
			}
			acc.add(float64(agg.Avg), float64(agg.Max))
		}
	}
	if rf.sb.t4.slotCount > 0 {
		b4 := bucketUnixSec - (bucketUnixSec % 3600)
		if rf.t4Bucket > 0 && b4 > rf.t4Bucket && len(rf.t4Acc) > 0 {
			_ = rf.writeRollupSlotLocked(rf.sb.t4, &rf.t4, rf.t4Bucket, rf.t4Acc)
			rf.t4Acc = make(map[uint16]*rollupAcc)
		}
		if rf.t4Bucket == 0 || b4 > rf.t4Bucket {
			rf.t4Bucket = b4
		}
		for id, agg := range resolved {
			if int(id) >= rollupSeriesCap {
				continue
			}
			acc := rf.t4Acc[id]
			if acc == nil {
				acc = &rollupAcc{}
				rf.t4Acc[id] = acc
			}
			acc.add(float64(agg.Avg), float64(agg.Max))
		}
	}
	return nil
}

func (rf *RingFile) writeRollupSlotLocked(reg regionDesc, st *tierState, bucketUnixSec int64, accMap map[uint16]*rollupAcc) error {
	if reg.slotCount == 0 || len(accMap) == 0 {
		return nil
	}
	buf := rf.rollupBuf
	clear(buf)
	st.seq++

	binary.LittleEndian.PutUint16(buf[0:2], slotMagic)
	binary.LittleEndian.PutUint16(buf[2:4], 1) // rollup flag
	binary.LittleEndian.PutUint64(buf[8:16], uint64(bucketUnixSec))
	binary.LittleEndian.PutUint64(buf[16:24], st.seq)

	for id, acc := range accMap {
		if int(id) >= rollupSeriesCap || acc.count == 0 {
			continue
		}
		buf[24+id/8] |= 1 << (id % 8)
		off := slotHeaderBytes + int(id)*8
		avg := float32(acc.sumAvg / float64(acc.count))
		maxV := float32(acc.maxVal)
		binary.LittleEndian.PutUint32(buf[off:off+4], math.Float32bits(avg))
		binary.LittleEndian.PutUint32(buf[off+4:off+8], math.Float32bits(maxV))
	}
	checksum := crc32.Checksum(buf[8:], crc32cTable)
	binary.LittleEndian.PutUint32(buf[4:8], checksum)

	slotOff := int64(reg.offset) + int64(st.head)*int64(reg.slotBytes)
	if _, err := rf.file.WriteAt(buf, slotOff); err != nil {
		return err
	}
	st.head = (st.head + 1) % int(reg.slotCount)
	if st.cnt < int(reg.slotCount) {
		st.cnt++
	}
	return nil
}

// ReadRange extracts up to maxBuckets downsampled points for each requested series
// key within [since, until], automatically selecting T2 (<=14d), T3 (<=90d), or T4 (>90d)
// and blending newer higher-resolution slots when longer tiers have fewer points.
func (rf *RingFile) ReadRange(keys []string, since, until time.Time, maxBuckets int) map[string][]SeriesPoint {
	rf.mu.RLock()
	defer rf.mu.RUnlock()

	out := make(map[string][]SeriesPoint, len(keys))
	if len(keys) == 0 {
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

	span := until.Sub(since)
	sinceSec := since.Unix()
	untilSec := until.Unix()

	var rawByKey map[string][]SeriesPoint
	switch {
	case span > 90*24*time.Hour && rf.t4.cnt > 0:
		rawByKey = rf.readRollupRegionLocked(rf.sb.t4, rf.t4, ids, sinceSec, untilSec)
		if rf.t3.cnt > 0 {
			mergeNewerPoints(rawByKey, rf.readRollupRegionLocked(rf.sb.t3, rf.t3, ids, sinceSec, untilSec), int64(rf.sb.t4.stepSec))
		}
	case span > 14*24*time.Hour && rf.t3.cnt > 0:
		rawByKey = rf.readRollupRegionLocked(rf.sb.t3, rf.t3, ids, sinceSec, untilSec)
		if rf.t2Count > 0 {
			mergeNewerPoints(rawByKey, rf.readT2Locked(ids, sinceSec, untilSec), int64(rf.sb.t3.stepSec))
		}
	default:
		if rf.t2Count > 0 {
			rawByKey = rf.readT2Locked(ids, sinceSec, untilSec)
		} else if rf.t3.cnt > 0 {
			rawByKey = rf.readRollupRegionLocked(rf.sb.t3, rf.t3, ids, sinceSec, untilSec)
		}
	}
	if len(rawByKey) == 0 && rf.t2Count > 0 {
		rawByKey = rf.readT2Locked(ids, sinceSec, untilSec)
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

// mergeNewerPoints appends finer points that start after the last coarse bucket
// ends; earlier ones are already inside that bucket's rollup.
func mergeNewerPoints(dst, newer map[string][]SeriesPoint, coarseStepSec int64) {
	for k, npts := range newer {
		cur := dst[k]
		var cutoff int64
		if len(cur) > 0 {
			cutoff = cur[len(cur)-1].Timestamp.Unix() + coarseStepSec
		}
		for _, pt := range npts {
			if pt.Timestamp.Unix() >= cutoff {
				cur = append(cur, pt)
			}
		}
		dst[k] = cur
	}
}

func (rf *RingFile) readT2Locked(ids map[string]uint16, sinceSec, untilSec int64) map[string][]SeriesPoint {
	slotCount := int(rf.sb.t2.slotCount)
	oldestIdx := (rf.t2Head - rf.t2Count + slotCount) % slotCount
	rawByKey := make(map[string][]SeriesPoint, len(ids))
	buf := make([]byte, rf.sb.t2.slotBytes)

	startPos := rf.findFirstSlotAtOrAfter(rf.sb.t2, oldestIdx, rf.t2Count, sinceSec, buf)
	for i := startPos; i < rf.t2Count; i++ {
		idx := (oldestIdx + i) % slotCount
		off := int64(rf.sb.t2.offset) + int64(idx)*int64(rf.sb.t2.slotBytes)
		if _, err := rf.file.ReadAt(buf, off); err != nil {
			continue
		}
		ts, _, ok := validateSlot(buf)
		if !ok || ts < sinceSec {
			continue
		}
		if ts > untilSec {
			break
		}
		t := time.Unix(ts, 0).UTC()
		for k, id := range ids {
			if int(id) >= maxSeriesCap || buf[24+id/8]&(1<<(id%8)) == 0 {
				continue
			}
			sOff := rf.seriesOffsetInSlot(int(id))
			if sOff+12 > len(buf) && rf.isFullAggSlot(int(id)) || sOff+8 > len(buf) {
				continue
			}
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
	return rawByKey
}

func (rf *RingFile) readRollupRegionLocked(reg regionDesc, st tierState, ids map[string]uint16, sinceSec, untilSec int64) map[string][]SeriesPoint {
	slotCount := int(reg.slotCount)
	if slotCount == 0 || st.cnt == 0 {
		return make(map[string][]SeriesPoint)
	}
	oldestIdx := (st.head - st.cnt + slotCount) % slotCount
	rawByKey := make(map[string][]SeriesPoint, len(ids))
	buf := make([]byte, reg.slotBytes)

	startPos := rf.findFirstSlotAtOrAfter(reg, oldestIdx, st.cnt, sinceSec, buf)
	for i := startPos; i < st.cnt; i++ {
		idx := (oldestIdx + i) % slotCount
		off := int64(reg.offset) + int64(idx)*int64(reg.slotBytes)
		if _, err := rf.file.ReadAt(buf, off); err != nil {
			continue
		}
		ts, _, ok := validateSlot(buf)
		if !ok || ts < sinceSec {
			continue
		}
		if ts > untilSec {
			break
		}
		t := time.Unix(ts, 0).UTC()
		for k, id := range ids {
			if int(id) >= rollupSeriesCap || buf[24+id/8]&(1<<(id%8)) == 0 {
				continue
			}
			sOff := slotHeaderBytes + int(id)*8
			if sOff+8 > len(buf) {
				continue
			}
			avg := math.Float32frombits(binary.LittleEndian.Uint32(buf[sOff : sOff+4]))
			maxV := math.Float32frombits(binary.LittleEndian.Uint32(buf[sOff+4 : sOff+8]))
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
	return rawByKey
}

// findFirstSlotAtOrAfter binary-searches a monotonic ring slice [0, count) for
// the earliest slot whose timestamp is >= sinceSec, falling back to a small
// backtrack if a torn slot sits on the search boundary.
func (rf *RingFile) findFirstSlotAtOrAfter(reg regionDesc, oldestIdx, count int, sinceSec int64, buf []byte) int {
	slotCount := int(reg.slotCount)
	if count <= 8 || slotCount == 0 {
		return 0
	}
	lo, hi := 0, count
	for lo < hi {
		mid := lo + (hi-lo)/2
		idx := (oldestIdx + mid) % slotCount
		off := int64(reg.offset) + int64(idx)*int64(reg.slotBytes)
		if _, err := rf.file.ReadAt(buf, off); err != nil {
			return 0
		}
		ts, _, ok := validateSlot(buf)
		if !ok {
			return 0
		}
		if ts < sinceSec {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo > 0 {
		lo--
	}
	return lo
}

func validRegion(reg regionDesc, allowedSlotBytes []uint32, fileSize int64, required bool) bool {
	if reg.slotCount == 0 {
		return !required
	}
	const maxSlots = 2_000_000
	if reg.slotCount > maxSlots || !slices.Contains(allowedSlotBytes, reg.slotBytes) {
		return false
	}
	need := uint64(reg.slotCount) * uint64(reg.slotBytes)
	if reg.length < need || reg.offset < catalogOffsetB+catalogBytes {
		return false
	}
	if reg.offset > uint64(fileSize) || reg.length > uint64(fileSize)-reg.offset {
		return false
	}
	return true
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
		T3SlotsWritten: rf.t3.seq,
		T3Capacity:     int(rf.sb.t3.slotCount),
		T4SlotsWritten: rf.t4.seq,
		T4Capacity:     int(rf.sb.t4.slotCount),
		TornSlots:      rf.tornSlots,
		LastFlush:      rf.lastFlush,
		HostWriteBytes: readSelfWriteBytes(),
	}
}

// Close flushes pending partial rollup buckets, marks CLEAN_SHUTDOWN in the ping-pong superblock, syncs, and closes.
func (rf *RingFile) Close() error {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	if rf.file == nil {
		return nil
	}
	if rf.sb.t3.slotCount > 0 && rf.t3Bucket > 0 && len(rf.t3Acc) > 0 {
		_ = rf.writeRollupSlotLocked(rf.sb.t3, &rf.t3, rf.t3Bucket, rf.t3Acc)
		rf.t3Acc = make(map[uint16]*rollupAcc)
	}
	if rf.sb.t4.slotCount > 0 && rf.t4Bucket > 0 && len(rf.t4Acc) > 0 {
		_ = rf.writeRollupSlotLocked(rf.sb.t4, &rf.t4, rf.t4Bucket, rf.t4Acc)
		rf.t4Acc = make(map[uint16]*rollupAcc)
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
	putRegionDesc(buf[48:96], rf.sb.t2)
	binary.LittleEndian.PutUint32(buf[96:100], rf.sb.catalogCRC32C)
	// Region 4 (T3) at offset 104, Region 5 (T4) at offset 152 (zero on v1 T2-only files)
	putRegionDesc(buf[104:152], rf.sb.t3)
	putRegionDesc(buf[152:200], rf.sb.t4)

	crc := crc32.Checksum(buf[:pageSize-4], crc32cTable)
	binary.LittleEndian.PutUint32(buf[pageSize-4:], crc)
	_, err := rf.file.WriteAt(buf, offset)
	return err
}

func putRegionDesc(dst []byte, r regionDesc) {
	binary.LittleEndian.PutUint32(dst[0:4], r.kind)
	binary.LittleEndian.PutUint64(dst[8:16], r.offset)
	binary.LittleEndian.PutUint64(dst[16:24], r.length)
	binary.LittleEndian.PutUint32(dst[24:28], r.slotBytes)
	binary.LittleEndian.PutUint32(dst[28:32], r.slotCount)
	binary.LittleEndian.PutUint32(dst[32:36], r.stepSec)
}

func getRegionDesc(src []byte) regionDesc {
	return regionDesc{
		kind:      binary.LittleEndian.Uint32(src[0:4]),
		offset:    binary.LittleEndian.Uint64(src[8:16]),
		length:    binary.LittleEndian.Uint64(src[16:24]),
		slotBytes: binary.LittleEndian.Uint32(src[24:28]),
		slotCount: binary.LittleEndian.Uint32(src[28:32]),
		stepSec:   binary.LittleEndian.Uint32(src[32:36]),
	}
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
		version:       binary.LittleEndian.Uint32(buf[4:8]),
		generation:    binary.LittleEndian.Uint64(buf[8:16]),
		profile:       Profile(binary.LittleEndian.Uint32(buf[16:20])),
		maxSeries:     binary.LittleEndian.Uint32(buf[20:24]),
		coreCap:       binary.LittleEndian.Uint32(buf[24:28]),
		flags:         binary.LittleEndian.Uint32(buf[28:32]),
		createdNS:     int64(binary.LittleEndian.Uint64(buf[32:40])),
		shutdownNS:    int64(binary.LittleEndian.Uint64(buf[40:48])),
		t2:            getRegionDesc(buf[48:96]),
		catalogCRC32C: binary.LittleEndian.Uint32(buf[96:100]),
		t3:            getRegionDesc(buf[104:152]),
		t4:            getRegionDesc(buf[152:200]),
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
	// Sync catalog A before overwriting catalog B so power loss cannot tear both copies.
	if err := rf.file.Sync(); err != nil {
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
	seenID := make(map[uint16]bool)
	for i := 0; i < maxCatalogCap; i++ {
		rec := buf[i*catalogRecSize : (i+1)*catalogRecSize]
		if rec[5] == 0 {
			continue
		}
		id := binary.LittleEndian.Uint16(rec[0:2])
		if int(id) >= maxCatalogCap || seenID[id] {
			return fmt.Errorf("%w: invalid or duplicate catalog series id %d", ErrCorruptFile, id)
		}
		seenID[id] = true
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
	st := rf.recoverRegionHeadLocked(rf.sb.t2)
	rf.t2Head = st.head
	rf.t2Seq = st.seq
	rf.t2Count = st.cnt
}

func (rf *RingFile) recoverRegionHeadLocked(reg regionDesc) tierState {
	n := int(reg.slotCount)
	if n == 0 || reg.slotBytes < slotHeaderBytes {
		return tierState{}
	}
	buf := make([]byte, reg.slotBytes)

	readSeq := func(idx int) (seq uint64, valid bool, torn bool) {
		off := int64(reg.offset) + int64(idx)*int64(reg.slotBytes)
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
		// If slot 0 tore during wrap-around, slot n-1 holds the newest committed
		// slot (head wraps back to 0). Preserve the entire tier instead of wiping it.
		if torn0 && n > 1 {
			if seqLast, okLast, _ := readSeq(n - 1); okLast {
				cnt := int(seqLast)
				if seqLast >= uint64(n) {
					cnt = n
				}
				return tierState{
					head: 0,
					seq:  seqLast,
					cnt:  cnt,
				}
			}
		}
		return tierState{}
	}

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

	nextIdx := (bestIdx + 1) % n
	if _, _, tornNext := readSeq(nextIdx); tornNext {
		rf.tornSlots++
	}

	cnt := int(bestSeq)
	if bestSeq >= uint64(n) {
		cnt = n
	}
	return tierState{
		head: (bestIdx + 1) % n,
		seq:  bestSeq,
		cnt:  cnt,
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
		var sum float64
		maxV := pts[start].Max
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
	if size <= 0 {
		return nil
	}
	if err := fallocateFile(f, size); err == nil {
		return nil
	}
	if err := f.Truncate(size); err != nil {
		return err
	}
	// Write a zero byte at the end to ensure metadata size is committed.
	_, err := f.WriteAt([]byte{0}, size-1)
	if errors.Is(err, io.EOF) {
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
