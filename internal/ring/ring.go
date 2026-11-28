package ring

import (
	"context"
	"math"
	"os"
	"sync"
	"time"

	"github.com/mihakralj/vyview/internal/collect"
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
	Timestamp  time.Time
	Samples    int
	System     system.Snapshot
	Interfaces collect.InterfaceSnapshot
	CPUTotal   float64
	CPUCores   []float64
	HasCPU     bool
	Rates      map[string]InterfaceRates
}

// SeriesPoint represents a single downsampled RX/TX point for overview/detail charts.
type SeriesPoint struct {
	Label string
	RxBps float64
	TxBps float64
}

type ifaceSeries struct {
	rxBps     []float64
	txBps     []float64
	rxPps     []float64
	txPps     []float64
	rxErr     []uint64
	txErr     []uint64
	rxDrop    []uint64
	txDrop    []uint64
	lastRaw   collect.Counters
	lastTS    time.Time
	hasLast   bool
	head      int
	count     int
}

func newIfaceSeries(capacity int) *ifaceSeries {
	return &ifaceSeries{
		rxBps:  make([]float64, capacity),
		txBps:  make([]float64, capacity),
		rxPps:  make([]float64, capacity),
		txPps:  make([]float64, capacity),
		rxErr:  make([]uint64, capacity),
		txErr:  make([]uint64, capacity),
		rxDrop: make([]uint64, capacity),
		txDrop: make([]uint64, capacity),
	}
}

// Store is a bounded Structure-of-Arrays (SoA) RAM ring for live telemetry.
// Single writer updates under write lock; HTTP readers copy slices under RLock.
type Store struct {
	mu       sync.RWMutex
	capacity int

	timestamps []time.Time
	cpuTotal   []float64
	cpuCores   [][]float64
	memUsedPct []float64
	tempMaxC   []float64
	sysHead    int
	sysCount   int

	lastCPUs []system.CPUStat
	hasCPU   bool
	curCPU   float64
	curCores []float64

	ifaces map[string]*ifaceSeries

	latestSys   system.Snapshot
	latestNet   collect.InterfaceSnapshot
	latestTS    time.Time
	hasSnapshot bool
}

// NewStore creates a fixed-capacity SoA ring buffer. capacity defaults to 3600
// (1 hour at 1 s sampling) if <= 0.
func NewStore(capacity int) *Store {
	if capacity <= 0 {
		capacity = 3600
	}
	return &Store{
		capacity:   capacity,
		timestamps: make([]time.Time, capacity),
		cpuTotal:   make([]float64, capacity),
		memUsedPct: make([]float64, capacity),
		tempMaxC:   make([]float64, capacity),
		ifaces:     make(map[string]*ifaceSeries),
	}
}

// Record ingests one point-in-time system + interface sample, computing exact
// counter deltas and writing into the fixed-size SoA ring slots.
func (s *Store) Record(ts time.Time, sys system.Snapshot, netSnap collect.InterfaceSnapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()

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
	if len(sys.CPUs) > 0 {
		s.lastCPUs = append(s.lastCPUs[:0], sys.CPUs...)
	}
	if gotCPU {
		s.hasCPU = true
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
	s.sysHead = (s.sysHead + 1) % s.capacity
	if s.sysCount < s.capacity {
		s.sysCount++
	}

	// Per-interface counter delta recording.
	for _, iface := range netSnap.Interfaces {
		if !iface.HasStats {
			continue
		}
		ser, ok := s.ifaces[iface.Name]
		if !ok {
			ser = newIfaceSeries(s.capacity)
			s.ifaces[iface.Name] = ser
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

				p := ser.head
				ser.rxBps[p] = float64(rxB) * 8.0 / dt
				ser.txBps[p] = float64(txB) * 8.0 / dt
				ser.rxPps[p] = float64(rxP) / dt
				ser.txPps[p] = float64(txP) / dt
				ser.rxErr[p] = rxE
				ser.txErr[p] = txE
				ser.rxDrop[p] = rxD
				ser.txDrop[p] = txD
				ser.head = (ser.head + 1) % s.capacity
				if ser.count < s.capacity {
					ser.count++
				}
			}
		}
		ser.lastRaw = iface.Counters
		ser.lastTS = ts
		ser.hasLast = true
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
		if ser.count == 0 {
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
func (s *Store) InterfaceSeries(name string, buckets int) []SeriesPoint {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if buckets < 2 {
		return nil
	}
	ser, ok := s.ifaces[name]
	if !ok || ser.count < 2 {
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
