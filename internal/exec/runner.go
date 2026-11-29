package exec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os/exec"
	"strconv"
	"time"
)

const (
	defaultTimeout = 5 * time.Second
	maxOutputBytes = 2 << 20 // 2 MiB hard output cap
)

// Allowlisted absolute binary paths (no shell, no dynamic binary names).
var (
	JournalctlPath = "/usr/bin/journalctl"
	VtyshPath      = "/usr/bin/vtysh"
	ChronycPath    = "/usr/bin/chronyc"
	SystemctlPath  = "/usr/bin/systemctl"
	NftPath        = "/usr/sbin/nft"
	TCPath         = "/usr/sbin/tc"
	WGPath         = "/usr/bin/wg"
	EthtoolPath    = "/usr/sbin/ethtool"
	UnixChkpwdPath = "/usr/sbin/unix_chkpwd"
	PingPath       = "/usr/bin/ping"
	YnlPath        = "/usr/local/bin/ynl"
)

// RunJournalJSON executes the allowlisted read-only `journalctl -o json --no-pager`
// command with strictly typed, bounded parameters (no shell invocation, minimal env).
func RunJournalJSON(ctx context.Context, lines int, since string) ([]byte, error) {
	if lines <= 0 {
		lines = 100
	}
	if lines > 500 {
		lines = 500
	}
	args := []string{"-o", "json", "--no-pager", "-n", strconv.Itoa(lines)}
	if since != "" {
		switch since {
		case "1h", "6h", "24h", "7d":
			args = append(args, "--since", "-"+since)
		default:
			return nil, fmt.Errorf("invalid journal window %q", since)
		}
	}
	return runAllowlisted(ctx, JournalctlPath, args)
}

// RunVtyshJSON executes one of the compile-time allowlisted read-only FRR JSON queries.
func RunVtyshJSON(ctx context.Context, query string) ([]byte, error) {
	var cmd string
	switch query {
	case "ip-route":
		cmd = "show ip route json"
	case "ipv6-route":
		cmd = "show ipv6 route json"
	case "bgp-summary":
		cmd = "show bgp summary json"
	case "bfd-peers":
		cmd = "show bfd peers json"
	default:
		return nil, fmt.Errorf("disallowed vtysh query %q", query)
	}
	return runAllowlisted(ctx, VtyshPath, []string{"-c", cmd})
}

// RunChronyTracking executes read-only `chronyc -c tracking`.
func RunChronyTracking(ctx context.Context) ([]byte, error) {
	return runAllowlisted(ctx, ChronycPath, []string{"-c", "tracking"})
}

// RunSystemctlServices lists systemd service states read-only.
func RunSystemctlServices(ctx context.Context) ([]byte, error) {
	return runAllowlisted(ctx, SystemctlPath, []string{"list-units", "--type=service", "--all", "--no-pager", "--no-legend", "--plain"})
}

// RunNftRulesetJSON executes read-only `nft -j list ruleset` (intended for vyview-probe).
func RunNftRulesetJSON(ctx context.Context) ([]byte, error) {
	return runAllowlisted(ctx, NftPath, []string{"-j", "list", "ruleset"})
}

// RunTCQdiscJSON executes read-only `tc -s -j qdisc show` (intended for vyview-probe).
func RunTCQdiscJSON(ctx context.Context) ([]byte, error) {
	return runAllowlisted(ctx, TCPath, []string{"-s", "-j", "qdisc", "show"})
}

// RunWGShowDump executes read-only `wg show all dump` (intended for vyview-probe;
// callers MUST discard private key and PSK columns before returning data).
func RunWGShowDump(ctx context.Context) ([]byte, error) {
	return runAllowlisted(ctx, WGPath, []string{"show", "all", "dump"})
}

// RunEthtoolModule executes read-only `ethtool -m <iface>` after strict interface name validation.
func RunEthtoolModule(ctx context.Context, iface string) ([]byte, error) {
	if !isSafeIfaceName(iface) {
		return nil, fmt.Errorf("invalid interface name %q", iface)
	}
	return runAllowlisted(ctx, EthtoolPath, []string{"-m", iface})
}

// RunEthtoolStats executes read-only `ethtool -S <iface>` after strict interface name validation.
func RunEthtoolStats(ctx context.Context, iface string) ([]byte, error) {
	if !isSafeIfaceName(iface) {
		return nil, fmt.Errorf("invalid interface name %q", iface)
	}
	return runAllowlisted(ctx, EthtoolPath, []string{"-S", iface})
}

// RunYnlAsk executes strictly allowlisted read-only ASK2 Generic Netlink queries
// (`get-info`, `get-muram`, `dump-flows`). Mutating operations are never permitted.
func RunYnlAsk(ctx context.Context, op string) ([]byte, error) {
	switch op {
	case "get-info", "get-muram":
		return runAllowlisted(ctx, YnlPath, []string{"--family", "ask", "--do", op, "--output-json"})
	case "dump-flows":
		return runAllowlisted(ctx, YnlPath, []string{"--family", "ask", "--dump", op, "--output-json"})
	default:
		return nil, fmt.Errorf("disallowed ynl ask operation %q", op)
	}
}

// RunPing executes read-only `ping -n -c <count> -W 1 -i 0.2 <ip>` after strictly
// validating target as a literal IPv4/IPv6 address (no hostnames, no flags, no shell).
func RunPing(ctx context.Context, target string, count int) ([]byte, error) {
	addr, err := netip.ParseAddr(target)
	if err != nil {
		return nil, fmt.Errorf("invalid ping target IP %q", target)
	}
	if count <= 0 {
		count = 3
	}
	if count > 5 {
		count = 5
	}
	args := []string{"-n", "-c", strconv.Itoa(count), "-W", "1", "-i", "0.2", addr.String()}
	return runAllowlisted(ctx, PingPath, args)
}

// VerifyUnixPassword validates a local Linux/VyOS account password via
// /usr/sbin/unix_chkpwd without CGO or shell invocation. The password is sent
// solely over stdin (null-terminated) and never appears in argv or logs.
func VerifyUnixPassword(ctx context.Context, username, password string) error {
	if !isSafeUsername(username) {
		return errors.New("invalid username")
	}
	if len(password) == 0 || len(password) > 512 || bytes.IndexByte([]byte(password), 0) >= 0 {
		return errors.New("invalid password")
	}
	runCtx, cancel := context.WithTimeout(ctx, defaultTimeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, UnixChkpwdPath, username, "nonull")
	cmd.Env = []string{"LANG=C", "LC_ALL=C", "PATH=/usr/sbin:/sbin:/usr/bin:/bin"}
	cmd.Stdin = bytes.NewReader(append([]byte(password), 0))
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return errors.New("authentication failed")
	}
	return nil
}

func isSafeUsername(name string) bool {
	if len(name) == 0 || len(name) > 32 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if i == 0 {
			if !((c >= 'a' && c <= 'z') || c == '_') {
				return false
			}
		} else {
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
				return false
			}
		}
	}
	return true
}

func isSafeIfaceName(name string) bool {
	if len(name) == 0 || len(name) > 15 || name[0] == '-' {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-'
		if !ok {
			return false
		}
	}
	return true
}

func runAllowlisted(ctx context.Context, bin string, args []string) ([]byte, error) {
	runCtx, cancel := context.WithTimeout(ctx, defaultTimeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, bin, args...)
	cmd.Env = []string{"LANG=C", "LC_ALL=C", "PATH=/usr/bin:/bin"}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderr, limit: 4096}

	if err := cmd.Start(); err != nil {
		return nil, err
	}
	out, readErr := io.ReadAll(io.LimitReader(stdout, maxOutputBytes))
	waitErr := cmd.Wait()
	if readErr != nil {
		return nil, readErr
	}
	if waitErr != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("%s timed out", bin)
		}
		return out, fmt.Errorf("%s failed: %w (%s)", bin, waitErr, bytes.TrimSpace(stderr.Bytes()))
	}
	return out, nil
}

type limitedWriter struct {
	w     io.Writer
	limit int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.limit <= 0 {
		return len(p), nil
	}
	if len(p) > l.limit {
		p = p[:l.limit]
	}
	n, err := l.w.Write(p)
	l.limit -= n
	return len(p), err
}
