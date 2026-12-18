package wan

import (
	"bufio"
	"bytes"
	"fmt"
	"math"
	"math/bits"
	"strconv"
	"strings"
)

// NTPSource is one row of `chronyc -n -c sources`.
type NTPSource struct {
	Mode      string // Server, Peer, Reference clock
	State     string // Selected, Combined, Not combined, Unreachable, Falseticker, Too variable
	Selected  bool
	Address   string
	Stratum   int
	PollSec   int
	Reach     int   // 8-bit octal reachability register
	LastRxSec int64 // -1 when never received
	OffsetMs  float64
	ErrorMs   float64
}

var sourceModes = map[string]string{"^": "Server", "=": "Peer", "#": "Reference clock"}

var sourceStates = map[string]string{
	"*": "Selected", "+": "Combined", "-": "Not combined",
	"?": "Unreachable", "x": "Falseticker", "~": "Too variable",
}

// ParseChronySources parses CSV lines: mode,state,address,stratum,poll(log2 s),
// reach(octal),last rx(s),adjusted offset(s),measured offset(s),error(s).
func ParseChronySources(raw []byte) []NTPSource {
	var out []NTPSource
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		f := strings.Split(strings.TrimSpace(sc.Text()), ",")
		if len(f) < 10 {
			continue
		}
		s := NTPSource{Mode: sourceModes[f[0]], State: sourceStates[f[1]], Address: f[2], LastRxSec: -1}
		if s.Mode == "" {
			s.Mode = f[0]
		}
		if s.State == "" {
			s.State = f[1]
		}
		s.Selected = f[1] == "*"
		s.Stratum, _ = strconv.Atoi(f[3])
		if poll, err := strconv.Atoi(f[4]); err == nil && poll >= 0 && poll < 31 {
			s.PollSec = 1 << poll
		}
		if reach, err := strconv.ParseUint(f[5], 8, 8); err == nil {
			s.Reach = int(reach)
		}
		if rx, err := strconv.ParseInt(f[6], 10, 64); err == nil && rx >= 0 && rx != math.MaxUint32 {
			s.LastRxSec = rx
		}
		if v, err := strconv.ParseFloat(f[7], 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
			s.OffsetMs = v * 1000
		}
		if v, err := strconv.ParseFloat(f[9], 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
			s.ErrorMs = v * 1000
		}
		out = append(out, s)
	}
	return out
}

// ReachCount is the number of the last eight polls that were answered.
func ReachCount(reach int) int { return bits.OnesCount8(uint8(reach & 0xff)) } //nolint:gosec // G115: NTP reach register is 8-bit mask

// DescribeClockOffset formats chrony's system-time offset, which is positive
// when the system clock is slow of NTP time.
func DescribeClockOffset(ms float64) string {
	dir := "slow"
	if ms < 0 {
		dir = "fast"
	}
	return FormatDuration(math.Abs(ms)) + " " + dir
}

// DescribeFrequency formats chrony's frequency error, positive when the
// uncorrected system clock runs fast.
func DescribeFrequency(ppm float64) string {
	dir := "fast"
	if ppm < 0 {
		dir = "slow"
	}
	return fmt.Sprintf("%.3f ppm %s", math.Abs(ppm), dir)
}

// FormatDuration formats a non-negative millisecond value for display.
func FormatDuration(ms float64) string {
	switch {
	case ms < 1:
		return fmt.Sprintf("%.3f ms", ms)
	case ms < 10:
		return fmt.Sprintf("%.2f ms", ms)
	case ms < 1000:
		return fmt.Sprintf("%.1f ms", ms)
	default:
		return fmt.Sprintf("%.2f s", ms/1000)
	}
}
