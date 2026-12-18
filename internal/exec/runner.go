package exec

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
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
	YnlPath        = "/usr/local/bin/ynl"
)

// RunJournalJSON executes the allowlisted read-only `journalctl -o json --no-pager`
// command with strictly typed, bounded parameters (no shell invocation, minimal env).
// Non-empty identifiers restrict output to entries whose SYSLOG_IDENTIFIER is
// one of them.
func RunJournalJSON(ctx context.Context, lines int, since string, identifiers ...string) ([]byte, error) {
	return runJournalJSON(ctx, JournalScope{}, lines, since, 7, "", false, identifiers)
}

// KernelFilter splits the kernel source into VyOS firewall log lines and
// every other kernel message.
type KernelFilter int

const (
	KernelAll          KernelFilter = iota
	KernelNoFirewall                // drops firewall log lines from every requested source
	KernelFirewallOnly              // only firewall log lines; admits no source but kernel
)

// RunJournalPage bounds both the severity and the number of results before
// reading them.
func RunJournalPage(ctx context.Context, scope JournalScope, lines int, since string, priority int, cursor string, older bool, filter KernelFilter, identifiers ...string) ([]byte, error) {
	extra := []string{"--output-fields=MESSAGE,PRIORITY,SYSLOG_IDENTIFIER,_SYSTEMD_UNIT,_COMM"}
	switch filter {
	case KernelAll:
		return runJournalJSON(ctx, scope, lines, since, priority, cursor, older, identifiers, extra...)
	case KernelNoFirewall:
		// Only kernel messages start with a firewall log prefix, so the
		// exclusion leaves the other sources untouched.
		extra = append(extra, "--grep=^(?!"+firewallLogGrep[1:]+")")
	case KernelFirewallOnly:
		if len(identifiers) != 1 || identifiers[0] != KernelIdentifier {
			return nil, errors.New("firewall log lines admit only the kernel source")
		}
		extra = append(extra, "--grep="+firewallLogGrep)
	default:
		return nil, fmt.Errorf("invalid kernel filter %d", filter)
	}
	out, err := runJournalJSON(ctx, scope, lines, since, priority, cursor, older, identifiers, extra...)
	var failure *commandFailure
	if errors.As(err, &failure) && failure.exitCode == 1 && failure.stderr == "" && len(out) == 0 {
		// journalctl --grep exits 1, silently, when no entry matches.
		return nil, nil
	}
	return out, err
}

// KernelIdentifier is the SYSLOG_IDENTIFIER of kernel ring-buffer messages.
const KernelIdentifier = "kernel"

// VyOS firewall rules with `log` prefix each packet line with
// [<family>-<hook>-<chain>-<rule>-<action initial>], e.g. [ipv4-NAM-INT-LOC-99-D].
const firewallLogGrep = `^\[(ipv4|ipv6|bri)-[A-Z]{3}-`

var firewallLogRE = regexp.MustCompile(firewallLogGrep)

// KernelFirewallMessage reports whether a kernel message carries a VyOS
// firewall log prefix: exactly the lines the KernelFirewallOnly grep keeps.
func KernelFirewallMessage(message []byte) bool {
	return firewallLogRE.Match(message)
}

// ImageRoot holds one directory per installed VyOS image; each keeps its own
// persistent journal under rw/var/log/journal.
const ImageRoot = "/usr/lib/live/mount/persistence/boot"

var imageNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)

// ImageJournalDir returns the journal directory of the named image.
func ImageJournalDir(image string) (string, bool) {
	if !imageNameRE.MatchString(image) {
		return "", false
	}
	return ImageRoot + "/" + image + "/rw/var/log/journal", true
}

// JournalScope selects the journal a query reads: the running system's when
// zero, or an archived image's Dir, with windows ending at its last entry End.
type JournalScope struct {
	Dir string
	End time.Time
}

func (s JournalScope) args(since string) ([]string, error) {
	if !validJournalWindow(since) {
		return nil, fmt.Errorf("invalid journal window %q", since)
	}
	if s.Dir == "" && s.End.IsZero() {
		return []string{"--since", "-" + since}, nil
	}
	if !isImageJournalDir(s.Dir) || s.End.IsZero() {
		return nil, errors.New("invalid archived journal scope")
	}
	from := s.End.Add(-journalWindows[since]).Unix()
	return []string{"-D", s.Dir, "--since", "@" + strconv.FormatInt(from, 10), "--until", "@" + strconv.FormatInt(s.End.Unix()+1, 10)}, nil
}

func isImageJournalDir(dir string) bool {
	image, ok := strings.CutPrefix(dir, ImageRoot+"/")
	if !ok {
		return false
	}
	image, ok = strings.CutSuffix(image, "/rw/var/log/journal")
	want, valid := ImageJournalDir(image)
	return ok && valid && want == dir
}

// JournalEnd returns the time of the newest entry in an archived image's journal.
func JournalEnd(ctx context.Context, dir string) (time.Time, error) {
	if !isImageJournalDir(dir) {
		return time.Time{}, errors.New("invalid archived journal directory")
	}
	out, err := runAllowlisted(ctx, JournalctlPath, []string{"-q", "-o", "json", "--no-pager", "-n", "1", "--output-fields=MESSAGE", "-D", dir})
	if err != nil {
		return time.Time{}, err
	}
	var entry struct {
		Realtime string `json:"__REALTIME_TIMESTAMP"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &entry); err != nil {
		return time.Time{}, fmt.Errorf("journal end: %w", err)
	}
	usec, err := strconv.ParseInt(entry.Realtime, 10, 64)
	if err != nil || usec <= 0 {
		return time.Time{}, errors.New("journal end: no entry time")
	}
	return time.UnixMicro(usec), nil
}

func runJournalJSON(ctx context.Context, scope JournalScope, lines int, since string, priority int, cursor string, older bool, identifiers []string, extra ...string) ([]byte, error) {
	if lines <= 0 {
		lines = 100
	}
	if lines > 500 {
		lines = 500
	}
	args := append([]string{"-o", "json", "--no-pager", "-n", strconv.Itoa(lines)}, extra...)
	if priority < 0 || priority > 7 {
		return nil, fmt.Errorf("invalid journal priority %d", priority)
	}
	if priority < 7 {
		args = append(args, "-p", strconv.Itoa(priority))
	}
	if cursor != "" {
		if !IsSafeJournalCursor(cursor) {
			return nil, errors.New("invalid journal cursor")
		}
		args = append(args, "--after-cursor="+cursor)
	}
	if older {
		args = append(args, "--reverse")
	}
	if since != "" {
		window, err := scope.args(since)
		if err != nil {
			return nil, err
		}
		args = append(args, window...)
	} else if scope != (JournalScope{}) {
		return nil, errors.New("an archived journal needs a window")
	}
	if len(identifiers) > MaxJournalIdentifiers {
		return nil, fmt.Errorf("too many journal identifiers (%d > %d)", len(identifiers), MaxJournalIdentifiers)
	}
	for _, id := range identifiers {
		if !IsSafeJournalIdentifier(id) {
			return nil, fmt.Errorf("invalid journal identifier %q", id)
		}
		// Repeated matches on one field are ORed by journalctl.
		args = append(args, "SYSLOG_IDENTIFIER="+id)
	}
	return runAllowlisted(ctx, JournalctlPath, args)
}

// IsSafeJournalCursor accepts only bounded journal position tokens, not options.
func IsSafeJournalCursor(cursor string) bool {
	if len(cursor) > 256 || !strings.Contains(cursor, "=") {
		return false
	}
	for _, c := range cursor {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '=' || c == ';') {
			return false
		}
	}
	return true
}

// MaxJournalIdentifiers bounds how many SYSLOG_IDENTIFIER matches one query may carry.
const MaxJournalIdentifiers = 16

// JournalBands are the exact syslog priority ranges CountJournal accepts.
// `-p N` alone means N and every more severe level, so each band is a closed range.
var JournalBands = [...]string{"0..0", "1..1", "2..2", "3..3", "4..4", "5..5", "6..6", "7..7"}

const (
	journalCountTimeout = 20 * time.Second
	maxJournalCountLine = 4 << 10
)

// ErrJournalCountBudget reports that a count stopped at its time budget; the
// lines delivered before it are valid but do not cover the whole window.
var ErrJournalCountBudget = errors.New("journal count exceeded its time budget")

// CountJournal streams one SYSLOG_IDENTIFIER per entry in the window and band
// (`journalctl -o cat --output-fields=SYSLOG_IDENTIFIER`) to each without
// buffering the output. Entries without the field print nothing.
func CountJournal(ctx context.Context, scope JournalScope, since, band string, each func(identifier []byte)) error {
	return countJournal(ctx, scope, since, band, each, "--output-fields=SYSLOG_IDENTIFIER")
}

// CountKernelMessages streams the MESSAGE of every kernel entry in the window
// and band. It never greps: journalctl --grep exits 1 on a band with no match.
func CountKernelMessages(ctx context.Context, scope JournalScope, since, band string, each func(message []byte)) error {
	return countJournal(ctx, scope, since, band, each, "--output-fields=MESSAGE", "SYSLOG_IDENTIFIER="+KernelIdentifier)
}

func countJournal(ctx context.Context, scope JournalScope, since, band string, each func([]byte), selection ...string) error {
	window, err := scope.args(since)
	if err != nil {
		return err
	}
	if !slices.Contains(JournalBands[:], band) {
		return fmt.Errorf("invalid journal priority band %q", band)
	}
	runCtx, cancel := context.WithTimeout(ctx, journalCountTimeout)
	defer cancel()
	args := append(append([]string{"-o", "cat", "--no-pager"}, window...), "-p", band)
	args = append(args, selection...)
	// fixed binary constant JournalctlPath with validated args
	// nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command
	cmd := exec.CommandContext(runCtx, JournalctlPath, args...)
	cmd.Env = []string{"LANG=C", "LC_ALL=C", "PATH=/usr/bin:/bin"}
	// Once journalctl has exited, stop waiting for a child still holding its pipes.
	cmd.WaitDelay = time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderr, limit: 4096}
	if err := cmd.Start(); err != nil {
		return err
	}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, maxJournalCountLine), maxJournalCountLine)
	for sc.Scan() {
		each(sc.Bytes())
	}
	scanErr := sc.Err()
	if scanErr != nil {
		cancel() // stop journalctl rather than leave it blocked on a full pipe
	}
	waitErr := cmd.Wait()
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		return ErrJournalCountBudget
	}
	if scanErr != nil {
		return fmt.Errorf("journal count: %w", scanErr)
	}
	if waitErr != nil {
		return fmt.Errorf("%s failed: %w (%s)", JournalctlPath, waitErr, bytes.TrimSpace(stderr.Bytes()))
	}
	return nil
}

var journalWindows = map[string]time.Duration{
	"1m": time.Minute, "10m": 10 * time.Minute, "1h": time.Hour, "6h": 6 * time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour,
}

func validJournalWindow(since string) bool {
	_, ok := journalWindows[since]
	return ok
}

// IsSafeJournalIdentifier accepts SYSLOG_IDENTIFIER values that can be passed
// as a journalctl match without being read as an option or operator.
func IsSafeJournalIdentifier(id string) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		alnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !alnum && (i == 0 || (c != '.' && c != '_' && c != '-' && c != '@' && c != ':')) {
			return false
		}
	}
	return true
}

// vtyshQueries is the compile-time allowlist of read-only FRR JSON queries.
var vtyshQueries = map[string]string{
	"ip-route":         "show ip route json",
	"ipv6-route":       "show ipv6 route json",
	"bgp-summary":      "show bgp summary json",
	"bfd-peers":        "show bfd peers json",
	"ospf-neighbor":    "show ip ospf neighbor json",
	"ospf-router-lsa":  "show ip ospf database router json",
	"ospf6":            "show ipv6 ospf6 json",
	"ospf6-neighbor":   "show ipv6 ospf6 neighbor json",
	"ospf6-router-lsa": "show ipv6 ospf6 database router detail json",
	// Per-protocol tables, used when the full table exceeds the output cap.
	"ip-route-kernel":      "show ip route kernel json",
	"ip-route-connected":   "show ip route connected json",
	"ip-route-static":      "show ip route static json",
	"ip-route-ospf":        "show ip route ospf json",
	"ipv6-route-kernel":    "show ipv6 route kernel json",
	"ipv6-route-connected": "show ipv6 route connected json",
	"ipv6-route-static":    "show ipv6 route static json",
	"ipv6-route-ospf6":     "show ipv6 route ospf6 json",
}

func vtyshCommand(query string) (string, bool) {
	cmd, ok := vtyshQueries[query]
	return cmd, ok
}

// RunVtyshJSON executes one of the compile-time allowlisted read-only FRR JSON queries.
func RunVtyshJSON(ctx context.Context, query string) ([]byte, error) {
	cmd, ok := vtyshCommand(query)
	if !ok {
		return nil, fmt.Errorf("disallowed vtysh query %q", query)
	}
	return runAllowlisted(ctx, VtyshPath, []string{"-c", cmd})
}

// RunChronyTracking executes read-only `chronyc -c tracking`.
func RunChronyTracking(ctx context.Context) ([]byte, error) {
	return runAllowlisted(ctx, ChronycPath, []string{"-c", "tracking"})
}

// RunChronySources executes read-only `chronyc -n -c sources` (numeric addresses, no DNS lookups).
func RunChronySources(ctx context.Context) ([]byte, error) {
	return runAllowlisted(ctx, ChronycPath, []string{"-n", "-c", "sources"})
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

	// fixed binary constant UnixChkpwdPath with validated username
	// nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command
	cmd := exec.CommandContext(runCtx, UnixChkpwdPath, username, "nonull")
	cmd.WaitDelay = 500 * time.Millisecond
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
			if (c < 'a' || c > 'z') && c != '_' {
				return false
			}
		} else {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' && c != '-' {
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

// ErrOutputTruncated reports that an allowlisted subprocess wrote more than
// maxOutputBytes to stdout and was stopped cleanly rather than blocking.
var ErrOutputTruncated = errors.New("command output exceeded limit")

func runAllowlisted(ctx context.Context, bin string, args []string) ([]byte, error) {
	runCtx, cancel := context.WithTimeout(ctx, defaultTimeout)
	defer cancel()

	// bin is from fixed read-only allowlist
	// nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command
	cmd := exec.CommandContext(runCtx, bin, args...)
	cmd.WaitDelay = 500 * time.Millisecond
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
	out, readErr := io.ReadAll(io.LimitReader(stdout, maxOutputBytes+1))
	truncated := len(out) > maxOutputBytes
	if truncated {
		out = out[:maxOutputBytes]
		// Stop the child and close stdout before Wait so it cannot deadlock on a full pipe.
		cancel()
		_ = stdout.Close()
	}
	waitErr := cmd.Wait()
	if readErr != nil {
		return nil, readErr
	}
	if truncated {
		return out, fmt.Errorf("%s: %w", bin, ErrOutputTruncated)
	}
	if waitErr != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("%s timed out", bin)
		}
		return out, &commandFailure{bin: bin, err: waitErr, exitCode: exitCode(waitErr), stderr: string(bytes.TrimSpace(stderr.Bytes()))}
	}
	return out, nil
}

// commandFailure is a command that ran and exited unsuccessfully.
type commandFailure struct {
	bin      string
	err      error
	exitCode int
	stderr   string
}

func (f *commandFailure) Error() string {
	return fmt.Sprintf("%s failed: %v (%s)", f.bin, f.err, f.stderr)
}

func (f *commandFailure) Unwrap() error { return f.err }

func exitCode(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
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
