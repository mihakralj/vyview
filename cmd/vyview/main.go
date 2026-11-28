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
	"github.com/mihakralj/vyview/internal/ring"
	"github.com/mihakralj/vyview/internal/sse"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "listen address for the HTTP server")
	allowLAN := flag.Bool("allow-lan", false, "allow binding to non-loopback LAN/router addresses")
	mode := flag.String("mode", "demo", "data mode: demo (fixtures) or live (local host collectors)")
	interval := flag.Duration("interval", time.Second, "telemetry sampling interval in live mode")
	flag.Parse()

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

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var handler http.Handler
	switch *mode {
	case "demo":
		handler, err = demo.Handler()
		if err != nil {
			log.Fatalf("initialize demo: %v", err)
		}
		log.Printf("Demo data only: http://%s", *addr)
	case "live":
		store := ring.NewStore(3600)
		hub := sse.NewHub()
		sampler := ring.NewHostSampler(store, *interval)
		sampler.OnSample = hub.Notify
		sampler.SampleOnce()
		go sampler.Run(ctx)
		handler, err = demo.HandlerWithProvider(live.NewProviderWithHub(store, hub))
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
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = server.Shutdown(shutCtx)
	}()

	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
