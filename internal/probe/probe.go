package probe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"

	vyexec "github.com/mihakralj/vyview/internal/exec"
)

const DefaultSocketPath = "/run/vyview/probe.sock"

var ErrUnavailable = errors.New("vyview-probe unavailable")

// Server exposes strictly read-only privileged telemetry endpoints over a UNIX domain socket.
type Server struct {
	ConntrackPath string // defaults to /proc/net/nf_conntrack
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

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return err
	}
	if err := os.Chmod(sockPath, 0o660); err != nil {
		_ = ln.Close()
		return err
	}

	httpSrv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 3 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
		_ = os.Remove(sockPath)
	}()
	err = httpSrv.Serve(ln)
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
		f, err := os.Open(ctPath)
		if err != nil {
			http.Error(w, "conntrack unavailable", http.StatusServiceUnavailable)
			return
		}
		defer f.Close()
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
		writeJSON(w, ParseWGDump(string(raw), time.Now().UTC()))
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
	return mux
}

// Client queries a local vyview-probe instance over a UNIX domain socket.
type Client struct {
	sockPath string
	http     *http.Client
}

func NewClient(sockPath string) *Client {
	if sockPath == "" {
		sockPath = DefaultSocketPath
	}
	return &Client{
		sockPath: sockPath,
		http: &http.Client{
			Timeout: 3 * time.Second,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "unix", sockPath)
				},
			},
		},
	}
}

func (c *Client) getJSON(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://probe"+path, nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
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
