// Package aidiag provides advisory-only analysis of a minimized router snapshot.
package aidiag

import "time"

// Snapshot deliberately has no configuration text, logs, addresses, names or keys.
type Snapshot struct {
	Source        string      `json:"source"`
	CapturedAt    time.Time   `json:"captured_at"`
	CPUPercent    *float64    `json:"cpu_percent,omitempty"`
	UptimeSeconds *float64    `json:"uptime_seconds,omitempty"`
	Load          *[3]float64 `json:"load_1_5_15_minutes,omitempty"`
	Memory        *Memory     `json:"memory,omitempty"`
	Thermals      []Thermal   `json:"thermals,omitempty"`
	FanRPM        []int       `json:"fan_rpm,omitempty"`
	PowerWatts    []float64   `json:"power_watts,omitempty"`
	Conntrack     *Capacity   `json:"conntrack,omitempty"`
	Interfaces    []Interface `json:"interfaces,omitempty"`
	Firewall      *Firewall   `json:"configured_firewall,omitempty"`
	ASK2Flows     *Capacity   `json:"ask2_flows,omitempty"`
	DPAAPorts     *int        `json:"dpaa_port_count,omitempty"`
	WGFastPath    *FastPath   `json:"wireguard_fast_path,omitempty"`
	CAAMDrivers   *int        `json:"caam_driver_count,omitempty"`
}

type Memory struct {
	TotalBytes     uint64 `json:"total_bytes"`
	AvailableBytes uint64 `json:"available_bytes"`
}

type Capacity struct {
	Count uint64 `json:"count"`
	Limit uint64 `json:"limit"`
}

type Thermal struct {
	Celsius  float64  `json:"celsius"`
	Max      *float64 `json:"max_celsius,omitempty"`
	Critical *float64 `json:"critical_celsius,omitempty"`
}

type Interface struct {
	Number    int       `json:"number"`
	AdminUp   bool      `json:"admin_up"`
	LinkUp    bool      `json:"link_up"`
	MTU       int       `json:"mtu"`
	SpeedMbps int       `json:"speed_mbps,omitempty"`
	Rates     *Rates    `json:"rates,omitempty"`
	Counters  *Counters `json:"counters,omitempty"`
}

type Rates struct {
	RXBitsPerSecond float64 `json:"rx_bits_per_second"`
	TXBitsPerSecond float64 `json:"tx_bits_per_second"`
}

type Counters struct {
	RXErrors uint64 `json:"rx_errors_since_boot"`
	TXErrors uint64 `json:"tx_errors_since_boot"`
	RXDrops  uint64 `json:"rx_drops_since_boot"`
	TXDrops  uint64 `json:"tx_drops_since_boot"`
}

type Firewall struct {
	ZoneCount int            `json:"zone_count"`
	BaseHooks []FirewallHook `json:"base_hooks,omitempty"`
}

type FirewallHook struct {
	Family        string `json:"family"`
	Hook          string `json:"hook"`
	DefaultAction string `json:"default_action,omitempty"`
	RuleCount     int    `json:"rule_count"`
}

type FastPath struct {
	Transmitted uint64 `json:"transmitted"`
	Failed      uint64 `json:"failed"`
}
