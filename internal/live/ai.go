package live

import (
	"context"
	"errors"
	"log"

	"github.com/mihakralj/vyview/internal/aidiag"
	"github.com/mihakralj/vyview/internal/vyosconfig"
)

func (p *Provider) DiagnosticContext(ctx context.Context) (aidiag.Snapshot, error) {
	snap, ok := p.store.Latest()
	if !ok {
		return aidiag.Snapshot{}, errors.New("no collector snapshot")
	}
	data := aidiag.Snapshot{
		Source: "live", CapturedAt: snap.Timestamp, UptimeSeconds: snap.System.UptimeSeconds,
		Load: snap.System.Load,
	}
	if snap.HasCPU {
		data.CPUPercent = &snap.CPUTotal
	}
	if m := snap.System.Memory; m != nil {
		data.Memory = &aidiag.Memory{TotalBytes: m.TotalBytes, AvailableBytes: m.AvailableBytes}
	}
	if ct := snap.System.Conntrack; ct != nil {
		data.Conntrack = &aidiag.Capacity{Count: ct.Count, Limit: ct.Max}
	}
	for _, sensor := range snap.System.Thermals {
		data.Thermals = append(data.Thermals, aidiag.Thermal{Celsius: sensor.TempC, Max: sensor.MaxC, Critical: sensor.CritC})
	}
	for _, sensor := range snap.System.Fans {
		data.FanRPM = append(data.FanRPM, sensor.RPM)
	}
	for _, sensor := range snap.System.PowerRails {
		data.PowerWatts = append(data.PowerWatts, sensor.Watts)
	}
	for i, iface := range snap.Interfaces.Interfaces {
		item := aidiag.Interface{Number: i + 1, AdminUp: iface.AdminUp, LinkUp: iface.LinkUp, MTU: iface.MTU}
		if iface.SpeedMbps > 0 {
			item.SpeedMbps = iface.SpeedMbps
		}
		if rate := snap.Rates[iface.Name]; rate.HasRate {
			item.Rates = &aidiag.Rates{RXBitsPerSecond: rate.RxBps, TXBitsPerSecond: rate.TxBps}
		}
		if iface.HasStats {
			c := iface.Counters
			item.Counters = &aidiag.Counters{RXErrors: c.RxErrors, TXErrors: c.TxErrors, RXDrops: c.RxDropped, TXDrops: c.TxDropped}
		}
		data.Interfaces = append(data.Interfaces, item)
	}
	if p.ConfigRoot != nil {
		config, err := vyosconfig.LoadFromFS(p.ConfigRoot, -1)
		if err != nil {
			log.Printf("AI context: configuration unavailable; omitting firewall summary")
		} else {
			zones, hooks := vyosconfig.ExtractZones(config.Root)
			data.Firewall = &aidiag.Firewall{ZoneCount: len(zones)}
			for _, hook := range hooks {
				action := ""
				switch hook.DefaultAction {
				case "accept", "drop", "reject":
					action = hook.DefaultAction
				}
				data.Firewall.BaseHooks = append(data.Firewall.BaseHooks, aidiag.FirewallHook{
					Family: hook.Family, Hook: hook.Hook, DefaultAction: action, RuleCount: hook.RuleCount,
				})
			}
		}
	}
	if dp, ok := p.loadDataplaneCached(ctx); ok {
		if dp.ASK2 != nil {
			data.ASK2Flows = &aidiag.Capacity{Count: dp.ASK2.NumFlows, Limit: dp.ASK2.MaxFlows}
		}
		if len(dp.Ports) > 0 {
			count := len(dp.Ports)
			data.DPAAPorts = &count
		}
		if dp.WGFP != nil {
			data.WGFastPath = &aidiag.FastPath{Transmitted: dp.WGFP.XmitOK, Failed: dp.WGFP.XmitFail}
		}
		if dp.CAAM != nil && dp.CAAM.Available {
			data.CAAMDrivers = &dp.CAAM.DriverCount
		}
	}
	return data, nil
}
