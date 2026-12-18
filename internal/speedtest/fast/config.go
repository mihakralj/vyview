package fast

import (
	"errors"
	"fmt"
	"net"
	"time"
)

const (
	profileVersion       = "fastcom-web-0.3.12-2026-12-09"
	defaultClientVersion = "dev"
	schemaVersion        = "netspeed.fast.v1"

	defaultDiscoveryEndpoint = "https://api.fast.com/netflix/speedtest/v2"
	// The built-in token is a dated snapshot of public Fast.com web-client
	// configuration, not a credential or an authorization mechanism.
	builtinToken = "YXNkZmFzZGxmbnNkYWZoYXNkZmhrYWxm" //nolint:gosec // G101: public Fast.com client token, not a secret

	maxObjectSize       int64 = 25 * 1024 * 1024
	aggregateSizeBudget int64 = 75 * 1024 * 1024
	maxDiscoveryBytes   int64 = 1 << 20
	maxControlBytes     int64 = 4 << 10
	maxConfigBytes      int64 = 64 << 10
	maxCACertBytes      int64 = 1 << 20
)

type options struct {
	Extended         bool
	List             bool
	NoUpload         bool
	NoLatency        bool
	Format           string
	OutputHeader     bool
	Progress         string
	MinConnections   int
	MaxConnections   int
	MinDuration      time.Duration
	MaxDuration      time.Duration
	RequestSize      int64
	MaxDownloadBytes int64
	MaxUploadBytes   int64
	MaxTotalBytes    int64
	IPVersion        string
	SourceIP         string
	Interface        string
	CACertificate    string
	UseEnvProxy      bool
	Timeout          time.Duration
	Token            string
	ClientVersion    string

	discoveryEndpoint string
	allowPrivate      bool
	noProgress        time.Duration
	unloadedMinimum   time.Duration
	unloadedMaximum   time.Duration
	unloadedSamples   int
}

func defaultOptions() options {
	return options{
		Format:            "human",
		Progress:          "auto",
		MinConnections:    1,
		MaxConnections:    8,
		MinDuration:       5 * time.Second,
		MaxDuration:       30 * time.Second,
		IPVersion:         "auto",
		Timeout:           60 * time.Second,
		Token:             builtinToken,
		ClientVersion:     defaultClientVersion,
		discoveryEndpoint: defaultDiscoveryEndpoint,
		noProgress:        9 * time.Second,
		unloadedMinimum:   5 * time.Second,
		unloadedMaximum:   30 * time.Second,
		unloadedSamples:   51,
	}
}

func validateOptions(cfg options) error {
	if cfg.Format == "" {
		return errors.New("format is required")
	}
	if _, err := parseProgress(cfg.Progress); err != nil {
		return err
	}
	if cfg.OutputHeader && cfg.Format != "csv" && cfg.Format != "tsv" {
		return errors.New("--output-header is valid only with --format csv or tsv")
	}
	if cfg.Progress == "yes" && (cfg.Format == "json" || cfg.Format == "json-pretty") {
		return errors.New("--progress=yes is incompatible with compact or pretty JSON")
	}
	if cfg.MinConnections < 1 || cfg.MaxConnections > 30 || cfg.MinConnections > cfg.MaxConnections {
		return errors.New("connections must be within 1-30 and min <= max")
	}
	if cfg.MinDuration < time.Second || cfg.MaxDuration > 300*time.Second || cfg.MinDuration > cfg.MaxDuration {
		return errors.New("duration must be within 1-300 seconds and min <= max")
	}
	if cfg.RequestSize < 0 || cfg.RequestSize > maxObjectSize {
		return fmt.Errorf("--request-size must be 1-%d bytes", maxObjectSize)
	}
	if cfg.MaxDownloadBytes < 0 || cfg.MaxUploadBytes < 0 || cfg.MaxTotalBytes < 0 {
		return errors.New("byte budgets must be positive when set")
	}
	if cfg.NoUpload && !cfg.Extended {
		return errors.New("--no-upload is valid only with --extended")
	}
	if cfg.MaxUploadBytes > 0 && (!cfg.Extended || cfg.NoUpload) {
		return errors.New("--max-upload-bytes requires an enabled upload phase")
	}
	if cfg.IPVersion != "auto" && cfg.IPVersion != "4" && cfg.IPVersion != "6" {
		return errors.New("--ip-version must be auto, 4, or 6")
	}
	if cfg.SourceIP != "" && cfg.Interface != "" {
		return errors.New("--source-ip and --interface are mutually exclusive")
	}
	if cfg.Interface != "" {
		return errors.New("--interface is unsupported: portable interface binding is unavailable; use --source-ip")
	}
	if cfg.SourceIP != "" {
		ip := net.ParseIP(cfg.SourceIP)
		if ip == nil {
			return errors.New("--source-ip must be a valid IP address")
		}
		if cfg.IPVersion == "4" && ip.To4() == nil || cfg.IPVersion == "6" && (ip.To4() != nil || ip.To16() == nil) {
			return errors.New("--source-ip does not match --ip-version")
		}
		local, err := isLocalIP(ip)
		if err != nil {
			return fmt.Errorf("validate --source-ip: %w", err)
		}
		if !local {
			return errors.New("--source-ip is not assigned to a local interface")
		}
	}
	if cfg.Timeout <= 0 || cfg.Timeout > 300*time.Second {
		return errors.New("--timeout must be positive and at most 300s")
	}
	if cfg.Token == "" {
		return errors.New("a Fast.com token is required; use --token or a user-only JSON config")
	}
	if cfg.List {
		if cfg.Extended || cfg.NoUpload || cfg.NoLatency || cfg.RequestSize != 0 ||
			cfg.MaxDownloadBytes != 0 || cfg.MaxUploadBytes != 0 || cfg.MaxTotalBytes != 0 ||
			cfg.MinConnections != 1 || cfg.MaxConnections != 8 || cfg.MinDuration != 5*time.Second ||
			cfg.MaxDuration != 30*time.Second || cfg.Progress != "auto" {
			return errors.New("--list conflicts with measurement, budget, ramp, duration, and progress controls")
		}
	}
	if cfg.MaxTotalBytes > 0 {
		initialDownload := int64(2049)
		if cfg.RequestSize > 0 {
			initialDownload = cfg.RequestSize
		}
		if cfg.MaxDownloadBytes > 0 && cfg.MaxTotalBytes < minInt64(cfg.MaxDownloadBytes, initialDownload) {
			return errors.New("--max-total-bytes is too small for the initial download budget")
		}
		initialUpload := maxObjectSize
		if cfg.RequestSize > 0 {
			initialUpload = cfg.RequestSize
		}
		if cfg.MaxUploadBytes > 0 && cfg.MaxTotalBytes < minInt64(cfg.MaxUploadBytes, initialUpload) {
			return errors.New("--max-total-bytes is too small for the initial upload budget")
		}
	}
	return nil
}

func isLocalIP(ip net.IP) (bool, error) {
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		return false, err
	}
	for _, address := range addresses {
		var candidate net.IP
		switch value := address.(type) {
		case *net.IPNet:
			candidate = value.IP
		case *net.IPAddr:
			candidate = value.IP
		}
		if candidate != nil && candidate.Equal(ip) {
			return true, nil
		}
	}
	return false, nil
}

func parseProgress(value string) (string, error) {
	switch value {
	case "auto", "yes", "no":
		return value, nil
	default:
		return "", errors.New("--progress must be auto, yes, or no")
	}
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}
