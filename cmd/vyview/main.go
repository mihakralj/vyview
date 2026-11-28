package main

import (
	"context"
	"flag"
	"log"
	"net"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"github.com/mihakralj/vyview/internal/demo"
	"github.com/mihakralj/vyview/internal/live"
	"github.com/mihakralj/vyview/internal/probe"
	"github.com/mihakralj/vyview/internal/ring"
	"github.com/mihakralj/vyview/internal/sse"
	"github.com/mihakralj/vyview/internal/storage"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "listen address for the HTTP server")
	allowLAN := flag.Bool("allow-lan", false, "allow binding to non-loopback LAN/router addresses")
	mode := flag.String("mode", "demo", "run mode: demo (fixtures), live (web dashboard), or probe (CAP_NET_ADMIN UNIX socket helper)")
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

	host, _, err := net.SplitHostPort(*addr)
	if err != nil {
		log.Fatalf("invalid listen address: %v", err)
	}
	if !*allowLAN {
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			log.Fatal("server must listen on a loopback IP address (pass -allow-lan to bind to a LAN address)")
		}
	}

	var ringStore *ring.Store
	var ringFile *storage.RingFile
	var handler http.Handler
	switch *mode {
	case "demo":
		handler, err = demo.Handler()
		if err != nil {
			log.Fatalf("initialize demo: %v", err)
		}
		log.Printf("Demo data only: http://%s", *addr)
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
		if *probeSock != "" && *probeSock != "none" {
			prov.Probe = probe.NewClient(*probeSock)
		}
		handler, err = demo.HandlerWithProvider(prov)
		if err != nil {
			log.Fatalf("initialize live mode: %v", err)
		}
		log.Printf("Live read-only telemetry (%s interval, SSE enabled): http://%s", *interval, *addr)
	default:
		log.Fatalf("unknown -mode %q (expected demo or live)", *mode)
	}

	server := &http.Server{
		Addr:              *addr,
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

	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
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
