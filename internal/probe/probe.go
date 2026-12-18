package probe

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mihakralj/vyview/internal/containers"
	"github.com/mihakralj/vyview/internal/diag"
	vyexec "github.com/mihakralj/vyview/internal/exec"
)

const DefaultSocketPath = "/run/vyview/probe.sock"

var ErrUnavailable = errors.New("vyview-probe unavailable")

// Server exposes strictly read-only privileged telemetry endpoints over a UNIX domain socket.
type Server struct {
	ConntrackPath string   // defaults to /proc/net/nf_conntrack
	AllowedGroups []string // defaults to vyattacfg, vyattaop, sudo, adm
	VerifyFn      func(ctx context.Context, user, pass string) error
	PodmanState   string // vyview-podman snapshot; defaults to containers.DefaultStatePath
	// PingFn and GatewaysFn default to raw ICMP and the kernel's default routes.
	PingFn     func(ctx context.Context, target string, count int) (diag.ProbeResult, error)
	GatewaysFn func() ([]netip.Addr, error)
}

// ListenAndServe starts the read-only probe server on sockPath (chmod 0660) until ctx is canceled.
func (s *Server) ListenAndServe(ctx context.Context, sockPath string) error {
	if sockPath == "" {
		sockPath = DefaultSocketPath
	}
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o750); err != nil {
		return err
	}
	_ = os.Remove(sockPath)

	ln, err := (&net.ListenConfig{}).Listen(ctx, "unix", sockPath)
	if err != nil {
		return err
	}
	if err := os.Chmod(sockPath, 0o660); err != nil { //nolint:gosec // G302: group-accessible unix socket gated by SO_PEERCRED
		_ = ln.Close()
		return err
	}
	ln = wrapProbePeerCheck(ln, nil)

	httpSrv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    16 << 10,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
	}()
	err = httpSrv.Serve(ln)
	_ = os.Remove(sockPath)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (s *Server) Handler() http.Handler {
	ctPath := s.ConntrackPath
	if ctPath == "" {
		ctPath = "/proc/net/nf_conntrack"
	}

	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(v)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("GET /v1/nft", func(w http.ResponseWriter, r *http.Request) {
		raw, err := vyexec.RunNftRulesetJSON(r.Context())
		if err != nil {
			http.Error(w, "nft unavailable", http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, ParseNftJSON(raw))
	})
	mux.HandleFunc("GET /v1/conntrack", func(w http.ResponseWriter, r *http.Request) {
		limit := 200
		if lStr := r.URL.Query().Get("limit"); lStr != "" {
			if n, err := strconv.Atoi(lStr); err == nil && n > 0 && n <= 1000 {
				limit = n
			}
		}
		f, err := os.Open(ctPath) //nolint:gosec // G304: /proc/net/nf_conntrack path configured on probe
		if err != nil {
			http.Error(w, "conntrack unavailable", http.StatusServiceUnavailable)
			return
		}
		defer func() { _ = f.Close() }()
		writeJSON(w, ParseConntrack(f, limit))
	})
	mux.HandleFunc("GET /v1/qdisc", func(w http.ResponseWriter, r *http.Request) {
		raw, err := vyexec.RunTCQdiscJSON(r.Context())
		if err != nil {
			http.Error(w, "tc unavailable", http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, ParseTCQdiscJSON(raw))
	})
	mux.HandleFunc("GET /v1/wireguard", func(w http.ResponseWriter, r *http.Request) {
		raw, err := vyexec.RunWGShowDump(r.Context())
		if err != nil {
			http.Error(w, "wg unavailable", http.StatusServiceUnavailable)
			return
		}
		defer clear(raw)
		writeJSON(w, ParseWGDumpBytes(raw, time.Now().UTC()))
	})
	mux.HandleFunc("GET /v1/module", func(w http.ResponseWriter, r *http.Request) {
		iface := r.URL.Query().Get("iface")
		raw, err := vyexec.RunEthtoolModule(r.Context(), iface)
		if err != nil {
			http.Error(w, "module unavailable", http.StatusNotFound)
			return
		}
		writeJSON(w, ParseEthtoolModule(iface, string(raw)))
	})
	mux.HandleFunc("GET /v1/dataplane", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, CollectDataplane(r.Context()))
	})
	mux.HandleFunc("GET /v1/ping", s.handlePing(&pingLimiter{}))
	statePath := s.PodmanState
	if statePath == "" {
		statePath = containers.DefaultStatePath
	}
	mux.HandleFunc("GET /v1/containers", func(w http.ResponseWriter, r *http.Request) {
		snap, err := containers.ReadState(statePath, time.Now())
		if err != nil {
			http.Error(w, "podman unavailable", http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, snap)
	})
	authSlots := make(chan struct{}, 4)
	mux.HandleFunc("POST /v1/auth", func(w http.ResponseWriter, r *http.Request) {
		select {
		case authSlots <- struct{}{}:
			defer func() { <-authSlots }()
		default:
			http.Error(w, "too many concurrent auth requests", http.StatusTooManyRequests)
			return
		}
		started := time.Now()
		var req struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		req.Username = strings.TrimSpace(req.Username)
		allowed := s.AllowedGroups
		if len(allowed) == 0 {
			allowed = []string{"vyattacfg", "vyattaop", "sudo", "adm"}
		}
		verifyFn := s.VerifyFn
		reject := func() {
			// Normalize fast-path rejection timing to reduce username enumeration.
			if verifyFn == nil {
				if rem := 50*time.Millisecond - time.Since(started); rem > 0 {
					t := time.NewTimer(rem)
					select {
					case <-t.C:
					case <-r.Context().Done():
						t.Stop()
					}
				}
			}
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
		if verifyFn == nil {
			verifyFn = vyexec.VerifyUnixPassword
			if !userInAllowedGroups(req.Username, allowed) {
				reject()
				return
			}
		}
		if err := verifyFn(r.Context(), req.Username, req.Password); err != nil {
			reject()
			return
		}
		writeJSON(w, map[string]any{"ok": true, "user": req.Username})
	})
	return mux
}

func userInAllowedGroups(username string, allowed []string) bool {
	if username == "" {
		return false
	}
	// Resolve primary GID from /etc/passwd and supplementary memberships from /etc/group.
	var primaryGID string
	if f, err := os.Open("/etc/passwd"); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			parts := strings.Split(sc.Text(), ":")
			if len(parts) >= 4 && parts[0] == username {
				primaryGID = parts[3]
				break
			}
		}
		_ = f.Close()
	}
	if primaryGID == "" {
		return false
	}
	f, err := os.Open("/etc/group")
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		parts := strings.Split(sc.Text(), ":")
		if len(parts) < 4 || !slices.Contains(allowed, parts[0]) {
			continue
		}
		if parts[2] == primaryGID {
			return true
		}
		for _, member := range strings.Split(parts[3], ",") {
			if strings.TrimSpace(member) == username {
				return true
			}
		}
	}
	return false
}

// Client queries a local vyview-probe instance over a UNIX domain socket.
type Client struct {
	sockPath string
	http     *http.Client
	ping     *http.Client // no fixed timeout; Ping bounds each request by its echo count
}

func NewClient(sockPath string) *Client {
	if sockPath == "" {
		sockPath = DefaultSocketPath
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sockPath)
		},
	}
	return &Client{
		sockPath: sockPath,
		http:     &http.Client{Timeout: 3 * time.Second, Transport: transport},
		ping:     &http.Client{Transport: transport},
	}
}

func (c *Client) getJSON(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://probe"+path, nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("%w: status %d", ErrUnavailable, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (c *Client) Nft(ctx context.Context) (NftSnapshot, error) {
	var out NftSnapshot
	err := c.getJSON(ctx, "/v1/nft", &out)
	return out, err
}

func (c *Client) Conntrack(ctx context.Context, limit int) (ConntrackSnapshot, error) {
	var out ConntrackSnapshot
	err := c.getJSON(ctx, fmt.Sprintf("/v1/conntrack?limit=%d", limit), &out)
	return out, err
}

func (c *Client) Qdiscs(ctx context.Context) ([]Qdisc, error) {
	var out []Qdisc
	err := c.getJSON(ctx, "/v1/qdisc", &out)
	return out, err
}

func (c *Client) WireGuard(ctx context.Context) (WGSnapshot, error) {
	var out WGSnapshot
	err := c.getJSON(ctx, "/v1/wireguard", &out)
	return out, err
}

func (c *Client) Module(ctx context.Context, iface string) (ModuleInfo, error) {
	var out ModuleInfo
	err := c.getJSON(ctx, "/v1/module?iface="+url.QueryEscape(iface), &out)
	return out, err
}

func (c *Client) Dataplane(ctx context.Context) (DataplaneSnapshot, error) {
	var out DataplaneSnapshot
	err := c.getJSON(ctx, "/v1/dataplane", &out)
	return out, err
}

// Containers returns the read-only Podman snapshot collected by vyview-probe.
func (c *Client) Containers(ctx context.Context) (containers.Snapshot, error) {
	var out containers.Snapshot
	err := c.getJSON(ctx, "/v1/containers", &out)
	return out, err
}

// VerifyAuth delegates OS password + operator-group verification to vyview-probe.
func (c *Client) VerifyAuth(ctx context.Context, username, password string) error {
	body, err := json.Marshal(struct { //nolint:gosec // G117: local unix-socket auth request to vyview-probe
		Username string `json:"username"`
		Password string `json:"password"`
	}{Username: username, Password: password})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://probe/v1/auth", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return errors.New("invalid credentials")
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return nil
}
