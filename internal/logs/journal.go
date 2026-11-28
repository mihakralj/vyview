package logs

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	vyexec "github.com/mihakralj/vyview/internal/exec"
)

// Entry represents a single parsed systemd journal record.
type Entry struct {
	Timestamp time.Time
	TimeLabel string
	ShortTime string
	Priority  int    // syslog 0..7
	Severity  string // "Critical", "Error", "Warning", "Info", "Debug"
	Status    string // "warning", "ok", "info" (for overview event dot)
	Unit      string
	Message   string
	Related   string // deep link into vyview (e.g. /interfaces/eth0, /system)
}

// Snapshot holds recent journal entries and a 7-bucket volume histogram.
type Snapshot struct {
	Entries []Entry
	Buckets []int
	ErrWarn int
}

// Collect queries systemd journald via the allowlisted internal/exec runner.
func Collect(ctx context.Context, lines int, rangeID string) (Snapshot, error) {
	raw, err := vyexec.RunJournalJSON(ctx, lines, rangeID)
	if err != nil {
		return Snapshot{}, err
	}
	return ParseJSONLines(raw, time.Now().UTC()), nil
}

// ParseJSONLines decodes newline-delimited `journalctl -o json` output into
// newest-first Entry records and a 7-bucket count histogram.
func ParseJSONLines(raw []byte, now time.Time) Snapshot {
	var parsed []Entry
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var fields map[string]any
		if err := json.Unmarshal(line, &fields); err != nil {
			continue
		}
		msg := extractString(fields["MESSAGE"])
		if msg == "" {
			continue
		}
		prio := 6
		if pStr := extractString(fields["PRIORITY"]); pStr != "" {
			if p, err := strconv.Atoi(pStr); err == nil && p >= 0 && p <= 7 {
				prio = p
			}
		}
		ts := now
		if tsStr := extractString(fields["__REALTIME_TIMESTAMP"]); tsStr != "" {
			if usec, err := strconv.ParseInt(tsStr, 10, 64); err == nil && usec > 0 {
				ts = time.UnixMicro(usec).UTC()
			}
		}
		unit := firstNonEmpty(
			extractString(fields["SYSLOG_IDENTIFIER"]),
			strings.TrimSuffix(extractString(fields["_SYSTEMD_UNIT"]), ".service"),
			extractString(fields["_COMM"]),
			"system",
		)
		sev, st := mapPriority(prio)
		parsed = append(parsed, Entry{
			Timestamp: ts,
			TimeLabel: ts.Format("2006-01-02 15:04:05 UTC"),
			ShortTime: ts.Format("15:04:05"),
			Priority:  prio,
			Severity:  sev,
			Status:    st,
			Unit:      unit,
			Message:   msg,
			Related:   inferRelatedLink(unit, msg),
		})
	}

	// Build 7-bucket histogram spanning oldest..newest entry.
	buckets := make([]int, 7)
	errWarn := 0
	if len(parsed) > 0 {
		minTS := parsed[0].Timestamp
		maxTS := parsed[0].Timestamp
		for _, e := range parsed {
			if e.Timestamp.Before(minTS) {
				minTS = e.Timestamp
			}
			if e.Timestamp.After(maxTS) {
				maxTS = e.Timestamp
			}
			if e.Priority <= 4 {
				errWarn++
			}
		}
		span := maxTS.Sub(minTS)
		for _, e := range parsed {
			idx := 6
			if span > 0 {
				idx = int(float64(e.Timestamp.Sub(minTS)) / float64(span) * 6.999)
				if idx < 0 {
					idx = 0
				}
				if idx > 6 {
					idx = 6
				}
			}
			buckets[idx]++
		}
	}

	// Reverse so newest entries appear first in tables.
	for i, j := 0, len(parsed)-1; i < j; i, j = i+1, j-1 {
		parsed[i], parsed[j] = parsed[j], parsed[i]
	}

	return Snapshot{
		Entries: parsed,
		Buckets: buckets,
		ErrWarn: errWarn,
	}
}

func extractString(v any) string {
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val)
	case []any:
		// journalctl encodes non-UTF8 messages as JSON byte arrays
		buf := make([]byte, 0, len(val))
		for _, elem := range val {
			if f, ok := elem.(float64); ok && f >= 0 && f <= 255 {
				buf = append(buf, byte(f))
			}
		}
		return strings.TrimSpace(string(buf))
	case float64:
		return fmt.Sprintf("%.0f", val)
	default:
		return ""
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func mapPriority(prio int) (severity, status string) {
	switch {
	case prio <= 2:
		return "Critical", "warning"
	case prio == 3:
		return "Error", "warning"
	case prio == 4:
		return "Warning", "warning"
	case prio <= 6:
		return "Info", "info"
	default:
		return "Debug", "info"
	}
}

func inferRelatedLink(unit, msg string) string {
	lu := strings.ToLower(unit)
	lm := strings.ToLower(msg)
	switch {
	case strings.Contains(lu, "kea") || strings.Contains(lu, "dhcp") || strings.Contains(lu, "pdns") || strings.Contains(lu, "chrony"):
		return "/services"
	case strings.Contains(lu, "bgpd") || strings.Contains(lu, "ospf") || strings.Contains(lu, "zebra") || strings.Contains(lu, "frr"):
		return "/routing"
	case strings.Contains(lu, "wireguard") || strings.Contains(lm, "wg0"):
		return "/vpn/wireguard"
	case strings.Contains(lu, "pppd") || strings.Contains(lu, "pppoe") || strings.Contains(lm, "link is up") || strings.Contains(lm, "link is down") || strings.Contains(lm, "carrier"):
		return "/interfaces"
	case strings.Contains(lu, "vyos-config") || strings.Contains(lm, "commit"):
		return "/config"
	default:
		return "/system"
	}
}
