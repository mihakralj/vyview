package main

import (
	"context"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/mihakralj/vyview/internal/auth"
	"github.com/mihakralj/vyview/internal/demo"
	"github.com/mihakralj/vyview/internal/diag"
	"github.com/mihakralj/vyview/internal/live"
	"github.com/mihakralj/vyview/internal/metrics"
	"github.com/mihakralj/vyview/internal/probe"
	"github.com/mihakralj/vyview/internal/ring"
	"github.com/mihakralj/vyview/internal/sse"
	"github.com/mihakralj/vyview/internal/storage"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "TCP listen address for the HTTP server (ignored when -unix is set)")
	unixSock := flag.String("unix", "", "UNIX domain socket path for reverse-proxy HTTP serving (e.g. /run/vyview-web/web.sock)")
	allowLAN := flag.Bool("allow-lan", false, "allow binding to non-loopback LAN/router addresses")
	mode := flag.String("mode", "demo", "run mode: demo (fixtures), live (web dashboard), or probe (CAP_NET_ADMIN UNIX socket helper)")
	authMode := flag.String("auth", "vyos", "authentication mode in live mode: vyos (VyOS OS login + trusted-proxy mTLS), mtls, or off")
	interval := flag.Duration("interval", time.Second, "telemetry sampling interval in live mode")
	dataPath := flag.String("data-path", "auto", "persistent vyview.ring path (auto, none, or file path)")
	profile := flag.String("profile", "lean", "storage profile for vyview.ring: lean, compact, or full")
	probeSock := flag.String("probe-sock", probe.DefaultSocketPath, "UNIX socket path for vyview-probe (set to 'none' to disable)")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if *mode == "probe" {
		log.Printf("vyview-probe read-only UNIX socket: %s", *probeSock)
		srv := &probe.Server{}
		if err := srv.ListenAndServe(ctx, *probeSock); err != nil {
			log.Fatalf("vyview-probe failed: %v", err)
		}
		return
	}

	if *unixSock == "" {
		host, _, err := net.SplitHostPort(*addr)
		if err != nil {
			log.Fatalf("invalid listen address: %v", err)
		}
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
			if *mode == "live" && *authMode == "vyos" {
				log.Fatal("VyOS password login requires an HTTPS reverse proxy with -unix, or a loopback listener")
			}
			if !*allowLAN {
				log.Fatal("server must listen on a loopback IP address (pass -allow-lan or -unix)")
			}
		}
	}

	var ringStore *ring.Store
	var ringFile *storage.RingFile
	var handler http.Handler
	var err error
	listenDesc := "http://" + *addr
	if *unixSock != "" {
		listenDesc = "unix://" + *unixSock
	}
	switch *mode {
	case "demo":
		handler, err = demo.Handler()
		if err != nil {
			log.Fatalf("initialize demo: %v", err)
		}
		log.Printf("Demo data only: %s", listenDesc)
	case "live":
		ringStore = ring.NewStore(3600)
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
		go diagCol.Run(ctx)
		var pc *probe.Client
		if *probeSock != "" && *probeSock != "none" {
			pc = probe.NewClient(*probeSock)
			prov.Probe = pc
		}
		uiHandler, err := demo.HandlerWithProvider(prov)
		if err != nil {
			log.Fatalf("initialize live mode: %v", err)
		}
		rootMux := http.NewServeMux()
		rootMux.Handle("GET /metrics", metrics.Handler(ringStore, pc))
		rootMux.Handle("/", uiHandler)
		handler = rootMux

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
			mgr := auth.NewManager(auth.Config{
				Mode:       *authMode,
				TrustProxy: *unixSock != "",
				Hostname:   host,
				Verify:     verifyFn,
			})
			handler = mgr.Wrap(handler)
			log.Printf("Authentication enabled: mode=%s trustProxy=%v", *authMode, *unixSock != "")
		default:
			log.Fatalf("unknown -auth %q (expected off, vyos, or mtls)", *authMode)
		}
		log.Printf("Live read-only telemetry (%s interval, SSE + /metrics enabled): %s", *interval, listenDesc)
	default:
		log.Fatalf("unknown -mode %q (expected demo, live, or probe)", *mode)
	}

	var ln net.Listener
	if *unixSock != "" {
		if err := os.MkdirAll(filepath.Dir(*unixSock), 0o750); err != nil {
			log.Fatalf("create unix socket dir: %v", err)
		}
		_ = os.Remove(*unixSock)
		ln, err = net.Listen("unix", *unixSock)
		if err != nil {
			log.Fatalf("listen unix %s: %v", *unixSock, err)
		}
		// Allow reverse proxy (e.g. VyOS nginx / www-data) to connect to the local UNIX socket.
		if err := os.Chmod(*unixSock, 0o666); err != nil {
			log.Fatalf("chmod unix %s: %v", *unixSock, err)
		}
		defer os.Remove(*unixSock)
	} else {
		ln, err = net.Listen("tcp", *addr)
		if err != nil {
			log.Fatalf("listen tcp %s: %v", *addr, err)
		}
	}

	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}
	shutdownDone := make(chan struct{})
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = server.Shutdown(shutCtx)
		close(shutdownDone)
	}()

	if err := server.Serve(ln); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
	<-shutdownDone
	if ringStore != nil {
		if err := ringStore.FlushStorage(); err != nil {
			log.Printf("flush vyview.ring: %v", err)
		}
	}
	if ringFile != nil {
		if err := ringFile.Close(); err != nil {
			log.Printf("close vyview.ring: %v", err)
		}
	}
}
