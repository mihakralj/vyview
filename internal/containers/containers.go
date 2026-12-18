// Package containers reads Podman container state for vyview strictly read-only.
//
// Only allowlisted Libpod GET endpoints are queried, and only the fields vyview
// displays are decoded: environment variables, commands, labels, health-check
// output and mount source paths are never decoded, so they cannot be stored,
// indexed or rendered.
package containers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// DefaultSocketPath is the rootful Podman API socket used by VyOS `set container`.
const DefaultSocketPath = "/run/podman/podman.sock"

// DefaultStorageConf is the Podman storage configuration VyOS generates.
const DefaultStorageConf = "/etc/containers/storage.conf"

// apiPrefix pins the Libpod API version; Podman 4 and 5 both serve it.
const apiPrefix = "/v4.0.0/libpod"

// MaxContainers bounds per-container inspect requests in one collection.
const MaxContainers = 64

const maxBody = 4 << 20

// ErrUnavailable reports that the Podman socket could not be queried.
var ErrUnavailable = errors.New("podman unavailable")

// ErrNotAllowed reports a request outside the read-only allowlist.
var ErrNotAllowed = errors.New("podman request not allowed")

var idPattern = regexp.MustCompile(`^[0-9a-f]{12,64}$`)

// allowed reports whether path is one of the fixed read-only Libpod queries.
func allowed(path string) bool {
	switch path {
	case "/info", "/containers/json?all=true", "/networks/json", "/containers/stats?stream=false&all=true":
		return true
	}
	if id, ok := strings.CutPrefix(path, "/containers/"); ok {
		if id, ok := strings.CutSuffix(id, "/json"); ok {
			return idPattern.MatchString(id)
		}
		if id, ok := strings.CutSuffix(id, logsQuery); ok {
			return idPattern.MatchString(id)
		}
	}
	return false
}

// Snapshot is one read-only view of the Podman runtime.
type Snapshot struct {
	Version        string      `json:"version,omitempty"`
	CollectedAt    time.Time   `json:"collectedAt"`
	StatsAvailable bool        `json:"statsAvailable"`
	Containers     []Container `json:"containers"`
	Networks       []Network   `json:"networks"`
}

// Container is the displayed subset of one Podman container.
type Container struct {
	ID           string       `json:"id"`
	Name         string       `json:"name"`
	Image        string       `json:"image"`
	State        string       `json:"state"`            // created, running, paused, exited, ...
	Status       string       `json:"status,omitempty"` // Podman's human-readable status
	Health       string       `json:"health,omitempty"` // healthy, unhealthy, starting, or empty
	FailingCount int          `json:"failingCount,omitempty"`
	ExitCode     int          `json:"exitCode"`
	StartedAt    time.Time    `json:"startedAt,omitzero"`
	ExitedAt     time.Time    `json:"exitedAt,omitzero"`
	Restarts     int          `json:"restarts"`
	HostNetwork  bool         `json:"hostNetwork,omitempty"`
	Networks     []Attachment `json:"networks,omitempty"`
	Ports        []Port       `json:"ports,omitempty"`
	Stats        *Stats       `json:"stats,omitempty"`

	Mounts        []Mount   `json:"mounts,omitempty"`
	Security      *Security `json:"security,omitempty"`
	Logs          []LogLine `json:"logs,omitempty"`
	LogsAvailable bool      `json:"logsAvailable,omitempty"`
}

// Attachment is a container's address on one Podman network.
type Attachment struct {
	Network string `json:"network"`
	IPv4    string `json:"ipv4,omitempty"`
	IPv6    string `json:"ipv6,omitempty"`
	MAC     string `json:"mac,omitempty"`
}

// Port is one published port mapping.
type Port struct {
	HostIP        string `json:"hostIP,omitempty"`
	HostPort      int    `json:"hostPort"`
	ContainerPort int    `json:"containerPort"`
	Range         int    `json:"range,omitempty"`
	Protocol      string `json:"protocol"`
}

// Stats is one non-streaming resource sample (cgroup v2 only).
type Stats struct {
	CPUPercent float64 `json:"cpuPercent"`
	MemUsage   uint64  `json:"memUsage"`
	MemLimit   uint64  `json:"memLimit"`
	NetRX      *uint64 `json:"netRX,omitempty"`
	NetTX      *uint64 `json:"netTX,omitempty"`
	PIDs       uint64  `json:"pids"`
}

// Network is the displayed subset of one Podman network.
type Network struct {
	Name      string   `json:"name"`
	Driver    string   `json:"driver"`
	Interface string   `json:"interface,omitempty"`
	Subnets   []Subnet `json:"subnets,omitempty"`
	Internal  bool     `json:"internal,omitempty"`
	IPv6      bool     `json:"ipv6,omitempty"`
}

// Subnet is one network prefix and its gateway.
type Subnet struct {
	Subnet  string `json:"subnet"`
	Gateway string `json:"gateway,omitempty"`
}

// ParseList decodes GET /libpod/containers/json. Unlisted fields are ignored.
func ParseList(raw []byte) ([]Container, error) {
	var in []struct {
		ID        string   `json:"Id"`
		Names     []string `json:"Names"`
		Image     string   `json:"Image"`
		State     string   `json:"State"`
		Status    string   `json:"Status"`
		ExitCode  int      `json:"ExitCode"`
		StartedAt int64    `json:"StartedAt"`
		ExitedAt  int64    `json:"ExitedAt"`
		Restarts  int      `json:"Restarts"`
		Networks  []string `json:"Networks"`
		IsInfra   bool     `json:"IsInfra"`
		Ports     []struct {
			HostIP        string `json:"host_ip"`
			ContainerPort int    `json:"container_port"`
			HostPort      int    `json:"host_port"`
			Range         int    `json:"range"`
			Protocol      string `json:"protocol"`
		} `json:"Ports"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	out := make([]Container, 0, len(in))
	for _, c := range in {
		if c.IsInfra {
			continue
		}
		ct := Container{
			ID:       shortID(c.ID),
			Image:    c.Image,
			State:    strings.ToLower(c.State),
			Status:   c.Status,
			Health:   healthFromStatus(c.Status),
			ExitCode: c.ExitCode,
			Restarts: c.Restarts,
		}
		if len(c.Names) > 0 {
			ct.Name = strings.TrimPrefix(c.Names[0], "/")
		}
		if ct.Name == "" {
			ct.Name = ct.ID
		}
		if c.StartedAt > 0 {
			ct.StartedAt = time.Unix(c.StartedAt, 0).UTC()
		}
		if c.ExitedAt > 0 && ct.State != "running" {
			ct.ExitedAt = time.Unix(c.ExitedAt, 0).UTC()
		}
		for _, n := range c.Networks {
			if n == "host" {
				ct.HostNetwork = true
				continue
			}
			ct.Networks = append(ct.Networks, Attachment{Network: n})
		}
		for _, p := range c.Ports {
			ct.Ports = append(ct.Ports, Port{HostIP: p.HostIP, HostPort: p.HostPort, ContainerPort: p.ContainerPort, Range: p.Range, Protocol: strings.ToLower(p.Protocol)})
		}
		out = append(out, ct)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// healthFromStatus reads the health suffix Podman appends to its status text.
func healthFromStatus(status string) string {
	s := strings.ToLower(status)
	for _, h := range []string{"unhealthy", "healthy", "starting"} {
		if strings.Contains(s, "("+h+")") {
			return h
		}
	}
	return ""
}

// Inspect is the displayed subset of GET /libpod/containers/{id}/json.
type Inspect struct {
	ID           string
	Health       string
	FailingCount int
	Restarts     int
	HostNetwork  bool
	Networks     []Attachment
	Mounts       []Mount
	Security     *Security
}

// ParseInspect decodes one container inspect document. Of Config only the
// user is decoded: environment variables, command and labels are not. Of
// mounts only type, volume name, destination and mode are decoded, never the
// host source path; of SecurityOpt only whether seccomp is default,
// unconfined or a custom profile.
func ParseInspect(raw []byte) (Inspect, error) {
	var in struct {
		ID    string `json:"Id"`
		State struct {
			Health *struct {
				Status        string `json:"Status"`
				FailingStreak int    `json:"FailingStreak"`
			} `json:"Health"`
		} `json:"State"`
		RestartCount int `json:"RestartCount"`
		Config       *struct {
			User string `json:"User"`
		} `json:"Config"`
		Mounts []struct {
			Type        string `json:"Type"`
			Name        string `json:"Name"`
			Destination string `json:"Destination"`
			RW          bool   `json:"RW"`
		} `json:"Mounts"`
		NetworkSettings *struct {
			Networks map[string]*struct {
				IPAddress         string `json:"IPAddress"`
				GlobalIPv6Address string `json:"GlobalIPv6Address"`
				MacAddress        string `json:"MacAddress"`
			} `json:"Networks"`
		} `json:"NetworkSettings"`
		HostConfig *struct {
			NetworkMode    string   `json:"NetworkMode"`
			Privileged     bool     `json:"Privileged"`
			ReadonlyRootfs bool     `json:"ReadonlyRootfs"`
			CapAdd         []string `json:"CapAdd"`
			CapDrop        []string `json:"CapDrop"`
			SecurityOpt    []string `json:"SecurityOpt"`
		} `json:"HostConfig"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return Inspect{}, err
	}
	out := Inspect{ID: shortID(in.ID), Restarts: in.RestartCount}
	if h := in.State.Health; h != nil {
		out.Health = strings.ToLower(h.Status)
		out.FailingCount = h.FailingStreak
	}
	if hc := in.HostConfig; hc != nil {
		out.HostNetwork = hc.NetworkMode == "host"
		sec := &Security{Privileged: hc.Privileged, ReadOnlyRootfs: hc.ReadonlyRootfs, Seccomp: seccompMode(hc.SecurityOpt),
			CapAdd: sortedCaps(hc.CapAdd), CapDrop: sortedCaps(hc.CapDrop)}
		if in.Config != nil {
			sec.User = in.Config.User
		}
		out.Security = sec
	}
	for _, m := range in.Mounts {
		mt := Mount{Type: m.Type, Destination: m.Destination, ReadOnly: !m.RW}
		if m.Type == "volume" {
			mt.Name = m.Name
		}
		out.Mounts = append(out.Mounts, mt)
	}
	if in.NetworkSettings != nil {
		names := make([]string, 0, len(in.NetworkSettings.Networks))
		for name := range in.NetworkSettings.Networks {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			n := in.NetworkSettings.Networks[name]
			if n == nil || name == "host" {
				continue
			}
			out.Networks = append(out.Networks, Attachment{Network: name, IPv4: n.IPAddress, IPv6: n.GlobalIPv6Address, MAC: n.MacAddress})
		}
	}
	return out, nil
}

// ParseNetworks decodes GET /libpod/networks/json. Labels and options are not decoded.
func ParseNetworks(raw []byte) ([]Network, error) {
	var in []struct {
		Name             string `json:"name"`
		Driver           string `json:"driver"`
		NetworkInterface string `json:"network_interface"`
		Internal         bool   `json:"internal"`
		IPv6Enabled      bool   `json:"ipv6_enabled"`
		Subnets          []struct {
			Subnet  string `json:"subnet"`
			Gateway string `json:"gateway"`
		} `json:"subnets"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	out := make([]Network, 0, len(in))
	for _, n := range in {
		nw := Network{Name: n.Name, Driver: n.Driver, Interface: n.NetworkInterface, Internal: n.Internal, IPv6: n.IPv6Enabled}
		for _, s := range n.Subnets {
			nw.Subnets = append(nw.Subnets, Subnet{Subnet: s.Subnet, Gateway: s.Gateway})
		}
		out = append(out, nw)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// ParseStats decodes GET /libpod/containers/stats?stream=false, keyed by short ID.
// Podman 5 reports per-interface Network counters; Podman 4 reports NetInput/NetOutput.
func ParseStats(raw []byte) (map[string]Stats, error) {
	var in struct {
		Error *json.RawMessage `json:"Error"`
		Stats []struct {
			ContainerID string  `json:"ContainerID"`
			CPU         float64 `json:"CPU"`
			MemUsage    uint64  `json:"MemUsage"`
			MemLimit    uint64  `json:"MemLimit"`
			PIDs        uint64  `json:"PIDs"`
			NetInput    *uint64 `json:"NetInput"`
			NetOutput   *uint64 `json:"NetOutput"`
			Network     map[string]struct {
				RxBytes uint64 `json:"RxBytes"`
				TxBytes uint64 `json:"TxBytes"`
			} `json:"Network"`
		} `json:"Stats"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	if in.Error != nil {
		return nil, fmt.Errorf("%w: container stats", ErrUnavailable)
	}
	out := make(map[string]Stats, len(in.Stats))
	for _, s := range in.Stats {
		st := Stats{CPUPercent: s.CPU, MemUsage: s.MemUsage, MemLimit: s.MemLimit, PIDs: s.PIDs, NetRX: s.NetInput, NetTX: s.NetOutput}
		if len(s.Network) > 0 {
			var rx, tx uint64
			for _, n := range s.Network {
				rx += n.RxBytes
				tx += n.TxBytes
			}
			st.NetRX, st.NetTX = &rx, &tx
		}
		out[shortID(s.ContainerID)] = st
	}
	return out, nil
}

func sortedCaps(caps []string) []string {
	if len(caps) == 0 {
		return nil
	}
	out := slices.Clone(caps)
	slices.Sort(out)
	return out
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// Source queries one Podman API socket with allowlisted GET requests only.
type Source struct {
	SocketPath  string
	StorageConf string        // watched for changes; defaults to DefaultStorageConf
	Timeout     time.Duration // per request; defaults to 2 s

	once   sync.Once
	client *http.Client

	confMu   sync.Mutex
	confSeen bool
	confMod  time.Time
}

// storageConfChanged reports whether storage.conf was written, replaced or
// removed since the previous call. The first call always reports true, because
// the running Podman service may be older than the file.
func (s *Source) storageConfChanged() bool {
	path := s.StorageConf
	if path == "" {
		path = DefaultStorageConf
	}
	var mod time.Time
	if fi, err := os.Stat(path); err == nil {
		mod = fi.ModTime()
	}
	s.confMu.Lock()
	defer s.confMu.Unlock()
	changed := !s.confSeen || !mod.Equal(s.confMod)
	s.confSeen, s.confMod = true, mod
	return changed
}

func (s *Source) http() *http.Client {
	s.once.Do(func() {
		path := s.SocketPath
		if path == "" {
			path = DefaultSocketPath
		}
		timeout := s.Timeout
		if timeout <= 0 {
			timeout = 2 * time.Second
		}
		s.client = &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "unix", path)
				},
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	})
	return s.client
}

// get performs one allowlisted Libpod GET and returns the body and status code.
func (s *Source) get(ctx context.Context, path string) ([]byte, int, error) {
	if !allowed(path) {
		return nil, 0, fmt.Errorf("%w: %s", ErrNotAllowed, path)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://podman"+apiPrefix+path, nil)
	if err != nil {
		return nil, 0, err
	}
	resp, err := s.http().Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	return body, resp.StatusCode, nil
}

// Collect reads containers, networks, per-container network detail and, where
// the host supports it, one stats sample. Only the container list is required.
//
// Podman reads storage.conf only at startup, and VyOS writes it after
// podman.service has started. The service exits when no client is connected, so
// after a change the connection is dropped: the next collection then reaches a
// new process that uses the current storage instead of an empty default one.
func (s *Source) Collect(ctx context.Context) (Snapshot, error) {
	if s.storageConfChanged() {
		defer s.http().CloseIdleConnections()
	}
	snap := Snapshot{CollectedAt: time.Now().UTC()}
	body, code, err := s.get(ctx, "/containers/json?all=true")
	if err != nil {
		return snap, err
	}
	if code != http.StatusOK {
		return snap, fmt.Errorf("%w: containers status %d", ErrUnavailable, code)
	}
	if snap.Containers, err = ParseList(body); err != nil {
		return snap, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}

	if body, code, err = s.get(ctx, "/info"); err == nil && code == http.StatusOK {
		var info struct {
			Version struct {
				Version string `json:"Version"`
			} `json:"version"`
		}
		if json.Unmarshal(body, &info) == nil {
			snap.Version = info.Version.Version
		}
	}
	if body, code, err = s.get(ctx, "/networks/json"); err == nil && code == http.StatusOK {
		if nets, perr := ParseNetworks(body); perr == nil {
			snap.Networks = nets
		}
	}
	// 409 means cgroup v1 or rootless without delegation: stats stay unavailable, not zero.
	if body, code, err = s.get(ctx, "/containers/stats?stream=false&all=true"); err == nil && code == http.StatusOK {
		if stats, perr := ParseStats(body); perr == nil {
			snap.StatsAvailable = true
			for i := range snap.Containers {
				if st, ok := stats[snap.Containers[i].ID]; ok {
					snap.Containers[i].Stats = &st
				}
			}
		}
	}
	for i := range snap.Containers {
		if i >= MaxContainers || ctx.Err() != nil {
			break
		}
		c := &snap.Containers[i]
		body, code, err := s.get(ctx, "/containers/"+c.ID+"/json")
		if err != nil || code != http.StatusOK {
			continue
		}
		in, err := ParseInspect(body)
		if err != nil {
			continue
		}
		if in.Health != "" {
			c.Health, c.FailingCount = in.Health, in.FailingCount
		}
		if in.Restarts > c.Restarts {
			c.Restarts = in.Restarts
		}
		c.HostNetwork = c.HostNetwork || in.HostNetwork
		if len(in.Networks) > 0 {
			c.Networks = in.Networks
		}
		c.Mounts, c.Security = in.Mounts, in.Security
		if body, code, err := s.get(ctx, "/containers/"+c.ID+logsQuery); err == nil && code == http.StatusOK {
			c.Logs, c.LogsAvailable = ParseLogs(body), true
		}
	}
	return snap, nil
}
