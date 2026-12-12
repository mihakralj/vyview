package ring

import (
	"context"
	"math"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/mihakralj/vyview/internal/collect"
	"github.com/mihakralj/vyview/internal/storage"
	"github.com/mihakralj/vyview/internal/system"
)

// InterfaceRates holds the most recently computed rates and sliding-window fault deltas.
type InterfaceRates struct {
	RxBps     float64
	TxBps     float64
	RxPps     float64
	TxPps     float64
	RxErrWin  uint64
	TxErrWin  uint64
	RxDropWin uint64
	TxDropWin uint64
	HasRate   bool
}

// Snapshot is an immutable point-in-time read view of the latest live router state.
type Snapshot struct {
	Timestamp     time.Time
	Samples       int
	System        system.Snapshot
	Interfaces    collect.InterfaceSnapshot
	CPUTotal      float64
	CPUCores      []float64
	HasCPU        bool
	HasThroughput bool
	Rates         map[string]InterfaceRates
}

// SeriesPoint represents a single downsampled RX/TX point for overview/detail charts.
type SeriesPoint struct {
	Label string
	RxBps float64
	TxBps float64
}

type ifaceSeries struct {
	timestamps []time.Time
	rxBps      []float64
	txBps      []float64
	rxPps      []float64
	txPps      []float64
	rxErr      []uint64
	txErr      []uint64
	rxDrop     []uint64
	txDrop     []uint64
	lastRaw    collect.Counters
	lastTS     time.Time
	hasLast    bool
	head       int
	count      int
}

func newIfaceSeries(capacity int) *ifaceSeries {
	return &ifaceSeries{
		timestamps: make([]time.Time, capacity),
		rxBps:      make([]float64, capacity),
		txBps:      make([]float64, capacity),
		rxPps:      make([]float64, capacity),
		txPps:      make([]float64, capacity),
		rxErr:      make([]uint64, capacity),
		txErr:      make([]uint64, capacity),
		rxDrop:     make([]uint64, capacity),
		txDrop:     make([]uint64, capacity),
	}
}

// Store is a bounded Structure-of-Arrays (SoA) RAM ring for live telemetry.
// Single writer updates under write lock; HTTP readers copy slices under RLock.
type Store struct {
	mu       sync.RWMutex
	capacity int

	timestamps  []time.Time
	cpuTotal    []float64
	cpuCores    [][]float64
	memUsedPct  []float64
	tempMaxC    []float64
	powerInputW []float64
	sysHead     int
	sysCount    int

	lastCPUs []system.CPUStat
	hasCPU   bool
	curCPU   float64
	curCores []float64

	ifaces     map[string]*ifaceSeries
	totalIface *ifaceSeries

	latestSys   system.Snapshot
	latestNet   collect.InterfaceSnapshot
	latestTS    time.Time
	hasSnapshot bool

	persist         *storage.RingFile
	persistAdvisory string
	minuteBucketSec int64
	minuteAcc       map[string]*bucketAcc
}

type bucketAcc struct {
	min   float64
	max   float64
	sum   float64
	count int
}

func (b *bucketAcc) add(v float64) {
	if b.count == 0 {
		b.min, b.max = v, v
	} else {
		if v < b.min {
			b.min = v
		}
		if v > b.max {
			b.max = v
		}
	}
	b.sum += v
	b.count++
}

func (b *bucketAcc) aggregate() storage.Aggregate {
	if b.count == 0 {
		return storage.Aggregate{}
	}
	avg := b.sum / float64(b.count)
	return storage.Aggregate{
		Min:   float32(b.min),
		Avg:   float32(avg),
		Max:   float32(b.max),
		P95:   float32(b.max), // conservative upper-bound p95 for 60s bucket
		Valid: true,
	}
}

// NewStore creates a fixed-capacity SoA ring buffer. capacity defaults to 3600
// (1 hour at 1 s sampling) if <= 0.
func NewStore(capacity int) *Store {
	if capacity <= 0 {
		capacity = 3600
	}
	return &Store{
		capacity:    capacity,
		timestamps:  make([]time.Time, capacity),
		cpuTotal:    make([]float64, capacity),
		memUsedPct:  make([]float64, capacity),
		tempMaxC:    make([]float64, capacity),
		powerInputW: make([]float64, capacity),
		ifaces:      make(map[string]*ifaceSeries),
		totalIface:  newIfaceSeries(capacity),
		minuteAcc:   make(map[string]*bucketAcc),
	}
}

// AttachStorage binds a persistent vyview.ring file (or records a fallback advisory if nil).
func (s *Store) AttachStorage(rf *storage.RingFile, advisory string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.persist = rf
	s.persistAdvisory = advisory
}

// StorageHealth returns the persistent ring health snapshot and any startup advisory.
func (s *Store) StorageHealth() (*storage.Health, string) {
	s.mu.RLock()
	rf := s.persist
	adv := s.persistAdvisory
	s.mu.RUnlock()
	if rf == nil {
		return nil, adv
	}
	h := rf.Health()
	return &h, adv
}

// FlushStorage writes any accumulated in-progress minute bucket to vyview.ring.
func (s *Store) FlushStorage() error {
	s.mu.Lock()
	rf := s.persist
	if rf == nil || s.minuteBucketSec == 0 || len(s.minuteAcc) == 0 {
		s.mu.Unlock()
		return nil
	}
	sec := s.minuteBucketSec
	aggs := snapshotAggs(s.minuteAcc)
	s.minuteAcc = make(map[string]*bucketAcc)
	s.mu.Unlock()
	return rf.WriteT2Slot(sec, aggs)
}

func snapshotAggs(acc map[string]*bucketAcc) map[string]storage.Aggregate {
	out := make(map[string]storage.Aggregate, len(acc))
	for k, b := range acc {
		if b.count > 0 {
			out[k] = b.aggregate()
		}
	}
	return out
}

func addAcc(acc map[string]*bucketAcc, key string, val float64) {
	b, ok := acc[key]
	if !ok {
		b = &bucketAcc{}
		acc[key] = b
	}
	b.add(val)
}

// Record ingests one point-in-time system + interface sample, computing exact
// counter deltas and writing into the fixed-size SoA ring slots. When a UTC
// minute boundary rolls over and persistent storage is attached, one T2 slot is
// flushed outside the RAM lock.
func (s *Store) Record(ts time.Time, sys system.Snapshot, netSnap collect.InterfaceSnapshot) {
	var flushRF *storage.RingFile
	var flushSec int64
	var flushAggs map[string]storage.Aggregate

	s.mu.Lock()
	bucketSec := ts.UTC().Truncate(time.Minute).Unix()
	if s.persist != nil && s.minuteBucketSec > 0 && bucketSec > s.minuteBucketSec && len(s.minuteAcc) > 0 {
		flushRF = s.persist
		flushSec = s.minuteBucketSec
		flushAggs = snapshotAggs(s.minuteAcc)
		s.minuteAcc = make(map[string]*bucketAcc)
	}
	if s.minuteBucketSec == 0 || bucketSec > s.minuteBucketSec {
		s.minuteBucketSec = bucketSec
	}

	previousTS := s.latestTS
	s.latestSys = sys
	s.latestNet = netSnap
	s.latestTS = ts
	s.hasSnapshot = true

	// Compute CPU deltas (aggregate + per-core).
	var aggPct float64
	var corePcts []float64
	var gotCPU bool
	if len(sys.CPUs) > 0 && len(s.lastCPUs) == len(sys.CPUs) {
		for i := range sys.CPUs {
			pct, ok := system.CPUUsagePercent(s.lastCPUs[i], sys.CPUs[i])
			if !ok {
				continue
			}
			if sys.CPUs[i].Name == "cpu" {
				aggPct = pct
				gotCPU = true
			} else {
				corePcts = append(corePcts, pct)
			}
		}
	}
	s.lastCPUs = append(s.lastCPUs[:0], sys.CPUs...)
	s.hasCPU = gotCPU
	if !gotCPU {
		s.curCores = nil
	}
	if gotCPU {
		s.curCPU = aggPct
		s.curCores = append(s.curCores[:0], corePcts...)
	}

	// Ensure per-core SoA columns match detected core count.
	if len(corePcts) > 0 && len(s.cpuCores) != len(corePcts) {
		s.cpuCores = make([][]float64, len(corePcts))
		for c := range s.cpuCores {
			s.cpuCores[c] = make([]float64, s.capacity)
		}
	}

	idx := s.sysHead
	s.timestamps[idx] = ts
	s.cpuTotal[idx] = s.curCPU
	for c := 0; c < len(s.cpuCores) && c < len(s.curCores); c++ {
		s.cpuCores[c][idx] = s.curCores[c]
	}
	if sys.Memory != nil && sys.Memory.TotalBytes > 0 {
		used := sys.Memory.TotalBytes - sys.Memory.AvailableBytes
		s.memUsedPct[idx] = 100.0 * float64(used) / float64(sys.Memory.TotalBytes)
	}
	if len(sys.Thermals) > 0 {
		maxT := sys.Thermals[0].TempC
		for _, t := range sys.Thermals[1:] {
			if t.TempC > maxT {
				maxT = t.TempC
			}
		}
		s.tempMaxC[idx] = maxT
	}
	if len(sys.PowerRails) > 0 {
		s.powerInputW[idx] = sys.PowerRails[0].Watts
	}
	s.sysHead = (s.sysHead + 1) % s.capacity
	if s.sysCount < s.capacity {
		s.sysCount++
	}

	// Per-interface counter delta recording.
	totalSet := totalInterfaceSet(netSnap)
	var sumRxBps, sumTxBps, sumRxPps, sumTxPps float64
	var sumRxErr, sumTxErr, sumRxDrop, sumTxDrop uint64
	var hasTotalDelta bool
	for _, iface := range netSnap.Interfaces {
		if !iface.HasStats {
			continue
		}
		ser, ok := s.ifaces[iface.Name]
		if !ok {
			ser = newIfaceSeries(s.capacity)
			s.ifaces[iface.Name] = ser
		}
		if !ser.lastTS.Equal(previousTS) {
			ser.hasLast = false
		}
		if ser.hasLast {
			dt := ts.Sub(ser.lastTS).Seconds()
			if dt > 0 {
				rxB := safeDelta(iface.Counters.RxBytes, ser.lastRaw.RxBytes)
				txB := safeDelta(iface.Counters.TxBytes, ser.lastRaw.TxBytes)
				rxP := safeDelta(iface.Counters.RxPackets, ser.lastRaw.RxPackets)
				txP := safeDelta(iface.Counters.TxPackets, ser.lastRaw.TxPackets)
				rxE := safeDelta(iface.Counters.RxErrors, ser.lastRaw.RxErrors)
				txE := safeDelta(iface.Counters.TxErrors, ser.lastRaw.TxErrors)
				rxD := safeDelta(iface.Counters.RxDropped, ser.lastRaw.RxDropped)
				txD := safeDelta(iface.Counters.TxDropped, ser.lastRaw.TxDropped)

				rxBps := float64(rxB) * 8.0 / dt
				txBps := float64(txB) * 8.0 / dt
				rxPps := float64(rxP) / dt
				txPps := float64(txP) / dt

				p := ser.head
				ser.timestamps[p] = ts
				ser.rxBps[p] = rxBps
				ser.txBps[p] = txBps
				ser.rxPps[p] = rxPps
				ser.txPps[p] = txPps
				ser.rxErr[p] = rxE
				ser.txErr[p] = txE
				ser.rxDrop[p] = rxD
				ser.txDrop[p] = txD
				ser.head = (ser.head + 1) % s.capacity
				if ser.count < s.capacity {
					ser.count++
				}
				if totalSet[iface.Name] {
					sumRxBps += rxBps
					sumTxBps += txBps
					sumRxPps += rxPps
					sumTxPps += txPps
					sumRxErr += rxE
					sumTxErr += txE
					sumRxDrop += rxD
					sumTxDrop += txD
					hasTotalDelta = true
				}
			}
		}
		ser.lastRaw = iface.Counters
		ser.lastTS = ts
		ser.hasLast = true
	}
	if hasTotalDelta {
		p := s.totalIface.head
		s.totalIface.timestamps[p] = ts
		s.totalIface.rxBps[p] = sumRxBps
		s.totalIface.txBps[p] = sumTxBps
		s.totalIface.rxPps[p] = sumRxPps
		s.totalIface.txPps[p] = sumTxPps
		s.totalIface.rxErr[p] = sumRxErr
		s.totalIface.txErr[p] = sumTxErr
		s.totalIface.rxDrop[p] = sumRxDrop
		s.totalIface.txDrop[p] = sumTxDrop
		s.totalIface.head = (s.totalIface.head + 1) % s.capacity
		if s.totalIface.count < s.capacity {
			s.totalIface.count++
		}
	}

	// Accumulate current sample into active 60 s T2 rollup bucket when persistence is attached.
	if s.persist != nil {
		if s.hasCPU {
			addAcc(s.minuteAcc, "sys:cpu:total_pct", s.curCPU)
			for c, v := range s.curCores {
				addAcc(s.minuteAcc, "sys:cpu:core"+formatInt(c)+"_pct", v)
			}
		}
		if sys.Memory != nil && sys.Memory.TotalBytes > 0 {
			used := sys.Memory.TotalBytes - sys.Memory.AvailableBytes
			addAcc(s.minuteAcc, "sys:mem:used_pct", 100.0*float64(used)/float64(sys.Memory.TotalBytes))
		}
		if len(sys.Thermals) > 0 {
			maxT := sys.Thermals[0].TempC
			for _, t := range sys.Thermals[1:] {
				if t.TempC > maxT {
					maxT = t.TempC
				}
			}
			addAcc(s.minuteAcc, "sys:temp:max_c", maxT)
		}
		if len(sys.PowerRails) > 0 {
			addAcc(s.minuteAcc, "sys:power:input_w", sys.PowerRails[0].Watts)
		}
		for _, iface := range netSnap.Interfaces {
			if iface.KernelInternal || !iface.HasStats {
				continue
			}
			if ser, ok := s.ifaces[iface.Name]; ok && ser.count > 0 {
				lastIdx := (ser.head - 1 + s.capacity) % s.capacity
				addAcc(s.minuteAcc, "iface:"+iface.Name+":rx_bps", ser.rxBps[lastIdx])
				addAcc(s.minuteAcc, "iface:"+iface.Name+":tx_bps", ser.txBps[lastIdx])
			}
		}
		if hasTotalDelta {
			addAcc(s.minuteAcc, "iface:all:rx_bps", sumRxBps)
			addAcc(s.minuteAcc, "iface:all:tx_bps", sumTxBps)
		}
	}
	s.mu.Unlock()

	if flushRF != nil && len(flushAggs) > 0 {
		_ = flushRF.WriteT2Slot(flushSec, flushAggs)
	}
}

// Latest returns the most recent snapshot and computed rates.
func (s *Store) Latest() (Snapshot, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.hasSnapshot {
		return Snapshot{}, false
	}
	snap := Snapshot{
		Timestamp:  s.latestTS,
		Samples:    s.sysCount,
		System:     s.latestSys,
		Interfaces: s.latestNet,
		CPUTotal:   s.curCPU,
		CPUCores:   append([]float64(nil), s.curCores...),
		HasCPU:     s.hasCPU,
		Rates:      make(map[string]InterfaceRates, len(s.ifaces)),
	}
	for name, ser := range s.ifaces {
		if ser.count == 0 || !ser.timestamps[(ser.head-1+s.capacity)%s.capacity].Equal(s.latestTS) {
			continue
		}
		lastIdx := (ser.head - 1 + s.capacity) % s.capacity
		var rxErr, txErr, rxDrop, txDrop uint64
		for i := 0; i < ser.count; i++ {
			slot := (ser.head - ser.count + i + s.capacity) % s.capacity
			rxErr += ser.rxErr[slot]
			txErr += ser.txErr[slot]
			rxDrop += ser.rxDrop[slot]
			txDrop += ser.txDrop[slot]
		}
		snap.Rates[name] = InterfaceRates{
			RxBps:     ser.rxBps[lastIdx],
			TxBps:     ser.txBps[lastIdx],
			RxPps:     ser.rxPps[lastIdx],
			TxPps:     ser.txPps[lastIdx],
			RxErrWin:  rxErr,
			TxErrWin:  txErr,
			RxDropWin: rxDrop,
			TxDropWin: txDrop,
			HasRate:   true,
		}
	}
	if s.totalIface != nil && s.totalIface.count > 0 {
		last := (s.totalIface.head - 1 + s.capacity) % s.capacity
		snap.HasThroughput = s.totalIface.timestamps[last].Equal(s.latestTS)
	}
	return snap, true
}

// InterfaceSpark returns up to `buckets` downsampled RX and TX values (in bps,
// scaled proportionally to integer units suitable for btop sparklines).
func (s *Store) InterfaceSpark(name string, buckets int) (rx []int, tx []int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if buckets <= 0 {
		return nil, nil
	}
	ser, ok := s.ifaces[name]
	if !ok || ser.count == 0 {
		return nil, nil
	}
	rxRaw := downsampleFloat(ser.rxBps, ser.head, ser.count, s.capacity, buckets)
	txRaw := downsampleFloat(ser.txBps, ser.head, ser.count, s.capacity, buckets)
	// Convert to integer kbps (minimum 1 when nonzero so small traffic bars still render).
	rx = make([]int, len(rxRaw))
	tx = make([]int, len(txRaw))
	for i := range rxRaw {
		rx[i] = bpsToBarUnit(rxRaw[i])
		tx[i] = bpsToBarUnit(txRaw[i])
	}
	return rx, tx
}

// InterfaceSeries returns downsampled labeled RX/TX points for overview or detail charts.
// Passing name == "all" returns the aggregate sum across all physical interfaces.
func (s *Store) InterfaceSeries(name string, buckets int) []SeriesPoint {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if buckets < 2 {
		return nil
	}
	var ser *ifaceSeries
	if name == "all" {
		ser = s.totalIface
	} else {
		ser = s.ifaces[name]
	}
	if ser == nil || ser.count < 2 {
		return nil
	}
	n := buckets
	if ser.count < n {
		n = ser.count
	}
	rx := downsampleFloat(ser.rxBps, ser.head, ser.count, s.capacity, n)
	tx := downsampleFloat(ser.txBps, ser.head, ser.count, s.capacity, n)
	span := time.Duration(0)
	if s.sysCount >= 2 {
		oldest := s.timestamps[(s.sysHead-s.sysCount+s.capacity)%s.capacity]
		newest := s.timestamps[(s.sysHead-1+s.capacity)%s.capacity]
		span = newest.Sub(oldest)
	}
	pts := make([]SeriesPoint, n)
	for i := 0; i < n; i++ {
		label := "Now"
		if i < n-1 && span > 0 {
			ago := time.Duration(float64(span) * float64(n-1-i) / float64(n-1))
			label = formatAgo(ago)
		} else if i < n-1 {
			label = formatAgo(time.Duration(n-1-i) * time.Second)
		}
		pts[i] = SeriesPoint{Label: label, RxBps: rx[i], TxBps: tx[i]}
	}
	return pts
}

// InterfaceSeriesRange returns downsampled labeled RX/TX points for the selected
// rangeID ("1h", "6h", "24h", "7d"), seamlessly consulting persistent T2 history
// when available and falling back to the in-RAM ring.
// Passing name == "all" aggregates all physical interfaces without double-counting.
func (s *Store) InterfaceSeriesRange(name, rangeID string, buckets int) []SeriesPoint {
	s.mu.RLock()
	rf := s.persist
	var physNames []string
	if name == "all" {
		physNames = totalInterfaceNames(s.latestNet)
	}
	s.mu.RUnlock()

	if rf != nil && buckets >= 2 {
		dur := rangeDuration(rangeID)
		now := time.Now().UTC()
		if name == "all" {
			tsP, rxP, txP := readPersistedTotal(rf, physNames, now.Add(-dur), now, buckets)
			if len(tsP) >= 2 {
				pts := make([]SeriesPoint, len(tsP))
				for i := range tsP {
					label := "Now"
					if i < len(tsP)-1 {
						label = formatAgo(now.Sub(time.Unix(int64(tsP[i]), 0).UTC()))
					}
					pts[i] = SeriesPoint{Label: label, RxBps: rxP[i], TxBps: txP[i]}
				}
				return pts
			}
		} else {
			rxKey := "iface:" + name + ":rx_bps"
			txKey := "iface:" + name + ":tx_bps"
			persisted := rf.ReadRange([]string{rxKey, txKey}, now.Add(-dur), now, buckets)
			rxPts := persisted[rxKey]
			txPts := persisted[txKey]
			if len(rxPts) >= 2 && len(rxPts) == len(txPts) {
				pts := make([]SeriesPoint, len(rxPts))
				for i := range rxPts {
					label := "Now"
					if i < len(rxPts)-1 {
						label = formatAgo(now.Sub(rxPts[i].Timestamp))
					}
					pts[i] = SeriesPoint{Label: label, RxBps: rxPts[i].Avg, TxBps: txPts[i].Avg}
				}
				return pts
			}
		}
	}
	return s.InterfaceSeries(name, buckets)
}

// CPUSeriesRange returns bucket labels, total CPU % series, and per-core CPU %
// series for rangeID, preferring persisted T2 history when populated.
func (s *Store) CPUSeriesRange(rangeID string, buckets int) (labels []string, total []int, cores [][]int) {
	s.mu.RLock()
	rf := s.persist
	nCores := len(s.cpuCores)
	s.mu.RUnlock()

	if rf != nil && buckets >= 2 {
		dur := rangeDuration(rangeID)
		now := time.Now().UTC()
		keys := []string{"sys:cpu:total_pct"}
		for c := 0; c < nCores; c++ {
			keys = append(keys, "sys:cpu:core"+formatInt(c)+"_pct")
		}
		persisted := rf.ReadRange(keys, now.Add(-dur), now, buckets)
		totPts := persisted["sys:cpu:total_pct"]
		if len(totPts) >= 2 {
			n := len(totPts)
			labels = make([]string, n)
			total = make([]int, n)
			for i, pt := range totPts {
				if i == n-1 {
					labels[i] = "Latest"
				} else {
					labels[i] = formatAgo(now.Sub(pt.Timestamp))
				}
				total[i] = int(math.Round(pt.Avg))
			}
			if nCores > 0 {
				cores = make([][]int, nCores)
				for c := 0; c < nCores; c++ {
					cPts := persisted["sys:cpu:core"+formatInt(c)+"_pct"]
					cores[c] = make([]int, n)
					for i := 0; i < n && i < len(cPts); i++ {
						cores[c][i] = int(math.Round(cPts[i].Avg))
					}
				}
			}
			return labels, total, cores
		}
	}
	return s.CPUSeries(buckets)
}

// ColumnarSeries is native uPlot-compatible JSON returned by GET /api/series.
type ColumnarSeries struct {
	Metric     string         `json:"metric"`
	Range      string         `json:"range"`
	Unit       string         `json:"unit"`
	Mode       string         `json:"mode"`
	WindowSec  int            `json:"windowSec"`
	Series     []ColumnarMeta `json:"series"`
	Timestamps []float64      `json:"timestamps"`
	Values     [][]float64    `json:"values"`
}

type ColumnarMeta struct {
	Label string `json:"label"`
	Color string `json:"color"`
}

// TickPayload is the lightweight real-time JSON frame pushed via SSE `event: tick`.
type TickPayload struct {
	TS      float64              `json:"ts"`
	Metrics map[string][]float64 `json:"metrics"`
}

// LatestTick returns the most recent live telemetry point for every chartable metric.
func (s *Store) LatestTick() (TickPayload, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.hasSnapshot {
		return TickPayload{}, false
	}
	metrics := make(map[string][]float64, len(s.ifaces)+4)
	for name, ser := range s.ifaces {
		if ser.count == 0 || !ser.timestamps[(ser.head-1+s.capacity)%s.capacity].Equal(s.latestTS) {
			continue
		}
		last := (ser.head - 1 + s.capacity) % s.capacity
		metrics["iface:"+name] = []float64{ser.txBps[last], ser.rxBps[last]}
	}
	if s.totalIface != nil && s.totalIface.count > 0 {
		last := (s.totalIface.head - 1 + s.capacity) % s.capacity
		if s.totalIface.timestamps[last].Equal(s.latestTS) {
			metrics["iface:all"] = []float64{s.totalIface.txBps[last], s.totalIface.rxBps[last]}
		}
	}
	if s.hasCPU {
		vals := make([]float64, 0, 1+len(s.curCores))
		vals = append(vals, s.curCPU)
		vals = append(vals, s.curCores...)
		metrics["sys:cpu"] = vals
	}
	if s.sysCount > 0 {
		last := (s.sysHead - 1 + s.capacity) % s.capacity
		if len(s.latestSys.PowerRails) > 0 {
			metrics["sys:power"] = []float64{s.powerInputW[last]}
		}
		if len(s.latestSys.Thermals) > 0 {
			metrics["sys:temp"] = []float64{s.tempMaxC[last]}
		}
	}
	return TickPayload{
		TS:      float64(s.latestTS.UnixMilli()) / 1000.0,
		Metrics: metrics,
	}, true
}

// QueryColumnar returns uPlot-ready columnar series for metric ("iface:<name>",
// "sys:cpu", "sys:power", "sys:temp") across rangeID ("live", "1h", "6h", "24h", "7d"),
// seamlessly blending persistent vyview.ring T2 history with the live RAM ring.
func (s *Store) QueryColumnar(metric, rangeID string) (ColumnarSeries, bool) {
	s.mu.RLock()
	rf := s.persist
	now := time.Now().UTC()
	if s.hasSnapshot && s.latestTS.After(now.Add(-5*time.Second)) {
		now = s.latestTS.UTC()
	}
	dur := rangeDuration(rangeID)
	windowSec := int(dur.Seconds())
	since := now.Add(-dur)

	switch {
	case len(metric) > 6 && metric[:6] == "iface:":
		name := metric[6:]
		var ser *ifaceSeries
		var physNames []string
		if name == "all" {
			ser = s.totalIface
			physNames = totalInterfaceNames(s.latestNet)
		} else {
			ser = s.ifaces[name]
		}
		var ramTS, ramRX, ramTX []float64
		if ser != nil && ser.count > 0 {
			for i := 0; i < ser.count; i++ {
				slot := (ser.head - ser.count + i + s.capacity) % s.capacity
				t := ser.timestamps[slot]
				if t.IsZero() || t.Before(since) {
					continue
				}
				ramTS = append(ramTS, float64(t.UnixMilli())/1000.0)
				ramRX = append(ramRX, ser.rxBps[slot])
				ramTX = append(ramTX, ser.txBps[slot])
			}
		}
		s.mu.RUnlock()

		var tsOut, rxOut, txOut []float64
		if rangeID != "live" && rf != nil {
			if name == "all" {
				tsOut, rxOut, txOut = readPersistedTotal(rf, physNames, since, now, 600)
			} else {
				rxKey := "iface:" + name + ":rx_bps"
				txKey := "iface:" + name + ":tx_bps"
				persisted := rf.ReadRange([]string{rxKey, txKey}, since, now, 600)
				rPts, tPts := persisted[rxKey], persisted[txKey]
				for i := 0; i < len(rPts) && i < len(tPts); i++ {
					tsOut = append(tsOut, float64(rPts[i].Timestamp.Unix()))
					rxOut = append(rxOut, rPts[i].Avg)
					txOut = append(txOut, tPts[i].Avg)
				}
			}
		}
		// Append high-res RAM samples newer than persisted history (or all RAM in live mode).
		var lastPersisted float64
		if len(tsOut) > 0 {
			lastPersisted = tsOut[len(tsOut)-1]
		}
		for i := range ramTS {
			if ramTS[i] > lastPersisted {
				tsOut = append(tsOut, ramTS[i])
				rxOut = append(rxOut, ramRX[i])
				txOut = append(txOut, ramTX[i])
			}
		}
		tsOut, rxOut, txOut = capTwoSeries(tsOut, rxOut, txOut, 900)
		return ColumnarSeries{
			Metric:    metric,
			Range:     rangeID,
			Unit:      "bps",
			Mode:      "btop",
			WindowSec: windowSec,
			Series: []ColumnarMeta{
				{Label: "TX", Color: "--chart-6"},
				{Label: "RX", Color: "--chart-15"},
			},
			Timestamps: tsOut,
			Values:     [][]float64{txOut, rxOut},
		}, true

	case metric == "sys:cpu":
		nCores := len(s.cpuCores)
		var ramTS []float64
		ramVals := make([][]float64, 1+nCores)
		if s.hasCPU && s.sysCount > 0 {
			for i := 0; i < s.sysCount; i++ {
				slot := (s.sysHead - s.sysCount + i + s.capacity) % s.capacity
				t := s.timestamps[slot]
				if t.IsZero() || t.Before(since) {
					continue
				}
				ramTS = append(ramTS, float64(t.UnixMilli())/1000.0)
				ramVals[0] = append(ramVals[0], s.cpuTotal[slot])
				for c := 0; c < nCores; c++ {
					ramVals[1+c] = append(ramVals[1+c], s.cpuCores[c][slot])
				}
			}
		}
		s.mu.RUnlock()

		var tsOut []float64
		valsOut := make([][]float64, 1+nCores)
		if rangeID != "live" && rf != nil {
			keys := []string{"sys:cpu:total_pct"}
			for c := 0; c < nCores; c++ {
				keys = append(keys, "sys:cpu:core"+formatInt(c)+"_pct")
			}
			persisted := rf.ReadRange(keys, since, now, 600)
			tot := persisted["sys:cpu:total_pct"]
			for i, pt := range tot {
				tsOut = append(tsOut, float64(pt.Timestamp.Unix()))
				valsOut[0] = append(valsOut[0], pt.Avg)
				for c := 0; c < nCores; c++ {
					cp := persisted["sys:cpu:core"+formatInt(c)+"_pct"]
					if i < len(cp) {
						valsOut[1+c] = append(valsOut[1+c], cp[i].Avg)
					} else {
						valsOut[1+c] = append(valsOut[1+c], pt.Avg)
					}
				}
			}
		}
		var lastPersisted float64
		if len(tsOut) > 0 {
			lastPersisted = tsOut[len(tsOut)-1]
		}
		for i := range ramTS {
			if ramTS[i] > lastPersisted {
				tsOut = append(tsOut, ramTS[i])
				for k := range valsOut {
					valsOut[k] = append(valsOut[k], ramVals[k][i])
				}
			}
		}
		meta := make([]ColumnarMeta, 0, 1+nCores)
		meta = append(meta, ColumnarMeta{Label: "Total", Color: "--chart-1"})
		for c := 0; c < nCores; c++ {
			meta = append(meta, ColumnarMeta{Label: "Core " + formatInt(c), Color: "--chart-" + formatInt((c%14)+2)})
		}
		return ColumnarSeries{
			Metric:     metric,
			Range:      rangeID,
			Unit:       "%",
			Mode:       "line",
			WindowSec:  windowSec,
			Series:     meta,
			Timestamps: tsOut,
			Values:     valsOut,
		}, true

	case metric == "sys:power" || metric == "sys:temp":
		var ramTS, ramV []float64
		src := s.powerInputW
		label, unit, color, diskKey := "Power", "W", "--chart-3", "sys:power:input_w"
		if len(s.latestSys.PowerRails) > 0 {
			label = s.latestSys.PowerRails[0].Name
		}
		if metric == "sys:temp" {
			src = s.tempMaxC
			label, unit, color, diskKey = "Peak thermal", "°C", "--chart-5", "sys:temp:max_c"
		}
		if s.sysCount > 0 {
			for i := 0; i < s.sysCount; i++ {
				slot := (s.sysHead - s.sysCount + i + s.capacity) % s.capacity
				t := s.timestamps[slot]
				if t.IsZero() || t.Before(since) || src[slot] == 0 {
					continue
				}
				ramTS = append(ramTS, float64(t.UnixMilli())/1000.0)
				ramV = append(ramV, src[slot])
			}
		}
		s.mu.RUnlock()

		var tsOut, vOut []float64
		if rangeID != "live" && rf != nil {
			persisted := rf.ReadRange([]string{diskKey}, since, now, 600)
			for _, pt := range persisted[diskKey] {
				tsOut = append(tsOut, float64(pt.Timestamp.Unix()))
				vOut = append(vOut, pt.Avg)
			}
		}
		var lastPersisted float64
		if len(tsOut) > 0 {
			lastPersisted = tsOut[len(tsOut)-1]
		}
		for i := range ramTS {
			if ramTS[i] > lastPersisted {
				tsOut = append(tsOut, ramTS[i])
				vOut = append(vOut, ramV[i])
			}
		}
		return ColumnarSeries{
			Metric:     metric,
			Range:      rangeID,
			Unit:       unit,
			Mode:       "line",
			WindowSec:  windowSec,
			Series:     []ColumnarMeta{{Label: label, Color: color}},
			Timestamps: tsOut,
			Values:     [][]float64{vOut},
		}, true
	}

	s.mu.RUnlock()
	return ColumnarSeries{}, false
}

func capTwoSeries(ts, a, b []float64, limit int) ([]float64, []float64, []float64) {
	if len(ts) <= limit || limit <= 0 {
		return ts, a, b
	}
	outTS := make([]float64, 0, limit)
	outA := make([]float64, 0, limit)
	outB := make([]float64, 0, limit)
	for i := 0; i < limit; i++ {
		start := i * len(ts) / limit
		end := (i + 1) * len(ts) / limit
		if end <= start {
			end = start + 1
		}
		var sumA, sumB float64
		for j := start; j < end; j++ {
			sumA += a[j]
			sumB += b[j]
		}
		n := float64(end - start)
		outTS = append(outTS, ts[end-1])
		outA = append(outA, sumA/n)
		outB = append(outB, sumB/n)
	}
	return outTS, outA, outB
}

func rangeDuration(rangeID string) time.Duration {
	switch rangeID {
	case "live":
		return 5 * time.Minute
	case "6h":
		return 6 * time.Hour
	case "24h":
		return 24 * time.Hour
	case "7d":
		return 7 * 24 * time.Hour
	case "30d":
		return 30 * 24 * time.Hour
	case "90d":
		return 90 * 24 * time.Hour
	default:
		return time.Hour
	}
}

// CPUSeries returns bucket labels, total CPU % series, and per-core CPU % series.
func (s *Store) CPUSeries(buckets int) (labels []string, total []int, cores [][]int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.hasCPU || s.sysCount < 2 || buckets < 2 {
		return nil, nil, nil
	}
	n := buckets
	if s.sysCount < n {
		n = s.sysCount
	}
	totF := downsampleFloat(s.cpuTotal, s.sysHead, s.sysCount, s.capacity, n)
	total = make([]int, n)
	for i, v := range totF {
		total[i] = int(math.Round(v))
	}
	cores = make([][]int, len(s.cpuCores))
	for c := range s.cpuCores {
		cf := downsampleFloat(s.cpuCores[c], s.sysHead, s.sysCount, s.capacity, n)
		cores[c] = make([]int, n)
		for i, v := range cf {
			cores[c][i] = int(math.Round(v))
		}
	}
	oldest := s.timestamps[(s.sysHead-s.sysCount+s.capacity)%s.capacity]
	newest := s.timestamps[(s.sysHead-1+s.capacity)%s.capacity]
	span := newest.Sub(oldest)
	labels = make([]string, n)
	for i := 0; i < n; i++ {
		if i == n-1 {
			labels[i] = "Latest"
		} else if span > 0 {
			ago := time.Duration(float64(span) * float64(n-1-i) / float64(n-1))
			labels[i] = formatAgo(ago)
		} else {
			labels[i] = formatAgo(time.Duration(n-1-i) * time.Second)
		}
	}
	return labels, total, cores
}

// Sampler periodically collects live host telemetry into a Store.
type Sampler struct {
	Store      *Store
	Interval   time.Duration
	CollectSys func() system.Snapshot
	CollectNet func() (collect.InterfaceSnapshot, error)
	OnSample   func()
}

// NewHostSampler returns a Sampler bound to the live local host (/proc, /sys, Netlink).
// Slowly changing hardware sensors (hwmon/thermal/power/mmcblk) refresh every 5 s while
// fast counters (/proc/stat, meminfo, netlink stats64) refresh every tick.
func NewHostSampler(store *Store, interval time.Duration) *Sampler {
	if interval <= 0 {
		interval = time.Second
	}
	root := os.DirFS("/")
	var cachedSlow system.SlowSnapshot
	var lastSlow time.Time
	return &Sampler{
		Store:    store,
		Interval: interval,
		CollectSys: func() system.Snapshot {
			now := time.Now()
			if lastSlow.IsZero() || now.Sub(lastSlow) >= 5*time.Second {
				cachedSlow = system.CollectSlow(root)
				lastSlow = now
			}
			return system.CollectFast(root, cachedSlow)
		},
		CollectNet: collect.CollectInterfaces,
	}
}

// SampleOnce performs one immediate collection pass and records it into the Store.
func (sm *Sampler) SampleOnce() {
	sys := sm.CollectSys()
	netSnap, err := sm.CollectNet()
	if err != nil {
		netSnap = collect.InterfaceSnapshot{}
	}
	sm.Store.Record(time.Now(), sys, netSnap)
	if sm.OnSample != nil {
		sm.OnSample()
	}
}

// Run performs an initial sample and then ticks at Interval until ctx is canceled.
func (sm *Sampler) Run(ctx context.Context) {
	sm.SampleOnce()
	ticker := time.NewTicker(sm.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sm.SampleOnce()
		}
	}
}

func safeDelta(curr, prev uint64) uint64 {
	if curr < prev {
		return 0
	}
	return curr - prev
}

func downsampleFloat(buf []float64, head, count, capacity, buckets int) []float64 {
	if count == 0 || buckets <= 0 {
		return nil
	}
	if count <= buckets {
		out := make([]float64, count)
		for i := 0; i < count; i++ {
			slot := (head - count + i + capacity) % capacity
			out[i] = buf[slot]
		}
		return out
	}
	out := make([]float64, buckets)
	for b := 0; b < buckets; b++ {
		start := b * count / buckets
		end := (b + 1) * count / buckets
		if end <= start {
			end = start + 1
		}
		var sum float64
		for i := start; i < end; i++ {
			slot := (head - count + i + capacity) % capacity
			sum += buf[slot]
		}
		out[b] = sum / float64(end-start)
	}
	return out
}

func bpsToBarUnit(bps float64) int {
	if bps <= 0 {
		return 0
	}
	// Preserve sub-kilobit traffic as 1 so active links visibly draw bars.
	v := int(math.Round(bps / 1000.0))
	if v < 1 {
		return 1
	}
	return v
}

func formatAgo(d time.Duration) string {
	secs := int(math.Round(d.Seconds()))
	if secs < 60 {
		return formatInt(secs) + "s ago"
	}
	mins := secs / 60
	if mins < 60 {
		return formatInt(mins) + "m ago"
	}
	return formatInt(mins/60) + "h ago"
}

func formatInt(n int) string {
	if n == 0 {
		return "0"
	}
	var digits [20]byte
	i := len(digits)
	for n > 0 {
		i--
		digits[i] = byte('0' + n%10)
		n /= 10
	}
	return string(digits[i:])
}

// totalInterfaceSet returns the set of base physical interfaces whose byte counters
// should be summed for "iface:all" without double-counting VLAN subinterfaces,
// bridges, bonds, PPPoE, WireGuard/tunnel overlays, loopbacks, or kernel internals.
func totalInterfaceSet(netSnap collect.InterfaceSnapshot) map[string]bool {
	set := make(map[string]bool)
	for _, iface := range netSnap.Interfaces {
		if !iface.HasStats || iface.KernelInternal || iface.Parent != "" {
			continue
		}
		if iface.Kind == "Ethernet" {
			set[iface.Name] = true
		}
	}
	if len(set) > 0 {
		return set
	}
	// Fallback for environments with no classified Ethernet NICs (e.g., containers).
	for _, iface := range netSnap.Interfaces {
		if !iface.HasStats || iface.KernelInternal || iface.Parent != "" {
			continue
		}
		if iface.Kind == "Loopback" || iface.Kind == "Dummy" || iface.Kind == "Kernel" || iface.Kind == "VRF" {
			continue
		}
		set[iface.Name] = true
	}
	return set
}

func totalInterfaceNames(netSnap collect.InterfaceSnapshot) []string {
	set := totalInterfaceSet(netSnap)
	names := make([]string, 0, len(set))
	for name := range set {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// readPersistedTotal reads T2 history for "iface:all", seamlessly summing per-interface
// persisted series for any historical timestamps recorded before "iface:all" existed.
func readPersistedTotal(rf *storage.RingFile, physNames []string, since, now time.Time, maxBuckets int) (tsOut, rxOut, txOut []float64) {
	keys := make([]string, 0, 2+2*len(physNames))
	keys = append(keys, "iface:all:rx_bps", "iface:all:tx_bps")
	for _, name := range physNames {
		keys = append(keys, "iface:"+name+":rx_bps", "iface:"+name+":tx_bps")
	}
	persisted := rf.ReadRange(keys, since, now, maxBuckets)

	type aggSlot struct {
		rx, tx float64
		hasAll bool
	}
	byTS := make(map[int64]*aggSlot)
	ensure := func(sec int64) *aggSlot {
		sl, ok := byTS[sec]
		if !ok {
			sl = &aggSlot{}
			byTS[sec] = sl
		}
		return sl
	}

	allRX := persisted["iface:all:rx_bps"]
	allTX := persisted["iface:all:tx_bps"]
	for i := 0; i < len(allRX) && i < len(allTX); i++ {
		sl := ensure(allRX[i].Timestamp.Unix())
		sl.rx = allRX[i].Avg
		sl.tx = allTX[i].Avg
		sl.hasAll = true
	}

	for _, name := range physNames {
		rPts := persisted["iface:"+name+":rx_bps"]
		tPts := persisted["iface:"+name+":tx_bps"]
		for i := 0; i < len(rPts) && i < len(tPts); i++ {
			sec := rPts[i].Timestamp.Unix()
			sl := ensure(sec)
			if sl.hasAll {
				continue
			}
			sl.rx += rPts[i].Avg
			sl.tx += tPts[i].Avg
		}
	}

	if len(byTS) == 0 {
		return nil, nil, nil
	}
	secs := make([]int64, 0, len(byTS))
	for sec := range byTS {
		secs = append(secs, sec)
	}
	slices.Sort(secs)

	tsOut = make([]float64, 0, len(secs))
	rxOut = make([]float64, 0, len(secs))
	txOut = make([]float64, 0, len(secs))
	for _, sec := range secs {
		sl := byTS[sec]
		tsOut = append(tsOut, float64(sec))
		rxOut = append(rxOut, sl.rx)
		txOut = append(txOut, sl.tx)
	}
	return capTwoSeries(tsOut, rxOut, txOut, maxBuckets)
}
