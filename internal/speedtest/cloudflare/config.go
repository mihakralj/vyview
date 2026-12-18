package cloudflare

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	Profile       = "cloudflare-speedtest-v1.17.0+564a2c1"
	EngineCommit  = "564a2c113a0e2c014dc6377c13375524c252c3ee"
	SchemaVersion = "netspeed.cloudflare.v1"
	DefaultTarget = "https://speed.cloudflare.com"
	// MaxParallel bounds allocations and in-flight goroutines for experimental batches.
	MaxParallel = 8
)

const (
	defaultVersion = "dev"
	maxTokenBytes  = 16 << 10
)

type Direction string

const (
	Latency  Direction = "latency"
	Download Direction = "download"
	Upload   Direction = "upload"
)

type Measurement struct {
	Type              Direction `json:"type"`
	Bytes             uint64    `json:"bytes"`
	Count             int       `json:"count"`
	BypassMinDuration bool      `json:"bypass_min_duration,omitempty"`
	Parallel          int       `json:"parallel,omitempty"`
}

type Config struct {
	Version          string
	Mode             string
	Token            string
	Targets          []string
	HTTPVersion      string
	DownloadOnly     bool
	UploadOnly       bool
	Schedule         string
	MaxDuration      time.Duration
	MaxTotalBytes    uint64
	RequestTimeout   time.Duration
	Parallel         int
	PacketLoss       bool
	AIM              bool
	Meta             bool
	IPVersion        string
	SourceIP         string
	Interface        string
	CACertificate    string
	EstimatedServer  float64
	LoadedStartDelay time.Duration
	LoadedSettle     time.Duration

	// Client and MetadataURL are test/extension injection points. Production
	// construction always uses an HTTPS-validating client and the web-only URL.
	Client      *http.Client
	MetadataURL string
}

func DefaultConfig() Config {
	return Config{
		Version:          defaultVersion,
		Mode:             "public",
		Targets:          []string{DefaultTarget},
		HTTPVersion:      "auto",
		Schedule:         "full",
		RequestTimeout:   30 * time.Second,
		Parallel:         1,
		IPVersion:        "auto",
		LoadedStartDelay: 20 * time.Millisecond,
		LoadedSettle:     400 * time.Millisecond,
	}
}

func FullSchedule() []Measurement {
	return []Measurement{
		{Type: Latency, Count: 2},
		{Type: Download, Bytes: 100_000, Count: 1, BypassMinDuration: true},
		{Type: Latency, Count: 20},
		{Type: Download, Bytes: 100_000, Count: 9},
		{Type: Latency, Count: 2},
		{Type: Download, Bytes: 1_000_000, Count: 8},
		{Type: Latency, Count: 2},
		{Type: Upload, Bytes: 100_000, Count: 8},
		{Type: Latency, Count: 2},
		{Type: Upload, Bytes: 1_000_000, Count: 6},
		{Type: Latency, Count: 2},
		{Type: Download, Bytes: 10_000_000, Count: 6},
		{Type: Latency, Count: 2},
		{Type: Upload, Bytes: 10_000_000, Count: 4},
		{Type: Latency, Count: 2},
		{Type: Download, Bytes: 25_000_000, Count: 4},
		{Type: Latency, Count: 2},
		{Type: Upload, Bytes: 25_000_000, Count: 4},
		{Type: Latency, Count: 2},
		{Type: Download, Bytes: 100_000_000, Count: 3},
		{Type: Latency, Count: 2},
		{Type: Upload, Bytes: 50_000_000, Count: 3},
		{Type: Latency, Count: 2},
		{Type: Download, Bytes: 250_000_000, Count: 2},
	}
}

func CompactSchedule() []Measurement {
	return []Measurement{
		{Type: Latency, Count: 2},
		{Type: Download, Bytes: 100_000, Count: 1, BypassMinDuration: true},
		{Type: Latency, Count: 10},
		{Type: Download, Bytes: 100_000, Count: 2},
		{Type: Latency, Count: 2},
		{Type: Upload, Bytes: 100_000, Count: 2},
		{Type: Download, Bytes: 1_000_000, Count: 2},
		{Type: Upload, Bytes: 1_000_000, Count: 2},
		{Type: Latency, Count: 2},
	}
}

func selectedMeasurements(cfg Config) ([]Measurement, error) {
	var measurements []Measurement
	switch cfg.Schedule {
	case "full":
		measurements = FullSchedule()
	case "compact":
		measurements = CompactSchedule()
	default:
		return nil, fmt.Errorf("unsupported schedule %q (want compact or full)", cfg.Schedule)
	}
	if cfg.Parallel < 1 || cfg.Parallel > MaxParallel {
		return nil, fmt.Errorf("parallel must be between 1 and %d", MaxParallel)
	}
	filtered := make([]Measurement, 0, len(measurements))
	for _, measurement := range measurements {
		if measurement.Type == Download && cfg.UploadOnly || measurement.Type == Upload && cfg.DownloadOnly {
			continue
		}
		if measurement.Type != Latency {
			measurement.Parallel = cfg.Parallel
		}
		filtered = append(filtered, measurement)
	}
	return filtered, nil
}

func scheduleTotals(measurements []Measurement) (download, upload uint64, idle, downloads, uploads int, err error) {
	for _, measurement := range measurements {
		count := uint64(max(measurement.Count, 0))
		parallel := measurement.Parallel
		if parallel == 0 {
			parallel = 1
		}
		switch measurement.Type {
		case Latency:
			idle += measurement.Count
			continue
		case Download:
			downloads += measurement.Count
		case Upload:
			uploads += measurement.Count
		default:
			return 0, 0, 0, 0, 0, fmt.Errorf("invalid measurement type %q", measurement.Type)
		}
		if measurement.Bytes != 0 && count > math.MaxUint64/measurement.Bytes {
			return 0, 0, 0, 0, 0, errors.New("schedule byte count overflows uint64")
		}
		bytes := measurement.Bytes * count
		if parallel > 1 && bytes > math.MaxUint64/uint64(parallel) {
			return 0, 0, 0, 0, 0, errors.New("schedule parallel byte count overflows uint64")
		}
		bytes *= uint64(parallel)
		if measurement.Type == Download {
			if math.MaxUint64-download < bytes {
				return 0, 0, 0, 0, 0, errors.New("schedule download total overflows uint64")
			}
			download += bytes
		} else {
			if math.MaxUint64-upload < bytes {
				return 0, 0, 0, 0, 0, errors.New("schedule upload total overflows uint64")
			}
			upload += bytes
		}
	}
	return download, upload, idle, downloads, uploads, nil
}

func parseTargets(value string, allowHTTP bool) ([]string, error) {
	parts := strings.Split(value, ",")
	targets := make([]string, 0, len(parts))
	seen := make(map[string]bool)
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, errors.New("targets must not contain empty origins")
		}
		u, err := url.Parse(part)
		if err != nil {
			return nil, fmt.Errorf("invalid target origin: %w", err)
		}
		if u.Scheme != "https" && !(allowHTTP && u.Scheme == "http") {
			return nil, fmt.Errorf("target %q must use HTTPS", part)
		}
		if u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
			return nil, fmt.Errorf("target %q must be a bare origin without paths, queries, fragments, or userinfo", part)
		}
		if strings.Contains(u.Host, " ") {
			return nil, fmt.Errorf("invalid target origin %q", part)
		}
		normalized := u.Scheme + "://" + u.Host
		if !seen[normalized] {
			seen[normalized] = true
			targets = append(targets, normalized)
		}
	}
	return targets, nil
}

func parseSourceIP(sourceIP, ipVersion string) (net.IP, error) {
	ip := net.ParseIP(sourceIP)
	if ip == nil {
		return nil, fmt.Errorf("invalid source-ip %q", sourceIP)
	}
	if ipVersion == "4" && ip.To4() == nil || ipVersion == "6" && ip.To4() != nil {
		return nil, errors.New("source-ip is incompatible with ip-version")
	}
	return ip, nil
}

func validateConfig(cfg Config) error {
	if cfg.Mode != "public" && cfg.Mode != "provisioned" {
		return fmt.Errorf("unsupported mode %q (want public or provisioned)", cfg.Mode)
	}
	if cfg.Mode == "provisioned" && strings.TrimSpace(cfg.Token) == "" {
		return errors.New("provisioned mode requires exactly one nonempty token source")
	}
	if cfg.Mode == "public" && cfg.Token != "" {
		return errors.New("token sources are not valid in public mode")
	}
	if cfg.DownloadOnly && cfg.UploadOnly {
		return errors.New("download-only and upload-only are mutually exclusive")
	}
	if cfg.PacketLoss {
		return errors.New("packet loss is unsupported: this build has no WebRTC ICE/TURN/DTLS/SCTP implementation; UDP or HTTP substitutes are not permitted")
	}
	if cfg.MaxTotalBytes == 0 {
		return errors.New("max-total-bytes is required and must be positive")
	}
	if cfg.MaxDuration < 0 || cfg.RequestTimeout < 0 {
		return errors.New("durations must not be negative")
	}
	if cfg.RequestTimeout == 0 {
		return errors.New("request-timeout must be positive; the CLI uses a finite hardening timeout")
	}
	if cfg.HTTPVersion != "auto" && cfg.HTTPVersion != "1" && cfg.HTTPVersion != "2" {
		return fmt.Errorf("unsupported http-version %q (want auto, 1, or 2)", cfg.HTTPVersion)
	}
	if cfg.IPVersion != "auto" && cfg.IPVersion != "4" && cfg.IPVersion != "6" {
		return fmt.Errorf("unsupported ip-version %q (want auto, 4, or 6)", cfg.IPVersion)
	}
	if cfg.SourceIP != "" {
		if _, err := parseSourceIP(cfg.SourceIP, cfg.IPVersion); err != nil {
			return err
		}
	}
	if cfg.LoadedStartDelay != 20*time.Millisecond || cfg.LoadedSettle != 400*time.Millisecond {
		return errors.New("loaded latency requires the pinned 20ms start delay and 400ms settle delay")
	}
	if len(cfg.Targets) == 0 {
		return errors.New("at least one target is required")
	}
	for _, target := range cfg.Targets {
		if _, err := parseTargets(target, false); err != nil {
			return err
		}
	}
	measurements, err := selectedMeasurements(cfg)
	if err != nil {
		return err
	}
	_, _, _, _, _, err = scheduleTotals(measurements)
	return err
}

func newRunID() string {
	var value [16]byte
	if _, err := rand.Read(value[:]); err == nil {
		return hex.EncodeToString(value[:])
	}
	return strconv.FormatInt(time.Now().UnixNano(), 36)
}
