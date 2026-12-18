package metrics

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mihakralj/vyview/internal/probe"
	"github.com/mihakralj/vyview/internal/ring"
)

const conntrackCacheTTL = 5 * time.Second

// Handler serves Prometheus/OpenMetrics text exposition for live router telemetry.
func Handler(store *ring.Store, pc *probe.Client) http.Handler {
	var (
		ctMu     sync.Mutex
		ctCached probe.ConntrackSnapshot
		ctAt     time.Time
		ctValid  bool
	)
	readConntrack := func(ctx context.Context) (probe.ConntrackSnapshot, bool) {
		if pc == nil {
			return probe.ConntrackSnapshot{}, false
		}
		now := time.Now()
		ctMu.Lock()
		if ctValid && now.Sub(ctAt) < conntrackCacheTTL {
			snap := ctCached
			ctMu.Unlock()
			return snap, true
		}
		ctMu.Unlock()

		snap, err := pc.Conntrack(ctx, 1)
		if err != nil {
			return probe.ConntrackSnapshot{}, false
		}
		ctMu.Lock()
		ctCached = snap
		ctAt = now
		ctValid = true
		ctMu.Unlock()
		return snap, true
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var b bytes.Buffer
		snap, ok := store.Latest()
		if ok {
			if snap.HasCPU {
				b.WriteString("# HELP vyview_cpu_utilization_ratio Aggregate and per-core CPU utilization (0..1).\n")
				b.WriteString("# TYPE vyview_cpu_utilization_ratio gauge\n")
				fmt.Fprintf(&b, "vyview_cpu_utilization_ratio{core=\"total\"} %.4f\n", snap.CPUTotal/100.0)
				for i, c := range snap.CPUCores {
					fmt.Fprintf(&b, "vyview_cpu_utilization_ratio{core=\"%d\"} %.4f\n", i, c/100.0)
				}
			}
			if m := snap.System.Memory; m != nil {
				var used uint64
				if m.TotalBytes > m.AvailableBytes {
					used = m.TotalBytes - m.AvailableBytes
				}
				b.WriteString("# HELP vyview_memory_bytes System memory breakdown in bytes.\n")
				b.WriteString("# TYPE vyview_memory_bytes gauge\n")
				fmt.Fprintf(&b, "vyview_memory_bytes{state=\"total\"} %d\n", m.TotalBytes)
				fmt.Fprintf(&b, "vyview_memory_bytes{state=\"available\"} %d\n", m.AvailableBytes)
				fmt.Fprintf(&b, "vyview_memory_bytes{state=\"used\"} %d\n", used)
			}
			if snap.System.UptimeSeconds != nil {
				b.WriteString("# HELP vyview_uptime_seconds Host uptime in seconds.\n")
				b.WriteString("# TYPE vyview_uptime_seconds counter\n")
				fmt.Fprintf(&b, "vyview_uptime_seconds %.2f\n", *snap.System.UptimeSeconds)
			}
			if snap.System.Load != nil {
				b.WriteString("# HELP vyview_load_average System load average.\n")
				b.WriteString("# TYPE vyview_load_average gauge\n")
				fmt.Fprintf(&b, "vyview_load_average{window=\"1m\"} %.2f\n", snap.System.Load[0])
				fmt.Fprintf(&b, "vyview_load_average{window=\"5m\"} %.2f\n", snap.System.Load[1])
				fmt.Fprintf(&b, "vyview_load_average{window=\"15m\"} %.2f\n", snap.System.Load[2])
			}
			if len(snap.System.Thermals) > 0 {
				b.WriteString("# HELP vyview_thermal_celsius Hardware thermal sensor temperature in Celsius.\n")
				b.WriteString("# TYPE vyview_thermal_celsius gauge\n")
				for _, th := range snap.System.Thermals {
					fmt.Fprintf(&b, "vyview_thermal_celsius{sensor=\"%s\"} %.2f\n", escLabel(th.Name), th.TempC)
				}
			}
			if len(snap.System.Fans) > 0 {
				b.WriteString("# HELP vyview_fan_rpm Hardware fan speed in RPM.\n")
				b.WriteString("# TYPE vyview_fan_rpm gauge\n")
				for _, f := range snap.System.Fans {
					fmt.Fprintf(&b, "vyview_fan_rpm{fan=\"%s\"} %d\n", escLabel(f.Name), f.RPM)
				}
			}
			if len(snap.System.PowerRails) > 0 {
				b.WriteString("# HELP vyview_power_watts Hardware board power rail draw in Watts.\n")
				b.WriteString("# TYPE vyview_power_watts gauge\n")
				for _, p := range snap.System.PowerRails {
					fmt.Fprintf(&b, "vyview_power_watts{rail=\"%s\"} %.3f\n", escLabel(p.Name), p.Watts)
				}
			}
			if len(snap.Interfaces.Interfaces) > 0 {
				b.WriteString("# HELP vyview_interface_up Interface operational link state (1=up, 0=down).\n")
				b.WriteString("# TYPE vyview_interface_up gauge\n")
				for _, iface := range snap.Interfaces.Interfaces {
					if iface.KernelInternal {
						continue
					}
					up := 0
					if iface.LinkUp {
						up = 1
					}
					fmt.Fprintf(&b, "vyview_interface_up{interface=\"%s\",kind=\"%s\"} %d\n", escLabel(iface.Name), escLabel(iface.Kind), up)
				}
				b.WriteString("# HELP vyview_interface_rx_bps Current interface receive throughput in bits/s.\n")
				b.WriteString("# TYPE vyview_interface_rx_bps gauge\n")
				for _, iface := range snap.Interfaces.Interfaces {
					if iface.KernelInternal {
						continue
					}
					if rate, ok := snap.Rates[iface.Name]; ok && rate.HasRate {
						fmt.Fprintf(&b, "vyview_interface_rx_bps{interface=\"%s\"} %.2f\n", escLabel(iface.Name), rate.RxBps)
					}
				}
				b.WriteString("# HELP vyview_interface_tx_bps Current interface transmit throughput in bits/s.\n")
				b.WriteString("# TYPE vyview_interface_tx_bps gauge\n")
				for _, iface := range snap.Interfaces.Interfaces {
					if iface.KernelInternal {
						continue
					}
					if rate, ok := snap.Rates[iface.Name]; ok && rate.HasRate {
						fmt.Fprintf(&b, "vyview_interface_tx_bps{interface=\"%s\"} %.2f\n", escLabel(iface.Name), rate.TxBps)
					}
				}
				b.WriteString("# HELP vyview_interface_rx_bytes_total Cumulative interface received bytes.\n")
				b.WriteString("# TYPE vyview_interface_rx_bytes_total counter\n")
				for _, iface := range snap.Interfaces.Interfaces {
					if iface.KernelInternal || !iface.HasStats {
						continue
					}
					fmt.Fprintf(&b, "vyview_interface_rx_bytes_total{interface=\"%s\"} %d\n", escLabel(iface.Name), iface.Counters.RxBytes)
				}
				b.WriteString("# HELP vyview_interface_tx_bytes_total Cumulative interface transmitted bytes.\n")
				b.WriteString("# TYPE vyview_interface_tx_bytes_total counter\n")
				for _, iface := range snap.Interfaces.Interfaces {
					if iface.KernelInternal || !iface.HasStats {
						continue
					}
					fmt.Fprintf(&b, "vyview_interface_tx_bytes_total{interface=\"%s\"} %d\n", escLabel(iface.Name), iface.Counters.TxBytes)
				}
				b.WriteString("# HELP vyview_interface_rx_errors_total Cumulative interface receive errors.\n")
				b.WriteString("# TYPE vyview_interface_rx_errors_total counter\n")
				for _, iface := range snap.Interfaces.Interfaces {
					if iface.KernelInternal || !iface.HasStats {
						continue
					}
					fmt.Fprintf(&b, "vyview_interface_rx_errors_total{interface=\"%s\"} %d\n", escLabel(iface.Name), iface.Counters.RxErrors)
				}
				b.WriteString("# HELP vyview_interface_rx_dropped_total Cumulative interface receive drops.\n")
				b.WriteString("# TYPE vyview_interface_rx_dropped_total counter\n")
				for _, iface := range snap.Interfaces.Interfaces {
					if iface.KernelInternal || !iface.HasStats {
						continue
					}
					fmt.Fprintf(&b, "vyview_interface_rx_dropped_total{interface=\"%s\"} %d\n", escLabel(iface.Name), iface.Counters.RxDropped)
				}
			}
			if ct := snap.System.Conntrack; ct != nil {
				b.WriteString("# HELP vyview_conntrack_entries Active kernel conntrack entries.\n")
				b.WriteString("# TYPE vyview_conntrack_entries gauge\n")
				fmt.Fprintf(&b, "vyview_conntrack_entries %d\n", ct.Count)
				b.WriteString("# HELP vyview_conntrack_max Maximum kernel conntrack entries.\n")
				b.WriteString("# TYPE vyview_conntrack_max gauge\n")
				fmt.Fprintf(&b, "vyview_conntrack_max %d\n", ct.Max)
			}
		}
		if ct, ok := readConntrack(r.Context()); ok {
			b.WriteString("# HELP vyview_conntrack_offloaded_entries Offloaded kernel conntrack entries.\n")
			b.WriteString("# TYPE vyview_conntrack_offloaded_entries gauge\n")
			fmt.Fprintf(&b, "vyview_conntrack_offloaded_entries %d\n", ct.Offloaded)
			b.WriteString("# HELP vyview_conntrack_hardware_entries Hardware-offloaded kernel conntrack entries.\n")
			b.WriteString("# TYPE vyview_conntrack_hardware_entries gauge\n")
			fmt.Fprintf(&b, "vyview_conntrack_hardware_entries %d\n", ct.HardwareOffload)
		}
		if h, _ := store.StorageHealth(); h != nil {
			b.WriteString("# HELP vyview_ring_series_count Registered series in vyview.ring.\n")
			b.WriteString("# TYPE vyview_ring_series_count gauge\n")
			fmt.Fprintf(&b, "vyview_ring_series_count %d\n", h.SeriesCount)
			b.WriteString("# HELP vyview_ring_t2_slots_written Total T2 slots written to vyview.ring.\n")
			b.WriteString("# TYPE vyview_ring_t2_slots_written counter\n")
			fmt.Fprintf(&b, "vyview_ring_t2_slots_written %d\n", h.T2SlotsWritten)
			b.WriteString("# HELP vyview_ring_torn_slots Detected torn slots in vyview.ring.\n")
			b.WriteString("# TYPE vyview_ring_torn_slots counter\n")
			fmt.Fprintf(&b, "vyview_ring_torn_slots %d\n", h.TornSlots)
			sbA, sbB := 0, 0
			if h.SuperblockAOK {
				sbA = 1
			}
			if h.SuperblockBOK {
				sbB = 1
			}
			b.WriteString("# HELP vyview_ring_superblock_ok Ring superblock integrity (1=ok, 0=corrupt).\n")
			b.WriteString("# TYPE vyview_ring_superblock_ok gauge\n")
			fmt.Fprintf(&b, "vyview_ring_superblock_ok{slot=\"A\"} %d\n", sbA)
			fmt.Fprintf(&b, "vyview_ring_superblock_ok{slot=\"B\"} %d\n", sbB)
		}

		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		// text/plain Prometheus exposition
		// nosemgrep: go.lang.security.audit.xss.no-direct-write-to-responsewriter.no-direct-write-to-responsewriter
		_, _ = w.Write(b.Bytes())
	})
}

var promLabelReplacer = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func escLabel(s string) string {
	return promLabelReplacer.Replace(s)
}
