package main

import (
	"bufio"
	"context"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mihakralj/vyview/internal/ring"
	"github.com/mihakralj/vyview/internal/settings"
	"github.com/mihakralj/vyview/internal/storage"
	"github.com/mihakralj/vyview/internal/wan"
)

func TestMain(m *testing.M) {
	if os.Getenv("VYVIEW_TEST_RUN_MAIN") == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// Linked libraries (M-Lab locate and anonymize) register flags on the global
// flag set in init; vyview's command line must not expose them.
func TestHelpListsOnlyVyviewFlags(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-h")
	cmd.Env = append(os.Environ(), "VYVIEW_TEST_RUN_MAIN=1")
	out, _ := cmd.CombinedOutput()
	help := string(out)
	for _, want := range []string{"-speedtest", "-speedtest-providers", "-update-url"} {
		if !strings.Contains(help, want+" ") && !strings.Contains(help, want+"\n") {
			t.Errorf("help is missing %s:\n%s", want, help)
		}
	}
	for _, foreign := range []string{"locate.url", "anonymize.ip", "test.v"} {
		if strings.Contains(help, foreign) {
			t.Errorf("help exposes foreign flag %s:\n%s", foreign, help)
		}
	}
}

func TestRejectsDemoModeBeforeStartup(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-mode", "demo", "-update-url", ":invalid")
	cmd.Env = append(os.Environ(), "VYVIEW_TEST_RUN_MAIN=1")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), `unknown -mode "demo"`) {
		t.Fatalf("expected a mode error, got %v:\n%s", err, out)
	}
}

func TestLiveModeDisablesSpeedTests(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("live mode samples Linux netlink and /proc")
	}
	for _, tc := range []struct {
		flags []string
		want  string
	}{
		{[]string{"-mode", "live"}, "WAN speed tests: off (-speedtest=false)"},
		{[]string{"-mode", "live", "-speedtest=false"}, "WAN speed tests: off (-speedtest=false)"},
		{[]string{"-speedtest=true", "-speedtest-interval", "0"}, "WAN speed tests: off (-speedtest-interval 0)"},
	} {
		if got := liveStartupLog(t, tc.flags...); !strings.Contains(got, tc.want) {
			t.Errorf("live mode with %q: log lacks %q:\n%s", tc.flags, tc.want, got)
		}
	}
}

// liveStartupLog starts live mode on a loopback port and returns its log up to the listening line.
func liveStartupLog(t *testing.T, flags ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	args := append([]string{"-addr", "127.0.0.1:0", "-auth", "off", "-data-path", "none",
		"-probe-sock", "none", "-update-url", "none"}, flags...)
	cmd := exec.CommandContext(ctx, os.Args[0], args...)
	cmd.Env = append(os.Environ(), "VYVIEW_TEST_RUN_MAIN=1")
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	var log strings.Builder
	for sc := bufio.NewScanner(stderr); sc.Scan(); {
		log.WriteString(sc.Text() + "\n")
		if strings.Contains(sc.Text(), "Live read-only telemetry") {
			break
		}
	}
	return log.String()
}

func TestSpeedPointKeepsUsableProviderRates(t *testing.T) {
	done := time.Now()
	run := wan.SpeedRun{Done: done, Results: []wan.SpeedResult{
		{Provider: "ookla", Status: "complete", DownBps: 9e8, UpBps: 4e8, LatencyMs: 5, JitterMs: 0.4},
		{Provider: "fast", Status: "complete", DownBps: 8e8},
		{Provider: "mlab", Status: "error", DownBps: 5},
	}}
	got := speedPoint(run)
	if !got.At.Equal(done) || got.DownBps != 8.5e8 || len(got.Providers) != 2 {
		t.Fatalf("speedPoint = %+v", got)
	}
	if p := got.Providers[0]; p.Name != "ookla" || p.DownBps != 9e8 || p.UpBps != 4e8 || p.LatencyMs != 5 || p.JitterMs != 0.4 {
		t.Fatalf("ookla = %+v", p)
	}
	if p := got.Providers[1]; p.Name != "fast" || p.DownBps != 8e8 || !math.IsNaN(p.UpBps) || !math.IsNaN(p.LatencyMs) || !math.IsNaN(p.JitterMs) {
		t.Fatalf("a direction the provider did not measure must be NaN: %+v", p)
	}
}

func TestStartSpeedTestsUsesStoredBandwidthForInitialSchedule(t *testing.T) {
	t.Setenv("GOMEMLIMIT", "96MiB")
	for _, tc := range []struct {
		name  string
		rates []float64
		sweep bool
	}{
		{"empty ring", nil, true},
		{"latency only", []float64{math.NaN()}, true},
		{"stored bandwidth", []float64{9e8}, false},
		{"older bandwidth behind latency", []float64{9e8, math.NaN()}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rf, err := storage.Open(storage.Options{Path: filepath.Join(t.TempDir(), "vyview.ring"),
				Profile: storage.ProfileLean, T2Slots: 64, SkipSpaceCheck: true})
			if err != nil {
				t.Fatal(err)
			}
			defer rf.Close()
			writer := ring.NewStore(10)
			writer.AttachStorage(rf, "")
			for i, rate := range tc.rates {
				writer.RecordSpeedtest(ring.SpeedPoint{At: time.Now().Add(time.Duration(i-3) * time.Minute),
					DownBps: rate, UpBps: math.NaN(), LatencyMs: 5})
			}
			if err := writer.FlushStorage(); err != nil {
				t.Fatal(err)
			}
			restored := ring.NewStore(10)
			restored.AttachStorage(rf, "")
			ctx, cancel := context.WithCancel(context.Background())
			cancel() // Configure startup without contacting public providers.
			before := time.Now()
			tester := startSpeedTests(ctx, restored, settings.Memory(), true, time.Hour, "")
			if tester == nil {
				t.Fatal("enabled speed tests did not start")
			}
			if tester.InitialSweep != tc.sweep {
				t.Fatalf("initial sweep = %t, want %t", tester.InitialSweep, tc.sweep)
			}
			if tc.sweep {
				if tester.FirstDelay != 0 {
					t.Fatalf("initial sweep delay = %s, want 0", tester.FirstDelay)
				}
				return
			}
			// Retained history resumes the rotation at the next full hour.
			first := before.Add(tester.FirstDelay).Round(time.Second)
			if want := before.Truncate(time.Hour).Add(time.Hour); !first.Equal(want) && !first.Equal(want.Add(time.Hour)) {
				t.Fatalf("first run at %s, want the next full hour %s", first, want)
			}
		})
	}
}

func TestStartSpeedTestsAppliesAndSavesProviderSwitches(t *testing.T) {
	dir := t.TempDir()
	saved := `{"version":2,"speedtest":{"providers":{"fast":false,"waveform":false}}}`
	if err := os.WriteFile(filepath.Join(dir, settings.FileName), []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	prefs, err := settings.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tester := startSpeedTests(ctx, ring.NewStore(10), prefs, true, time.Hour, "")
	if tester.Enabled("fast") || !tester.Enabled("ookla") || !tester.Status().Disabled["fast"] {
		t.Fatalf("saved switches not applied: %v", tester.Status().Disabled)
	}
	if err := tester.SetEnabled("ookla", false); err != nil {
		t.Fatal(err)
	}
	reopened, err := settings.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := reopened.SpeedTestProviders()
	want := map[string]bool{"ookla": false, "fast": false, "fastly": true, "apple": true, "mlab": true, "cloudflare": true, "waveform": false}
	if len(got) != len(want) {
		t.Fatalf("saved switches = %v, want %v", got, want)
	}
	for name, on := range want {
		if got[name] != on {
			t.Fatalf("saved switches = %v, want %v", got, want)
		}
	}
}
