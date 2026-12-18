package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/mihakralj/vyview/internal/aidiag"
	"github.com/mihakralj/vyview/internal/auth"
	"github.com/mihakralj/vyview/internal/containers"
	webui "github.com/mihakralj/vyview/internal/demo"
	"github.com/mihakralj/vyview/internal/diag"
	"github.com/mihakralj/vyview/internal/live"
	"github.com/mihakralj/vyview/internal/metrics"
	"github.com/mihakralj/vyview/internal/probe"
	"github.com/mihakralj/vyview/internal/release"
	"github.com/mihakralj/vyview/internal/ring"
	"github.com/mihakralj/vyview/internal/settings"
	"github.com/mihakralj/vyview/internal/speedtest"
	"github.com/mihakralj/vyview/internal/sse"
	"github.com/mihakralj/vyview/internal/storage"
	"github.com/mihakralj/vyview/internal/wan"
)

func main() {
	// A private flag set: linked M-Lab packages register -locate.url and
	// -anonymize.ip on flag.CommandLine during init.
	flags := flag.NewFlagSet("vyview", flag.ExitOnError)
	addr := flags.String("addr", "127.0.0.1:8080", "TCP listen address for the HTTP server (ignored when -unix is set)")
	unixSock := flags.String("unix", "", "UNIX domain socket path for reverse-proxy HTTP serving (e.g. /run/vyview-web/web.sock)")
	allowLAN := flags.Bool("allow-lan", false, "allow binding to non-loopback LAN/router addresses")
	mode := flags.String("mode", "live", "run mode: live (web dashboard), probe (CAP_NET_ADMIN UNIX socket helper), or podman-export (Podman snapshot writer for the probe)")
	authMode := flags.String("auth", "vyos", "authentication mode in live mode: vyos (VyOS OS login + trusted-proxy mTLS), mtls, or off")
	interval := flags.Duration("interval", time.Second, "telemetry sampling interval in live mode")
	dataPath := flags.String("data-path", "auto", "persistent vyview.ring path (auto, none, or file path)")
	profile := flags.String("profile", "lean", "storage profile for vyview.ring: lean, compact, or full")
	probeSock := flags.String("probe-sock", probe.DefaultSocketPath, "UNIX socket path for vyview-probe (set to 'none' to disable)")
	speedTests := flags.Bool("speedtest", false, "run scheduled WAN bandwidth tests in live mode once an internet connection is detected; each full run moves several GB (off by default; -speedtest=true turns them on)")
	netspeedBin := flags.String("netspeed", "", "deprecated and ignored: the speed-test providers are built in; use -speedtest=true to turn them on")
	speedInterval := flags.Duration("speedtest-interval", time.Hour, "interval between WAN speed-test runs (0 disables)")
	speedProviders := flags.String("speedtest-providers", "", "comma-separated speed-test providers to run (default: ookla,fast,fastly,apple,mlab,cloudflare; waveform runs only when listed)")
	podmanState := flags.String("podman-state", containers.DefaultStatePath, "Podman snapshot file written by podman-export mode and read by probe mode")
	updateURL := flags.String("update-url", release.DefaultFeedURL, "release feed (version.json) checked every 12 h for a newer vyview; 'none' disables")
	showVersion := flags.Bool("version", false, "print the vyview version and exit")
	aiAccounts := flags.Bool("ai-accounts", true, "allow signed-in dashboard users to connect a ChatGPT or Gemini account for AI Diagnostics (tokens stay in memory)")
	geminiClient := flags.String("ai-gemini-oauth-client", "", "Google Cloud Desktop-app OAuth client JSON that enables Gemini account sign-in")
	geminiProject := flags.String("ai-gemini-project", "", "Google Cloud project ID billed for Gemini account requests (required with -ai-gemini-oauth-client)")
	_ = flags.Parse(os.Args[1:])

	if *showVersion {
		fmt.Println("vyview", release.Version)
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if *mode == "probe" {
		log.Printf("vyview-probe %s read-only UNIX socket: %s", release.Version, *probeSock)
		srv := &probe.Server{PodmanState: *podmanState}
		if err := srv.ListenAndServe(ctx, *probeSock); err != nil {
			log.Fatalf("vyview-probe failed: %v", err)
		}
		return
	}

	if *mode == "podman-export" {
		log.Printf("vyview-podman %s read-only Podman snapshot: %s every %s", release.Version, *podmanState, containers.DefaultExportInterval)
		src := &containers.Source{}
		if err := containers.Export(ctx, src, *podmanState, containers.DefaultExportInterval, log.Printf); err != nil {
			log.Fatalf("vyview-podman failed: %v", err)
		}
		return
	}

	if *mode != "live" {
		log.Fatalf("unknown -mode %q (expected live, probe, or podman-export)", *mode)
	}

	if *unixSock == "" {
		host, _, err := net.SplitHostPort(*addr)
		if err != nil {
			log.Fatalf("invalid listen address: %v", err)
		}
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
			if *authMode == "vyos" {
				log.Fatal("VyOS password login requires an HTTPS reverse proxy with -unix, or a loopback listener")
			}
			if !*allowLAN {
				log.Fatal("server must listen on a loopback IP address (pass -allow-lan or -unix)")
			}
		}
	}

	log.Printf("vyview %s", release.Version)
	uiOpts, err := startUpdateCheck(ctx, *updateURL)
	if err != nil {
		log.Fatal(err)
	}

	var ringFile *storage.RingFile
	listenDesc := *addr
	if *unixSock != "" {
		listenDesc = "unix://" + *unixSock
	}
	ringStore := ring.NewStore(3600)
	targetPath := *dataPath
	if targetPath == "auto" {
		targetPath = storage.DefaultDataPath()
	}
	if targetPath != "" && targetPath != "none" {
		rf, openErr := storage.Open(storage.Options{
			Path:    targetPath,
			Profile: storage.ParseProfile(*profile),
		})
		if openErr != nil {
			log.Printf("vyview.ring fallback to live-only (%s): %v", targetPath, openErr)
			ringStore.AttachStorage(nil, openErr.Error())
		} else {
			ringFile = rf
			ringStore.AttachStorage(rf, "")
			h := rf.Health()
			log.Printf("Persistent datastore: %s (%s, %d MiB, %d series, %d T2 slots)",
				h.Path, h.Profile, h.FileBytes>>20, h.SeriesCount, h.T2SlotsWritten)
		}
	}
	hub := sse.NewHub()
	sampler := ring.NewHostSampler(ringStore, *interval)
	sampler.OnSample = hub.Notify
	sampler.SampleOnce()
	go sampler.Run(ctx)
	prov := live.NewProviderWithHub(ringStore, hub)
	prov.SampleInterval = sampler.Interval
	diagCol := diag.NewCollector(ringStore)
	prov.Diag = diagCol
	var pc *probe.Client
	if *probeSock != "" && *probeSock != "none" {
		pc = probe.NewClient(*probeSock)
		prov.Probe = pc
		diagCol.HelperICMP = pc.Ping
	}
	go diagCol.Run(ctx)
	if *netspeedBin != "" {
		log.Printf("-netspeed is deprecated and ignored: the speed-test providers are built in; use -speedtest=true to turn them on")
	}
	prefs := settings.Memory()
	if targetPath != "" && targetPath != "none" {
		if prefs, err = settings.Open(filepath.Dir(targetPath)); err != nil {
			log.Printf("settings.json unavailable, keeping settings in memory: %v", err)
			prefs = settings.Memory()
		}
	}
	prov.WAN = wan.NewService(startSpeedTests(ctx, ringStore, prefs, *speedTests, *speedInterval, *speedProviders))
	var accounts *aidiag.Accounts
	if *aiAccounts {
		cfg := aidiag.AccountsConfig{ChatGPTHostID: aidiag.HostIDFromFile("/etc/machine-id")}
		if *geminiClient != "" {
			if cfg.Gemini, err = aidiag.LoadGoogleClient(*geminiClient, *geminiProject); err != nil {
				log.Fatalf("-ai-gemini-oauth-client: %v", err)
			}
		}
		accounts = aidiag.NewAccounts(cfg)
		uiOpts.AIAccounts = accounts
	}
	uiHandler, err := webui.HandlerWithOptions(prov, uiOpts)
	if err != nil {
		log.Fatalf("initialize live mode: %v", err)
	}
	rootMux := http.NewServeMux()
	rootMux.Handle("GET /metrics", metrics.Handler(ringStore, pc))
	rootMux.Handle("/", uiHandler)
	var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		rootMux.ServeHTTP(w, r)
	})

	switch *authMode {
	case "off":
	case "vyos", "mtls":
		host := "vyos"
		if snap, ok := ringStore.Latest(); ok && snap.System.Hostname != "" {
			host = snap.System.Hostname
		}
		var verifyFn auth.Verifier
		if pc != nil {
			verifyFn = pc.VerifyAuth
		}
		authCfg := auth.Config{
			Mode:       *authMode,
			TrustProxy: *unixSock != "",
			Hostname:   host,
			Verify:     verifyFn,
		}
		if accounts != nil {
			authCfg.OnSessionEnd = accounts.EndSession
		}
		mgr := auth.NewManager(authCfg)
		mgr.StartReaper(ctx)
		handler = mgr.Wrap(handler)
		log.Printf("Authentication enabled: mode=%s trustProxy=%v", *authMode, *unixSock != "")
	default:
		log.Fatalf("unknown -auth %q (expected off, vyos, or mtls)", *authMode)
	}
	log.Printf("Live read-only telemetry (%s interval, SSE + /metrics enabled): %s", *interval, listenDesc)

	var ln net.Listener
	if *unixSock != "" {
		if err := os.MkdirAll(filepath.Dir(*unixSock), 0o750); err != nil {
			log.Fatalf("create unix socket dir: %v", err)
		}
		_ = os.Remove(*unixSock)
		ln, err = (&net.ListenConfig{}).Listen(context.Background(), "unix", *unixSock)
		if err != nil {
			log.Fatalf("listen unix %s: %v", *unixSock, err)
		}
		// Restrict the local UNIX socket to owner + reverse-proxy group (never world-writable)
		// and enforce SO_PEERCRED on Linux so untrusted local processes cannot forge proxy headers.
		if err := os.Chmod(*unixSock, 0o660); err != nil { //nolint:gosec // G302: group-accessible unix socket gated by SO_PEERCRED
			log.Fatalf("chmod unix %s: %v", *unixSock, err)
		}
		ln = wrapUnixPeerCheck(ln)
		defer func() { _ = os.Remove(*unixSock) }()
	} else {
		ln, err = (&net.ListenConfig{}).Listen(context.Background(), "tcp", *addr)
		if err != nil {
			log.Fatalf("listen tcp %s: %v", *addr, err)
		}
	}

	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		MaxHeaderBytes:    16 << 10,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	shutdownDone := make(chan struct{})
	go func() {
		<-ctx.Done()
		hub.Close()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = server.Shutdown(shutCtx)
		close(shutdownDone)
	}()

	if err := server.Serve(ln); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
	<-shutdownDone
	if err := ringStore.FlushStorage(); err != nil {
		log.Printf("flush vyview.ring: %v", err)
	}
	if ringFile != nil {
		if err := ringFile.Close(); err != nil {
			log.Printf("close vyview.ring: %v", err)
		}
	}
}

// startUpdateCheck polls the release feed in the background so the header can
// show when a newer vyview is published.
func startUpdateCheck(ctx context.Context, feed string) (webui.Options, error) {
	if feed == "" || feed == "none" {
		log.Print("update check disabled")
		return webui.Options{}, nil
	}
	checker, err := release.NewChecker(feed, release.Version)
	if err != nil {
		return webui.Options{}, fmt.Errorf("invalid -update-url: %w", err)
	}
	go checker.Run(ctx)
	log.Printf("update check: %s every 12h", feed)
	return webui.Options{Release: checker.Status}, nil
}

// speedTestMemoryLimit is the Go soft memory limit while speed tests are
// enabled: the providers run in this process, and waveform's garbage would
// otherwise grow the heap far past its live size between collections.
const speedTestMemoryLimit = 96 << 20

// startSpeedTests schedules the built-in bandwidth providers. An invalid
// provider list only disables speed tests so the dashboard still starts.
func startSpeedTests(ctx context.Context, store *ring.Store, prefs *settings.Store, enabled bool, interval time.Duration, providerList string) *wan.SpeedTester {
	switch {
	case !enabled:
		log.Print("WAN speed tests: off (-speedtest=false)")
		return nil
	case interval <= 0:
		log.Print("WAN speed tests: off (-speedtest-interval 0)")
		return nil
	}
	providers, err := speedtest.Select(providerList)
	if err != nil {
		log.Printf("speed tests disabled: %v", err)
		return nil
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(speedTestMemoryLimit)
	}
	names := make([]string, len(providers))
	for i, p := range providers {
		names[i] = p.Name
	}
	if n := store.LoadSpeedHistory(names); n > 0 {
		log.Printf("WAN speed tests: restored %d earlier runs from the ring", n)
	}
	tester := wan.NewSpeedTester(providers, interval)
	tester.InitialSweep = !store.HasSpeedMeasurements()
	if tester.InitialSweep {
		tester.FirstDelay = 0
	} else {
		// Stored measurements already exist: the schedule starts at the next boundary.
		tester.FirstDelay = time.Until(wan.SlotAt(time.Now(), interval))
	}
	for name, samples := range store.ProviderSpeedHistory(names, 1) {
		if len(samples) > 0 {
			tester.RanAt(name, samples[len(samples)-1].At)
		}
	}
	tester.OnRun = func(run wan.SpeedRun) { store.RecordSpeedtest(speedPoint(run)) }
	var off []string
	for _, name := range names {
		if on, saved := prefs.SpeedTestProviders()[name]; saved && !on {
			_ = tester.SetEnabled(name, false)
			off = append(off, name)
		}
	}
	if len(off) > 0 {
		log.Printf("WAN speed tests: switched off in settings.json: %s", strings.Join(off, ","))
	}
	if prefs.Persistent() {
		tester.Persist = func(disabled []string) error {
			// Switches of providers not configured now are kept for a later -speedtest-providers.
			all := prefs.SpeedTestProviders()
			if all == nil {
				all = make(map[string]bool, len(names))
			}
			for _, name := range names {
				all[name] = !slices.Contains(disabled, name)
			}
			return prefs.SetSpeedTestProviders(all)
		}
	}
	if tester.InitialSweep {
		log.Printf("WAN speed tests: %s initial sweep now, %s cooldown after each provider, then one every %s; each run waits for an internet connection", strings.Join(names, ","), wan.InitialCooldown, interval)
	} else {
		log.Printf("WAN speed tests: %s in rotation, one every %s, first at %s; each run waits for an internet connection", strings.Join(names, ","), interval, time.Now().Add(tester.FirstDelay).UTC().Format("15:04 UTC"))
	}
	go tester.Run(ctx)
	return tester
}

// speedPoint converts a run to history: provider medians plus each usable
// provider's result, with values it did not report left as NaN.
func speedPoint(run wan.SpeedRun) ring.SpeedPoint {
	down, up, latency := run.Medians()
	point := ring.SpeedPoint{At: run.Done, DownBps: down, UpBps: up, LatencyMs: latency}
	reported := func(v float64) float64 {
		if v > 0 {
			return v
		}
		return math.NaN()
	}
	for _, r := range run.Results {
		if r.Usable() {
			point.Providers = append(point.Providers, ring.ProviderSpeed{Name: r.Provider,
				DownBps: reported(r.DownBps), UpBps: reported(r.UpBps), LatencyMs: reported(r.LatencyMs), JitterMs: reported(r.JitterMs)})
		}
	}
	return point
}
