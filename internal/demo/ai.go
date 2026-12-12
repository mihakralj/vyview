package demo

import (
	"context"
	"time"

	"github.com/mihakralj/vyview/internal/aidiag"
)

type DiagnosticContextProvider interface {
	DiagnosticContext(context.Context) (aidiag.Snapshot, error)
}

type AIView struct {
	Shell
	CSRF string
}

func (Fixtures) DiagnosticContext(context.Context) (aidiag.Snapshot, error) {
	cpu := 14.2
	return aidiag.Snapshot{
		Source: "demo", CapturedAt: time.Now().UTC(), CPUPercent: &cpu,
		Memory:    &aidiag.Memory{TotalBytes: 4 << 30, AvailableBytes: 3 << 30},
		Conntrack: &aidiag.Capacity{Count: 1234, Limit: 262144},
		Interfaces: []aidiag.Interface{
			{Number: 1, AdminUp: true, LinkUp: true, MTU: 1500, SpeedMbps: 1000, Rates: &aidiag.Rates{RXBitsPerSecond: 128e6, TXBitsPerSecond: 24e6}},
			{Number: 2, AdminUp: true, LinkUp: true, MTU: 1500, SpeedMbps: 1000, Counters: &aidiag.Counters{RXErrors: 12}},
		},
	}, nil
}
