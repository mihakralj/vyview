package fastly

import (
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// Profile identifies the exact HowFastly source compatibility profile.
	Profile = "howfastly-2026.1125.0+19f2e1a"
	// UpstreamRelease is the HowFastly release implemented by this provider.
	UpstreamRelease = "2026.1125.0"
	// UpstreamCommit is the full normative HowFastly source revision.
	UpstreamCommit = "19f2e1a132641fd8050bc8d9792f0a8c31204517"

	providerName       = "fastly-howfastly"
	schemaVersion      = "1.0"
	defaultBaseURL     = "https://speed.edgecompute.app"
	failureBytePadding = uint64(100_000_000)
)

var activeTimeBudget = 30 * time.Second

var interfaceAddrsByName = func(name string) ([]net.IP, error) {
	iface, err := net.InterfaceByName(name)
	if err != nil {
		return nil, err
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return nil, err
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, addr := range addrs {
		switch value := addr.(type) {
		case *net.IPNet:
			if value.IP != nil {
				ips = append(ips, value.IP)
			}
		case *net.IPAddr:
			if value.IP != nil {
				ips = append(ips, value.IP)
			}
		}
	}
	return ips, nil
}

// SizePlan is one native-compatible payload class.
type SizePlan struct {
	Bytes      uint64 `json:"bytes"`
	Iterations int    `json:"iterations"`
}

// Config is immutable after command validation and plan derivation.
type Config struct {
	BaseURL               string
	Download              []SizePlan
	Upload                []SizePlan
	Iterations            *int
	LatencySamples        int
	MaxPayloadSize        uint64
	Timeout               time.Duration
	MaxDuration           time.Duration
	MaxTotalBytes         uint64
	MaxFailures           int
	HTTPVersion           string
	IPVersion             string
	SourceIP              string
	Interface             string
	IncludeClientMetadata bool
	Progress              string
	Version               string

	// Client and AllowHTTP are explicit in-package test hooks. NewCommand never
	// sets either, so public operation remains HTTPS with safe address dialing.
	Client    *http.Client
	AllowHTTP bool
}

func defaultConfig() Config {
	return Config{
		BaseURL:        defaultBaseURL,
		LatencySamples: 25,
		MaxPayloadSize: 100_000_000,
		Timeout:        120 * time.Second,
		MaxDuration:    900 * time.Second,
		MaxFailures:    8,
		HTTPVersion:    "auto",
		IPVersion:      "auto",
		Progress:       "auto",
		Version:        "dev",
	}
}

var downloadSizes = []struct {
	bytes      uint64
	iterations int
}{
	{100_000, 8},
	{1_000_000, 8},
	{10_000_000, 6},
	{25_000_000, 4},
	{100_000_000, 2},
}

var uploadSizes = []struct {
	bytes      uint64
	iterations int
}{
	{100_000, 8},
	{1_000_000, 8},
	{10_000_000, 6},
	{25_000_000, 4},
	{50_000_000, 2},
}

func makePlan(sizes []struct {
	bytes      uint64
	iterations int
}, maxPayload uint64, override *int) []SizePlan {
	plan := make([]SizePlan, 0, len(sizes))
	for _, size := range sizes {
		if size.bytes > maxPayload {
			continue
		}
		iterations := size.iterations
		if override != nil {
			iterations = *override
		}
		plan = append(plan, SizePlan{Bytes: size.bytes, Iterations: iterations})
	}
	return plan
}

func derivePlans(cfg *Config, downloadOnly, uploadOnly bool) {
	if !uploadOnly {
		cfg.Download = makePlan(downloadSizes, cfg.MaxPayloadSize, cfg.Iterations)
	} else {
		cfg.Download = []SizePlan{}
	}
	if !downloadOnly {
		cfg.Upload = makePlan(uploadSizes, cfg.MaxPayloadSize, cfg.Iterations)
	} else {
		cfg.Upload = []SizePlan{}
	}
}

func normalizeAndValidate(cfg *Config, maxBytesExplicit bool) error {
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	parsed, err := url.Parse(cfg.BaseURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return fmt.Errorf("--url must be an absolute HTTP(S) base URL")
	}
	if parsed.Scheme != "https" && !(cfg.AllowHTTP && parsed.Scheme == "http") {
		return fmt.Errorf("--url must use HTTPS")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return fmt.Errorf("--url must not contain userinfo, query, or fragment")
	}
	if parsed.Hostname() == "" {
		return fmt.Errorf("--url must include a host")
	}
	cfg.BaseURL = strings.TrimRight(parsed.String(), "/")

	if cfg.LatencySamples < 1 || cfg.LatencySamples > 1000 {
		return fmt.Errorf("--latency-samples must be between 1 and 1000")
	}
	if cfg.Iterations != nil && (*cfg.Iterations < 1 || *cfg.Iterations > 100) {
		return fmt.Errorf("--iterations must be between 1 and 100")
	}
	switch cfg.MaxPayloadSize {
	case 100_000, 1_000_000, 10_000_000, 25_000_000, 100_000_000:
	default:
		return fmt.Errorf("--max-payload-size must be one of 100k, 1m, 10m, 25m, 100m")
	}
	if cfg.Timeout < time.Second || cfg.Timeout > 300*time.Second {
		return fmt.Errorf("--timeout must be between 1s and 300s")
	}
	if cfg.MaxDuration < time.Second || cfg.MaxDuration > 24*time.Hour {
		return fmt.Errorf("--max-duration must be between 1s and 24h")
	}
	if cfg.MaxFailures < 0 || cfg.MaxFailures > 100 {
		return fmt.Errorf("--max-failures must be between 0 and 100")
	}
	if cfg.HTTPVersion != "auto" && cfg.HTTPVersion != "1" && cfg.HTTPVersion != "2" {
		return fmt.Errorf("--http-version must be auto, 1, or 2")
	}
	if cfg.IPVersion != "auto" && cfg.IPVersion != "4" && cfg.IPVersion != "6" {
		return fmt.Errorf("--ip-version must be auto, 4, or 6")
	}
	if cfg.Progress != "auto" && cfg.Progress != "on" && cfg.Progress != "off" {
		return fmt.Errorf("--progress must be auto, on, or off")
	}
	var sourceIP net.IP
	if cfg.SourceIP != "" {
		sourceIP = net.ParseIP(cfg.SourceIP)
		if sourceIP == nil {
			return fmt.Errorf("--source-ip must be a literal IP address")
		}
		if cfg.IPVersion == "4" && sourceIP.To4() == nil {
			return fmt.Errorf("--source-ip is not IPv4")
		}
		if cfg.IPVersion == "6" && (sourceIP.To4() != nil || sourceIP.To16() == nil) {
			return fmt.Errorf("--source-ip is not IPv6")
		}
	}
	if cfg.Interface != "" {
		if _, err := interfaceControl(cfg.Interface); err != nil {
			return err
		}
		ips, err := interfaceAddrsByName(cfg.Interface)
		if err != nil {
			return fmt.Errorf("--interface %q is unavailable", cfg.Interface)
		}
		if len(ips) == 0 {
			return fmt.Errorf("--interface %q has no assigned IP addresses", cfg.Interface)
		}
		if sourceIP != nil {
			matched := false
			for _, ip := range ips {
				if ip.Equal(sourceIP) {
					matched = true
					break
				}
			}
			if !matched {
				return fmt.Errorf("--source-ip is not assigned to --interface %q", cfg.Interface)
			}
		}
		if cfg.IPVersion == "4" || cfg.IPVersion == "6" {
			hasFamily := false
			for _, ip := range ips {
				if matchingFamily(ip, cfg.IPVersion) {
					hasFamily = true
					break
				}
			}
			if !hasFamily {
				return fmt.Errorf("--interface %q has no IPv%s address", cfg.Interface, cfg.IPVersion)
			}
		}
	}

	planned := plannedBytes(cfg.Download) + plannedBytes(cfg.Upload)
	if planned > math.MaxUint64-failureBytePadding {
		return fmt.Errorf("selected plan is too large")
	}
	if !maxBytesExplicit {
		cfg.MaxTotalBytes = planned + failureBytePadding
	}
	if cfg.MaxTotalBytes == 0 {
		return fmt.Errorf("--max-total-bytes must be a positive decimal integer")
	}
	return nil
}

func plannedBytes(plan []SizePlan) uint64 {
	var total uint64
	for _, size := range plan {
		if size.Iterations > 0 {
			total += size.Bytes * uint64(size.Iterations)
		}
	}
	return total
}

func plannedTransfers(plan []SizePlan) int {
	total := 0
	for _, size := range plan {
		total += size.Iterations
	}
	return total
}
