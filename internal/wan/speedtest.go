package wan

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	// non-cryptographic scheduler jitter
	"math/rand/v2" // nosemgrep: go.lang.security.audit.crypto.math_random.math-random-used
	"net"
	"slices"
	"sort"
	"sync"
	"syscall"
	"time"

	"github.com/mihakralj/vyview/internal/speedtest"
	"github.com/mihakralj/vyview/internal/speedtest/output"
)

// SpeedResult is the final snapshot of one provider run.
type SpeedResult struct {
	Provider   string
	Status     string // complete, partial, error
	StopReason string
	Detail     string
	DownBps    float64
	UpBps      float64
	LatencyMs  float64
	JitterMs   float64 // 0 when the provider reports none
	DownBytes  int64
	UpBytes    int64
	At         time.Time
}

// Usable reports whether the result carries a measurement worth charting.
func (r SpeedResult) Usable() bool {
	return r.StopReason != "rate_limited" && (r.Status == "complete" || r.Status == "partial") && (r.DownBps > 0 || r.UpBps > 0)
}

// SpeedRun is one scheduled slot: the one provider measured in it.
type SpeedRun struct {
	At      time.Time // start
	Done    time.Time
	Results []SpeedResult
}

// Medians returns the median download, upload, and latency of usable results; NaN when none.
func (r SpeedRun) Medians() (down, up, latency float64) {
	var ds, us, ls []float64
	for _, res := range r.Results {
		if !res.Usable() {
			continue
		}
		if res.DownBps > 0 {
			ds = append(ds, res.DownBps)
		}
		if res.UpBps > 0 {
			us = append(us, res.UpBps)
		}
		if res.LatencyMs > 0 {
			ls = append(ls, res.LatencyMs)
		}
	}
	return median(ds), median(us), median(ls)
}

func median(v []float64) float64 {
	if len(v) == 0 {
		return math.NaN()
	}
	sort.Float64s(v)
	mid := len(v) / 2
	if len(v)%2 == 1 {
		return v[mid]
	}
	return (v[mid-1] + v[mid]) / 2
}

// speedResult converts a provider's final snapshot. A measurement that
// ended without a terminal snapshot is an error, described by err.
func speedResult(provider string, final output.Instrumentation, ok bool, err error) SpeedResult {
	res := SpeedResult{Provider: provider, Status: output.StatusError, Detail: "No result reported"}
	if err != nil {
		res.Detail = err.Error()
	}
	if !ok || final.Status == "" || final.Status == output.StatusRunning {
		return res
	}
	if err == nil {
		res.Detail = ""
	}
	res.Status, res.StopReason = final.Status, final.StopReason
	res.DownBps, res.UpBps, res.LatencyMs = value(final.DownloadBPS), value(final.UploadBPS), value(final.LatencyMS)
	res.JitterMs = value(final.JitterMS)
	res.DownBytes, res.UpBytes = clampInt64(count(final.DownloadBytes)), clampInt64(count(final.UploadBytes))
	return res
}

func clampInt64(v uint64) int64 {
	if v > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(v)
}

func value(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

func count(p *uint64) uint64 {
	if p == nil {
		return 0
	}
	return *p
}

// SpeedStatus is the tester state shown on the WAN page.
type SpeedStatus struct {
	Enabled      bool
	Providers    []string // configured, in run order
	HasRun       bool
	Running      string // provider currently measuring
	Offline      string // why the last internet check failed; empty once one succeeds
	Latest       SpeedRun
	Recent       map[string]SpeedResult // newest result per provider measured by this process
	Next         time.Time              // next run, or the next internet check while Offline
	Interval     time.Duration
	Due          map[string]time.Time // earliest next run of providers with a MinInterval
	Last         map[string]time.Time // last attempt per provider, measured or restored
	Upcoming     map[string]time.Time // projected next run per provider
	Initializing bool                 // attempting each provider once to seed empty history
	Disabled     map[string]bool      // configured providers switched off on the WAN page
	// SwitchesSaved reports that provider switches survive a restart.
	SwitchesSaved bool
	// RunNow holds, per provider, why an on-demand run cannot start now; nil
	// when it can. It is nil when the scheduler is not running.
	RunNow map[string]error
}

// InitialCooldown leaves the link idle between attempts in the initial sweep,
// and between any run and an on-demand run.
const InitialCooldown = 2 * time.Minute

// Reasons RunNow refuses a run.
var (
	ErrSpeedTestsOff    = errors.New("speed tests are off")
	ErrUnknownProvider  = errors.New("unknown speed-test provider")
	ErrSpeedTestBusy    = errors.New("another speed test is running")
	ErrSpeedTestOffline = errors.New("waiting for an internet connection")
	ErrProviderDisabled = errors.New("speed-test provider is switched off")
)

// WaitError reports that a run may not start before Until.
type WaitError struct {
	Reason string
	Until  time.Time
}

func (e *WaitError) Error() string {
	return e.Reason + " until " + e.Until.UTC().Format("15:04:05") + " UTC"
}

// Internet checks before a run: the whole check, and each connection attempt.
const (
	onlineCheckTimeout = 15 * time.Second
	onlineDialTimeout  = 5 * time.Second
)

// SpeedTester runs one in-process provider per Interval, rotating through
// them so tests never overlap and each gets an even share of the day. A due
// run starts only once Online succeeds.
type SpeedTester struct {
	Providers  []speedtest.Provider
	Interval   time.Duration
	FirstDelay time.Duration
	// InitialSweep attempts every provider once with a cooldown before normal rotation.
	InitialSweep bool
	// Online checks for an internet connection before each run; nil skips the check.
	Online func(context.Context) error
	// Retry is the wait between internet checks while offline.
	Retry time.Duration
	OnRun func(SpeedRun)
	// Persist saves the switched-off providers, sorted, before SetEnabled
	// applies them; an error leaves the set unchanged. Nil keeps it in memory.
	Persist func(disabled []string) error

	mu        sync.Mutex
	persistMu sync.Mutex // serializes Persist disk I/O outside mu so Status() never stalls on fsync
	disabled  map[string]bool
	status   SpeedStatus
	kick     chan struct{}
	manual   chan string
	looping  bool
	initial  []speedtest.Provider // remaining providers in the initial sweep
	// onDemand marks Running as a Run now request, which takes no rotation slot.
	onDemand bool
}

// NewSpeedTester schedules providers, the defaults when empty, every interval.
// A run waits until one of the providers' endpoints accepts a TCP connection.
func NewSpeedTester(providers []speedtest.Provider, interval time.Duration) *SpeedTester {
	if len(providers) == 0 {
		providers = speedtest.Defaults()
	}
	var endpoints []string
	for _, p := range providers {
		if p.Endpoint != "" && !slices.Contains(endpoints, p.Endpoint) {
			endpoints = append(endpoints, p.Endpoint)
		}
	}
	return &SpeedTester{Providers: providers, Interval: interval, FirstDelay: 5 * time.Minute,
		Online: connectAny(endpoints), Retry: time.Minute}
}

// connectAny returns a check that succeeds once a TCP connection to one of
// endpoints opens, trying them in order. Without endpoints there is nothing to check.
func connectAny(endpoints []string) func(context.Context) error {
	return func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, onlineCheckTimeout)
		defer cancel()
		dialer := net.Dialer{Timeout: onlineDialTimeout}
		var err error
		for _, endpoint := range endpoints {
			var conn net.Conn
			if conn, err = dialer.DialContext(ctx, "tcp", endpoint); err == nil {
				_ = conn.Close()
				return nil
			}
			if ctx.Err() != nil {
				break
			}
		}
		return err
	}
}

// offlineReason names why an internet check failed, for the WAN page.
func offlineReason(err error) string {
	var dnsErr *net.DNSError
	var netErr net.Error
	switch {
	case noRoute(err):
		return "no route to the internet"
	case errors.As(err, &dnsErr):
		return "DNS lookup failed"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return "connection timed out"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused"
	default:
		return "connection failed"
	}
}

// Status returns a copy of the tester state; a nil tester is disabled.
func (t *SpeedTester) Status() SpeedStatus {
	if t == nil {
		return SpeedStatus{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.status
	st.Enabled = len(t.Providers) > 0
	for _, p := range t.Providers {
		st.Providers = append(st.Providers, p.Name)
	}
	st.Interval = t.Interval
	st.Initializing = len(t.initial) > 0
	st.Disabled = maps.Clone(t.disabled)
	st.SwitchesSaved = t.Persist != nil
	st.Latest.Results = append([]SpeedResult(nil), t.status.Latest.Results...)
	st.Due = maps.Clone(t.status.Due)
	st.Recent = maps.Clone(t.status.Recent)
	st.Last = maps.Clone(t.status.Last)
	st.Upcoming = t.upcoming()
	if t.looping {
		now := time.Now()
		st.RunNow = make(map[string]error, len(t.Providers))
		for _, p := range t.Providers {
			st.RunNow[p.Name] = t.runBlocked(p.Name, now)
		}
	}
	return st
}

// runBlocked returns why provider name cannot start on demand at now, or nil.
// It enforces one run at a time, the provider's MinInterval, and a server's
// Retry-After. Scheduled runs keep their own gap after a manual one. t.mu is held.
func (t *SpeedTester) runBlocked(name string, now time.Time) error {
	if !t.looping || len(t.Providers) == 0 {
		return ErrSpeedTestsOff
	}
	if !slices.ContainsFunc(t.Providers, func(p speedtest.Provider) bool { return p.Name == name }) {
		return ErrUnknownProvider
	}
	if t.disabled[name] {
		return ErrProviderDisabled
	}
	if t.status.Running != "" || len(t.manual) > 0 {
		return ErrSpeedTestBusy
	}
	if t.status.Offline != "" {
		return ErrSpeedTestOffline
	}
	if due := t.status.Due[name]; now.Before(due) {
		return &WaitError{Reason: name + " limits how often it may run", Until: due}
	}
	return nil
}

// Enabled reports whether provider name takes part in the rotation.
func (t *SpeedTester) Enabled(name string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.disabled[name]
}

// SetEnabled switches provider name in or out of the rotation, the initial
// sweep and Run now. A run already measuring finishes. The slot grid is
// untouched: a switched-off provider's slots go to the others, and with every
// provider off the slots pass without a run.
func (t *SpeedTester) SetEnabled(name string, on bool) error {
	if t == nil {
		return ErrSpeedTestsOff
	}
	t.persistMu.Lock()
	defer t.persistMu.Unlock()

	t.mu.Lock()
	if !slices.ContainsFunc(t.Providers, func(p speedtest.Provider) bool { return p.Name == name }) {
		t.mu.Unlock()
		return ErrUnknownProvider
	}
	if t.disabled[name] == !on {
		t.mu.Unlock()
		return nil
	}
	next := maps.Clone(t.disabled)
	if next == nil {
		next = map[string]bool{}
	}
	if on {
		delete(next, name)
	} else {
		next[name] = true
	}
	persist := t.Persist
	t.mu.Unlock()

	if persist != nil {
		if err := persist(slices.Sorted(maps.Keys(next))); err != nil {
			return err
		}
	}

	t.mu.Lock()
	t.disabled = next
	if !on {
		t.initial = slices.DeleteFunc(t.initial, func(p speedtest.Provider) bool { return p.Name == name })
	}
	t.mu.Unlock()
	return nil
}

// active returns the providers that are switched on, in run order. t.mu is held.
func (t *SpeedTester) active() []speedtest.Provider {
	if len(t.disabled) == 0 {
		return t.Providers
	}
	return slices.DeleteFunc(slices.Clone(t.Providers), func(p speedtest.Provider) bool { return t.disabled[p.Name] })
}

// RunNow asks the scheduler to measure provider name immediately, outside the
// rotation: scheduled slots and the rotation order stay as they were. It
// returns why the run cannot start, or nil once it is queued; the run itself
// still waits for a successful internet check.
func (t *SpeedTester) RunNow(name string) error {
	if t == nil {
		return ErrSpeedTestsOff
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.runBlocked(name, time.Now()); err != nil {
		return err
	}
	select {
	case t.manual <- name:
		t.status.Running, t.onDemand = name, true
		return nil
	default:
		return ErrSpeedTestBusy
	}
}

// RanAt records that provider name was attempted at. The rotation runs the
// provider waiting longest next, and a provider with a MinInterval next runs
// after it plus up to half of it again, at random.
func (t *SpeedTester) RanAt(name string, at time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ranAt(name, at)
}

func (t *SpeedTester) ranAt(name string, at time.Time) {
	i := slices.IndexFunc(t.Providers, func(p speedtest.Provider) bool { return p.Name == name })
	if i < 0 {
		return
	}
	if t.status.Last == nil {
		t.status.Last = map[string]time.Time{}
	}
	if at.After(t.status.Last[name]) {
		t.status.Last[name] = at
	}
	gap := t.Providers[i].MinInterval
	if gap <= 0 {
		return
	}
	if t.status.Due == nil {
		t.status.Due = map[string]time.Time{}
	}
	t.status.Due[name] = at.Add(gap + rand.N(gap/2+1)) //nolint:gosec // G404: non-cryptographic schedule jitter
}

// pick returns the index of the provider to run at now: of those past their
// MinInterval, the one whose last attempt is oldest, in configured order on a
// tie. It returns -1 when none is due.
func pick(providers []speedtest.Provider, last, due map[string]time.Time, now time.Time) int {
	best := -1
	for i, p := range providers {
		if now.Before(due[p.Name]) {
			continue
		}
		if best < 0 || last[p.Name].Before(last[providers[best].Name]) {
			best = i
		}
	}
	return best
}

// upcoming projects the rotation forward from the next slot and returns when
// each provider runs next. A MinInterval is projected at its minimum.
func (t *SpeedTester) upcoming() map[string]time.Time {
	active := t.active()
	if len(active) == 0 || t.Interval <= 0 || t.status.Next.IsZero() {
		return nil
	}
	last, due := maps.Clone(t.status.Last), maps.Clone(t.status.Due)
	if last == nil {
		last = map[string]time.Time{}
	}
	if due == nil {
		due = map[string]time.Time{}
	}
	slot := t.status.Next
	initial := slices.Clone(t.initial)
	// step mirrors Run: cooldowns inside the sweep, then Interval boundaries.
	step := func(slot time.Time, sweepSlot bool) time.Time {
		switch {
		case len(initial) > 0:
			return slot.Add(InitialCooldown)
		case sweepSlot:
			return SlotAt(slot.Add(InitialCooldown), t.Interval)
		default:
			return SlotAt(slot.Add(time.Nanosecond), t.Interval)
		}
	}
	if t.status.Running != "" && t.onDemand {
		// A manual run during the sweep counts as that provider's sweep run.
		running := func(p speedtest.Provider) bool { return p.Name == t.status.Running }
		if slices.ContainsFunc(initial, running) {
			if initial = slices.DeleteFunc(initial, running); len(initial) == 0 {
				slot = SlotAt(later(slot, time.Now().Add(InitialCooldown)), t.Interval)
			}
		}
	} else if t.status.Running != "" {
		// The current slot is taken; Next moves on once the run ends.
		sweepSlot := len(initial) > 0
		initial = slices.DeleteFunc(initial, func(p speedtest.Provider) bool { return p.Name == t.status.Running })
		if now := time.Now(); slot.Before(now) {
			slot = now
		}
		last[t.status.Running] = slot
		slot = step(slot, sweepSlot)
	}
	out := make(map[string]time.Time, len(active))
	for n := 0; n < 4*len(active) && len(out) < len(active); n++ {
		providers := active
		order := last
		sweepSlot := len(initial) > 0
		if sweepSlot {
			providers = initial
			order = nil
		}
		if i := pick(providers, order, due, slot); i >= 0 {
			p := providers[i]
			if _, ok := out[p.Name]; !ok {
				out[p.Name] = slot
			}
			last[p.Name] = slot
			if p.MinInterval > 0 {
				due[p.Name] = slot.Add(p.MinInterval)
			}
			if sweepSlot {
				initial = slices.Delete(initial, i, i+1)
			}
		}
		slot = step(slot, sweepSlot)
	}
	return out
}

// KickFirstRun starts the initial sweep now if Run is waiting for it. It never
// adds a run: with retained history (no sweep), once any run has finished or
// one is measuring, it does nothing, so the hourly grid is never moved; while
// the last internet check failed it leaves the retries to Run.
func (t *SpeedTester) KickFirstRun() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.looping || len(t.initial) == 0 || t.status.HasRun || t.status.Running != "" || t.status.Offline != "" || len(t.Providers) == 0 {
		return false
	}
	active := t.active()
	i := pick(active, t.status.Last, t.status.Due, time.Now())
	if i < 0 {
		return false
	}
	select {
	case t.kick <- struct{}{}:
		t.status.Running = active[i].Name
		return true
	default:
		return false
	}
}

// Run waits FirstDelay, or until KickFirstRun, then measures until ctx ends.
// InitialSweep uses a completion-to-start cooldown between providers. After
// the first measurements, scheduled runs start on Interval boundaries (the top
// of each hour by default): the first boundary at least InitialCooldown after
// the sweep, then every Interval. A due run waits for an internet connection,
// checking every Retry, and the schedule resumes at the next boundary. Run now
// requests never move a slot.
func (t *SpeedTester) Run(ctx context.Context) {
	if t == nil || t.Interval <= 0 || ctx.Err() != nil {
		return
	}
	kick := make(chan struct{}, 1)
	manual := make(chan string, 1)
	t.mu.Lock()
	t.kick, t.manual, t.looping = kick, manual, true
	if t.InitialSweep {
		t.initial = slices.Clone(t.active())
	}
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		t.looping, t.status.Running, t.onDemand = false, "", false
		t.mu.Unlock()
	}()
	next := time.Now().Add(t.FirstDelay)
	for {
		t.mu.Lock()
		t.status.Next = next
		t.mu.Unlock()
		timer := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		case <-kick:
			timer.Stop()
			if t.Status().HasRun {
				continue
			}
			next = time.Now()
		case name := <-manual:
			timer.Stop()
			sweeping := t.Status().Initializing
			t.runManual(ctx, name)
			if ctx.Err() != nil {
				return
			}
			if sweeping && !t.Status().Initializing {
				// The manual run was the last provider the sweep still needed.
				next = t.notBeforeDue(SlotAt(later(next, time.Now().Add(InitialCooldown)), t.Interval))
				log.Printf("WAN speed tests: initial sweep finished; one every %s from %s", t.Interval, next.UTC().Format("15:04 UTC"))
			} else if t.Status().Offline != "" {
				// Re-check connectivity on the short offline retry cadence rather than
				// staying trapped in Offline until the next hourly slot.
				next = time.Now().Add(t.retry())
			}
			continue
		}
		if !t.online(ctx) {
			if ctx.Err() != nil {
				return
			}
			next = time.Now().Add(t.retry())
			continue
		}
		initial := t.Status().Initializing
		run := t.RunOnce(ctx)
		if initial && len(run.Results) > 0 {
			if t.Status().Initializing {
				next = t.notBeforeDue(run.Done.Add(InitialCooldown))
				continue
			}
			next = t.notBeforeDue(SlotAt(run.Done.Add(InitialCooldown), t.Interval))
			log.Printf("WAN speed tests: initial sweep finished; one every %s from %s", t.Interval, next.UTC().Format("15:04 UTC"))
			continue
		}
		next = SlotAt(next.Add(time.Nanosecond), t.Interval)
		if now := time.Now(); !next.After(now) {
			next = SlotAt(now, t.Interval)
		}
		next = t.notBeforeDue(next)
	}
}

// online runs the internet check and records the outcome; changes are logged once.
func (t *SpeedTester) online(ctx context.Context) bool {
	if t.Online == nil {
		return true
	}
	err := t.Online(ctx)
	if ctx.Err() != nil {
		return false
	}
	reason := ""
	if err != nil {
		reason = offlineReason(err)
	}
	t.mu.Lock()
	was := t.status.Offline
	t.status.Offline = reason
	if reason != "" {
		t.status.Running, t.onDemand = "", false
	}
	t.mu.Unlock()
	switch {
	case reason != "" && was == "":
		log.Printf("WAN speed tests: waiting for an internet connection (%v); checking every %s", err, t.retry())
	case reason == "" && was != "":
		log.Print("WAN speed tests: internet connection detected")
	}
	return reason == ""
}

func (t *SpeedTester) retry() time.Duration {
	if t.Retry > 0 {
		return t.Retry
	}
	return time.Minute
}

type retryAfterError interface {
	RetryAfterUntil(time.Time) (time.Time, bool)
}

func retryAfterUntil(err error, now time.Time) (time.Time, bool) {
	var retry retryAfterError
	if !errors.As(err, &retry) {
		return time.Time{}, false
	}
	return retry.RetryAfterUntil(now)
}

// maxRetryAfter caps server-supplied Retry-After windows so a hostile or
// misconfigured remote response cannot permanently wedge a provider or group.
const maxRetryAfter = 24 * time.Hour

// holdUntil keeps p, and every provider sharing its limitGroup, from
// running before until, as a server's Retry-After asks. Other providers keep
// their turns. t.mu is held.
func (t *SpeedTester) holdUntil(p speedtest.Provider, until time.Time) {
	if capTime := time.Now().Add(maxRetryAfter); until.After(capTime) {
		until = capTime
	}
	group := limitGroup(p)
	for _, q := range t.Providers {
		if q.Name != p.Name && (group == "" || limitGroup(q) != group) {
			continue
		}
		if t.status.Due == nil {
			t.status.Due = map[string]time.Time{}
		}
		if until.After(t.status.Due[q.Name]) {
			t.status.Due[q.Name] = until
		}
	}
}

func limitGroup(p speedtest.Provider) string {
	if p.LimitGroup != "" {
		return p.LimitGroup
	}
	if host, _, err := net.SplitHostPort(p.Endpoint); err == nil {
		return host
	}
	return p.Endpoint
}

// notBeforeDue moves next to the first slot at which a provider may run when
// every provider that could take it is still held by its MinInterval or a
// Retry-After. During the initial sweep that is the earliest due time itself.
func (t *SpeedTester) notBeforeDue(next time.Time) time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	providers := t.active()
	order := t.status.Last
	if len(t.initial) > 0 {
		providers, order = t.initial, nil
	}
	if len(providers) == 0 || pick(providers, order, t.status.Due, next) >= 0 {
		return next
	}
	var earliest time.Time
	for _, p := range providers {
		if due := t.status.Due[p.Name]; earliest.IsZero() || due.Before(earliest) {
			earliest = due
		}
	}
	if !earliest.After(next) {
		return next
	}
	if len(t.initial) > 0 {
		return earliest
	}
	return SlotAt(earliest, t.Interval)
}

// SlotAt returns the first Interval boundary at or after at. Boundaries count
// from the zero time, so an hourly interval lands on the top of each UTC hour.
func SlotAt(at time.Time, interval time.Duration) time.Time {
	if interval <= 0 {
		return at
	}
	slot := at.Truncate(interval)
	if slot.Before(at) {
		slot = slot.Add(interval)
	}
	return slot
}

// RunOnce measures the provider whose turn it is and reports the run to
// OnRun. With no provider due it measures nothing and reports no run.
func (t *SpeedTester) RunOnce(ctx context.Context) SpeedRun {
	run := SpeedRun{At: time.Now().UTC()}
	started := time.Now()
	t.mu.Lock()
	providers := t.active()
	order := t.status.Last
	if len(t.initial) > 0 {
		providers = t.initial
		order = nil
	}
	i := pick(providers, order, t.status.Due, started)
	if i < 0 || ctx.Err() != nil {
		t.status.Running = ""
		t.mu.Unlock()
		return run
	}
	p := providers[i]
	t.status.Running, t.onDemand = p.Name, false
	t.ranAt(p.Name, started)
	t.mu.Unlock()
	log.Printf("WAN speed tests: scheduled %s run started", p.Name)
	return t.measure(ctx, p, run)
}

// runManual measures a provider queued by RunNow once the internet check
// passes. It records the provider's MinInterval but not its turn in the
// rotation, so the schedule is unchanged. During the initial sweep it counts
// as that provider's sweep run, so the provider is not measured twice.
func (t *SpeedTester) runManual(ctx context.Context, name string) {
	if !t.online(ctx) {
		return
	}
	run := SpeedRun{At: time.Now().UTC()}
	t.mu.Lock()
	i := slices.IndexFunc(t.Providers, func(p speedtest.Provider) bool { return p.Name == name })
	// A scheduled run may have taken the slot while this request was queued.
	blocked := i < 0 || t.disabled[name] || ctx.Err() != nil || run.At.Before(t.status.Due[name])
	if blocked {
		t.status.Running, t.onDemand = "", false
		t.mu.Unlock()
		log.Printf("WAN speed tests: on-demand %s run dropped; its provider limits no longer allow it", name)
		return
	}
	p := t.Providers[i]
	t.status.Running, t.onDemand = p.Name, true
	if slices.ContainsFunc(t.initial, func(q speedtest.Provider) bool { return q.Name == p.Name }) {
		t.ranAt(p.Name, run.At)
	}
	if p.MinInterval > 0 {
		if t.status.Due == nil {
			t.status.Due = map[string]time.Time{}
		}
		t.status.Due[p.Name] = run.At.Add(p.MinInterval + rand.N(p.MinInterval/2+1)) //nolint:gosec // G404: non-cryptographic schedule jitter
	}
	t.mu.Unlock()
	log.Printf("WAN speed tests: on-demand %s run started", p.Name)
	t.measure(ctx, p, run)
}

// measure runs p, records its result and reports the run to OnRun.
func (t *SpeedTester) measure(ctx context.Context, p speedtest.Provider, run SpeedRun) SpeedRun {
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = speedtest.DefaultTimeout
	}
	pctx, cancel := context.WithTimeout(ctx, timeout)
	final, ok, err := p.Measure(pctx)
	timedOut := errors.Is(pctx.Err(), context.DeadlineExceeded)
	cancel()

	res := speedResult(p.Name, final, ok, err)
	res.At = time.Now().UTC()
	if timedOut && !res.Usable() {
		res.Detail = "Timed out after " + timeout.String()
	}
	retryUntil, hasRetry := retryAfterUntil(err, time.Now())
	run.Results = append(run.Results, res)
	run.Done = time.Now().UTC()

	t.mu.Lock()
	if hasRetry {
		t.holdUntil(p, retryUntil)
	}
	if t.status.Recent == nil {
		t.status.Recent = map[string]SpeedResult{}
	}
	t.status.Recent[p.Name] = res
	t.status.Running, t.onDemand = "", false
	t.status.HasRun = true
	t.status.Latest = run
	t.initial = slices.DeleteFunc(t.initial, func(p speedtest.Provider) bool { return p.Name == res.Provider })
	t.mu.Unlock()
	log.Printf("WAN speed tests: %s", outcomeLine(res))
	if t.OnRun != nil {
		t.OnRun(run)
	}
	return run
}

// outcomeLine names a run's result for the journal; failed runs keep no
// history, so this line is their only lasting record.
func outcomeLine(r SpeedResult) string {
	if !r.Usable() {
		reason := r.Detail
		if reason == "" {
			reason = cmp.Or(r.StopReason, r.Status)
		}
		return r.Provider + " run failed: " + reason
	}
	status := "complete"
	if r.Status != "complete" {
		status = "partial (" + cmp.Or(r.StopReason, r.Status) + ")"
	}
	return fmt.Sprintf("%s run %s: %s down, %s up, %.1f ms", r.Provider, status, bitRate(r.DownBps), bitRate(r.UpBps), r.LatencyMs)
}

func bitRate(bps float64) string {
	switch {
	case bps >= 1e9:
		return fmt.Sprintf("%.2f Gbit/s", bps/1e9)
	case bps >= 1e6:
		return fmt.Sprintf("%.1f Mbit/s", bps/1e6)
	default:
		return fmt.Sprintf("%.0f kbit/s", bps/1e3)
	}
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
