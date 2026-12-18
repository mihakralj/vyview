package vyosconfig

import (
	"bufio"
	"compress/gzip"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	RedactedValue = "[REDACTED]"
	ChangedSecret = "•••••• (changed)" //nolint:gosec // G101: redaction display placeholder, not a credential
)

var (
	bootKeyOnce sync.Once
	bootHMACKey []byte
)

func hmacKey() []byte {
	bootKeyOnce.Do(func() {
		bootHMACKey = make([]byte, 32)
		_, _ = rand.Read(bootHMACKey)
	})
	return bootHMACKey
}

func secretDigest(pathKey, rawVal string) string {
	mac := hmac.New(sha256.New, hmacKey())
	mac.Write([]byte(pathKey))
	mac.Write([]byte{0})
	mac.Write([]byte(rawVal))
	return hex.EncodeToString(mac.Sum(nil))
}

// Node represents a block or leaf in VyOS's hierarchical config.boot tree.
// Secrets are replaced with "[REDACTED]" during parsing and never retained in plaintext.
type Node struct {
	Name     string
	Value    string // non-empty for leaf values
	Block    bool
	Redacted bool
	hmacTag  string // per-boot keyed HMAC of raw secret for diff comparison only
	Children []*Node
}

// SetLine is a single flattened `set ...` command derived from the redacted tree.
type SetLine struct {
	Path     string
	Command  string
	Value    string
	Redacted bool
	hmacTag  string
}

// CommitRecord represents one entry from /config/archive/commits.
type CommitRecord struct {
	Revision  int // 0 = latest archive (config.boot.0.gz), 1 = previous, ...
	Label     string
	Timestamp time.Time
	TimeLabel string
	User      string
	Source    string
	Comment   string
}

// DiffEntry represents a line-level change between two redacted configurations.
type DiffEntry struct {
	Kind     string // "Added", "Removed", "Changed"
	Path     string
	Before   string
	After    string
	Redacted bool
}

// Snapshot holds the active redacted config, flattened set commands, commit history,
// and an optional two-revision diff.
type Snapshot struct {
	Root         *Node
	Lines        []SetLine
	SetBlock     string
	Commits      []CommitRecord
	CompareRev   int // -1 if no prior revision available
	CompareLabel string
	Diff         []DiffEntry
}

// Parse parses VyOS config.boot text and redacts all 19 secret classes on load.
func Parse(text string) *Node {
	root := &Node{Name: "root"}
	stack := []*Node{root}
	inBlockComment := false
	inPEMSecret := false
	var pemLeaf *Node
	var pemFullKey string
	var pemBuf strings.Builder

	scanner := bufio.NewScanner(strings.NewReader(text))
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for scanner.Scan() {
		rawLine := scanner.Text()
		line := strings.TrimSpace(rawLine)
		if inPEMSecret {
			pemBuf.WriteByte('\n')
			pemBuf.WriteString(line)
			if strings.Contains(line, "-----END ") || strings.HasSuffix(line, `"`) || strings.HasSuffix(line, `'`) {
				if pemLeaf != nil {
					pemLeaf.hmacTag = secretDigest(pemFullKey, pemBuf.String())
				}
				inPEMSecret = false
				pemLeaf = nil
				pemFullKey = ""
				pemBuf.Reset()
			}
			continue
		}
		if inBlockComment {
			if idx := strings.Index(line, "*/"); idx >= 0 {
				line = strings.TrimSpace(line[idx+2:])
				inBlockComment = false
			} else {
				continue
			}
		}
		for strings.HasPrefix(line, "/*") {
			if idx := strings.Index(line, "*/"); idx >= 0 {
				line = strings.TrimSpace(line[idx+2:])
			} else {
				inBlockComment = true
				line = ""
				break
			}
		}
		if line == "" || strings.HasPrefix(line, "//") || strings.HasPrefix(line, "#") {
			continue
		}
		// Strip trailing inline /* ... */ comments
		if idx := strings.Index(line, "/*"); idx >= 0 {
			if end := strings.Index(line[idx:], "*/"); end >= 0 {
				line = strings.TrimSpace(line[:idx] + " " + line[idx+end+2:])
			}
		}
		if line == "" {
			continue
		}
		if line == "}" {
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
			continue
		}
		parent := stack[len(stack)-1]
		if strings.HasSuffix(line, "{") {
			head := strings.TrimSpace(strings.TrimSuffix(line, "{"))
			// Check if block name itself contains a secret (e.g. `community public {` or `key "..." {`)
			tokens := splitTokens(head)
			pathSegs := ancestorPath(stack)
			displayName := head
			redacted := false
			var tag string
			if len(tokens) >= 2 && isSecretKey(pathSegs, tokens[0]) {
				tag = secretDigest(strings.Join(append(pathSegs, tokens[0]), " "), strings.Join(tokens[1:], " "))
				displayName = tokens[0] + " " + RedactedValue
				redacted = true
			}
			child := &Node{Name: displayName, Block: true, Redacted: redacted, hmacTag: tag}
			parent.Children = append(parent.Children, child)
			stack = append(stack, child)
			continue
		}
		// Leaf statement: either flag (`disable`) or `key value`
		tokens := splitTokens(line)
		if len(tokens) == 0 {
			continue
		}
		key := tokens[0]
		rawVal := ""
		if len(tokens) > 1 {
			rawVal = strings.Join(tokens[1:], " ")
		}
		pathSegs := ancestorPath(stack)
		fullKey := strings.Join(append(pathSegs, key), " ")
		redacted := rawVal != "" && isSecretLeaf(pathSegs, key, rawVal)
		val := rawVal
		var tag string
		if redacted {
			val = RedactedValue
			tag = secretDigest(fullKey, rawVal)
		}
		leaf := &Node{
			Name:     key,
			Value:    val,
			Redacted: redacted,
			hmacTag:  tag,
		}
		parent.Children = append(parent.Children, leaf)
		// If a PEM private key spans multiple lines, swallow interior base64 lines
		// into the redacted leaf's HMAC so none of the key body leaks as plaintext.
		if strings.Contains(rawVal, "-----BEGIN ") && strings.Contains(rawVal, "PRIVATE KEY") && !strings.Contains(rawVal, "-----END ") {
			inPEMSecret = true
			pemLeaf = leaf
			pemFullKey = fullKey
			pemBuf.Reset()
			pemBuf.WriteString(rawVal)
		}
	}
	return root
}

// Flatten returns canonical set commands and a copyable block spaced by configuration root.
func Flatten(root *Node) ([]SetLine, string) {
	if root == nil {
		return nil, ""
	}
	var lines []SetLine
	var walk func(n *Node, prefix []string, ancRedacted bool, ancTag string)
	walk = func(n *Node, prefix []string, ancRedacted bool, ancTag string) {
		for _, ch := range n.Children {
			effRedacted := ancRedacted || ch.Redacted
			effTag := ch.hmacTag
			if ancTag != "" {
				if effTag == "" {
					effTag = ancTag
				} else {
					effTag = ancTag + ":" + effTag
				}
			}
			if len(ch.Children) > 0 {
				walk(ch, append(prefix, ch.Name), effRedacted, effTag)
				continue
			}
			p := strings.Join(append(append([]string(nil), prefix...), ch.Name), " ")
			cmd := "set " + p
			if ch.Value != "" {
				if ch.Redacted {
					cmd += " '" + RedactedValue + "'"
				} else {
					cmd += " " + quoteSetVal(ch.Value)
				}
			}
			lines = append(lines, SetLine{
				Path:     p,
				Command:  cmd,
				Value:    ch.Value,
				Redacted: effRedacted,
				hmacTag:  effTag,
			})
		}
	}
	walk(root, nil, false, "")
	var b strings.Builder
	var lastRoot string
	for i, l := range lines {
		rootName, _, _ := strings.Cut(l.Path, " ")
		if i > 0 {
			b.WriteByte('\n')
			if rootName != lastRoot {
				b.WriteByte('\n')
			}
		}
		b.WriteString(l.Command)
		lastRoot = rootName
	}
	return lines, b.String()
}

// Diff compares two redacted flattened configurations. Secret changes compare
// per-boot HMAC digests so they render strictly as "•••••• (changed)".
func Diff(before, after []SetLine) []DiffEntry {
	bMap := make(map[string][]SetLine, len(before))
	aMap := make(map[string][]SetLine, len(after))
	keySet := make(map[string]struct{}, len(before)+len(after))
	for _, l := range before {
		bMap[l.Path] = append(bMap[l.Path], l)
		keySet[l.Path] = struct{}{}
	}
	for _, l := range after {
		aMap[l.Path] = append(aMap[l.Path], l)
		keySet[l.Path] = struct{}{}
	}
	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	var out []DiffEntry
	for _, k := range keys {
		bs := bMap[k]
		as := aMap[k]
		if len(bs) == 0 {
			for _, a := range as {
				val := displayVal(a)
				out = append(out, DiffEntry{Kind: "Added", Path: k, Before: "—", After: val, Redacted: a.Redacted})
			}
			continue
		}
		if len(as) == 0 {
			for _, b := range bs {
				val := displayVal(b)
				out = append(out, DiffEntry{Kind: "Removed", Path: k, Before: val, After: "—", Redacted: b.Redacted})
			}
			continue
		}
		// Single-valued path comparison
		if len(bs) == 1 && len(as) == 1 {
			b, a := bs[0], as[0]
			if b.Redacted || a.Redacted {
				if b.hmacTag != a.hmacTag {
					out = append(out, DiffEntry{Kind: "Changed", Path: k, Before: RedactedValue, After: ChangedSecret, Redacted: true})
				}
				continue
			}
			if b.Value != a.Value {
				out = append(out, DiffEntry{Kind: "Changed", Path: k, Before: displayVal(b), After: displayVal(a)})
			}
			continue
		}
		// Multi-valued leaf comparison (e.g. multiple addresses or interfaces)
		bVals := make([]string, len(bs))
		aVals := make([]string, len(as))
		for i, x := range bs {
			bVals[i] = x.Value + "|" + x.hmacTag
		}
		for i, x := range as {
			aVals[i] = x.Value + "|" + x.hmacTag
		}
		for i, x := range bs {
			if !slices.Contains(aVals, bVals[i]) {
				out = append(out, DiffEntry{Kind: "Removed", Path: k, Before: displayVal(x), After: "—", Redacted: x.Redacted})
			}
		}
		for i, x := range as {
			if !slices.Contains(bVals, aVals[i]) {
				out = append(out, DiffEntry{Kind: "Added", Path: k, Before: "—", After: displayVal(x), Redacted: x.Redacted})
			}
		}
	}
	return out
}

// ParseCommits decodes VyOS /config/archive/commits (`|<unix>|<user>|<via>|<comment>|`).
func ParseCommits(text string) []CommitRecord {
	var commits []CommitRecord
	scanner := bufio.NewScanner(strings.NewReader(text))
	rev := 0
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		parts := strings.Split(strings.Trim(line, "|"), "|")
		if len(parts) < 3 {
			continue
		}
		tsInt, err := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
		if err != nil {
			continue
		}
		ts := time.Unix(tsInt, 0).UTC()
		user := strings.TrimSpace(parts[1])
		via := strings.TrimSpace(parts[2])
		comment := ""
		if len(parts) >= 4 {
			comment = strings.TrimSpace(parts[3])
		}
		commits = append(commits, CommitRecord{
			Revision:  rev,
			Label:     fmt.Sprintf("r%d", rev),
			Timestamp: ts,
			TimeLabel: ts.Format("2006-01-02 15:04:05 UTC"),
			User:      user,
			Source:    formatCommitSource(via),
			Comment:   comment,
		})
		rev++
	}
	return commits
}

const maxConfigFileBytes = 16 << 20

func readBoundedFile(root fs.FS, name string, limit int64) ([]byte, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, limit))
}

// LoadFromFS reads active /config/config.boot, /config/archive/commits, and compares
// against archived revision `compareRev` (defaulting to 1 if present, else 0).
func LoadFromFS(root fs.FS, compareRev int) (Snapshot, error) {
	activeRaw, err := readBoundedFile(root, "config/config.boot", maxConfigFileBytes)
	if err != nil {
		return Snapshot{}, err
	}
	tree := Parse(string(activeRaw))
	lines, setBlock := Flatten(tree)

	var commits []CommitRecord
	if cData, err := readBoundedFile(root, "config/archive/commits", 4<<20); err == nil {
		commits = ParseCommits(string(cData))
	}

	snap := Snapshot{
		Root:       tree,
		Lines:      lines,
		SetBlock:   setBlock,
		Commits:    commits,
		CompareRev: -1,
	}

	// Pick comparison revision: requested rev, or r1 (previous commit) if available, else r0.
	targetRev := compareRev
	if targetRev < 0 {
		if len(commits) > 1 {
			targetRev = 1
		} else if len(commits) == 1 {
			targetRev = 0
		}
	}
	if targetRev >= 0 {
		if priorText, err := readGzipFile(root, path.Join("config/archive", fmt.Sprintf("config.boot.%d.gz", targetRev))); err == nil {
			priorTree := Parse(priorText)
			priorLines, _ := Flatten(priorTree)
			snap.CompareRev = targetRev
			snap.CompareLabel = fmt.Sprintf("r%d", targetRev)
			snap.Diff = Diff(priorLines, lines)
		}
	}
	return snap, nil
}

func readGzipFile(root fs.FS, name string) (string, error) {
	f, err := root.Open(name)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", err
	}
	defer func() { _ = gz.Close() }()
	data, err := io.ReadAll(io.LimitReader(gz, 4<<20))
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// isSecretLeaf implements the 19-class VyOS secret redaction rules.
func isSecretLeaf(ancestors []string, key, rawVal string) bool {
	if isSecretKey(ancestors, key) {
		return true
	}
	upperPath := strings.ToUpper(strings.Join(ancestors, " ") + " " + key)
	// Heuristic container / env / generic token checks
	if strings.Contains(upperPath, "ENVIRONMENT") {
		for _, tok := range []string{"SECRET", "TOKEN", "PASSWORD", "PASSWD", "API_KEY", "APIKEY", "PRIVATE_KEY", "CREDENTIAL", "AUTH_KEY", "PSK", "PASSPHRASE"} {
			if strings.Contains(upperPath, tok) {
				return true
			}
		}
	}
	// Detect PEM private key blobs anywhere
	if strings.Contains(rawVal, "PRIVATE KEY") {
		return true
	}
	return false
}

func isSecretKey(ancestors []string, key string) bool {
	lk := strings.ToLower(key)
	switch lk {
	case "encrypted-password", "plaintext-password", "password", "passwd",
		"private-key", "preshared-key", "pre-shared-secret", "psk",
		"shared-secret", "secret", "passphrase", "jwt-secret", "api-key",
		"token", "auth-key", "md5-key", "privacy-key", "community":
		return true
	}
	pathStr := strings.ToLower(strings.Join(ancestors, " "))
	if lk == "key" {
		for _, ctx := range []string{"api", "http-api", "graphql", "ssh", "pki", "ipsec", "wireguard", "openvpn", "authentication", "bgp", "ospf", "bfd", "vrrp", "snmp", "radius", "tacacs", "tacplus", "ddns", "dynamic", "dns", "wifi", "wireless", "wpa", "pppoe"} {
			if strings.Contains(pathStr, ctx) {
				return true
			}
		}
	}
	if lk == "value" && (strings.Contains(pathStr, "environment") || strings.Contains(pathStr, "secret")) {
		for _, tok := range []string{"secret", "token", "password", "passwd", "key", "psk", "passphrase", "credential"} {
			if strings.Contains(pathStr, tok) {
				return true
			}
		}
	}
	return false
}

func ancestorPath(stack []*Node) []string {
	out := make([]string, 0, len(stack))
	for _, n := range stack[1:] {
		out = append(out, n.Name)
	}
	return out
}

func splitTokens(line string) []string {
	var tokens []string
	var cur strings.Builder
	var quote byte
	for i := 0; i < len(line); i++ {
		c := line[i]
		if quote != 0 {
			if c == quote {
				quote = 0
				continue
			}
			if c == '\\' && i+1 < len(line) {
				i++
				cur.WriteByte(line[i])
				continue
			}
			cur.WriteByte(c)
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == ' ' || c == '\t' {
			if cur.Len() > 0 {
				tokens = append(tokens, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(c)
	}
	if cur.Len() > 0 {
		tokens = append(tokens, cur.String())
	}
	return tokens
}

func quoteSetVal(v string) string {
	return "'" + strings.ReplaceAll(v, "'", `\'`) + "'"
}

func displayVal(l SetLine) string {
	if l.Redacted {
		return RedactedValue
	}
	if l.Value == "" {
		return "(flag)"
	}
	return l.Value
}

func formatCommitSource(via string) string {
	switch strings.ToLower(via) {
	case "cli":
		return "CLI"
	case "vyos-boot-config-loader", "boot":
		return "Boot"
	case "api", "http-api", "graphql":
		return "API"
	case "mcp":
		return "MCP"
	default:
		if via == "" {
			return "System"
		}
		return via
	}
}

// FirewallRule summarizes a configured rule under VyOS `firewall { ipv4|ipv6 ... }`.
type FirewallRule struct {
	Family      string // "IPv4" or "IPv6"
	Chain       string // e.g. "forward/filter"
	RuleID      string
	Action      string
	Match       string
	Description string
}

// Flowtable summarizes a configured VyOS `firewall { flowtable <name> { ... } }`.
type Flowtable struct {
	Name       string
	Offload    string
	Interfaces []string
}

// ExtractFirewall reads configured rules and flowtables from a parsed config tree.
func ExtractFirewall(root *Node) ([]FirewallRule, []Flowtable, string) {
	if root == nil {
		return nil, nil, ""
	}
	var fw *Node
	for _, ch := range root.Children {
		if ch.Name == "firewall" {
			fw = ch
			break
		}
	}
	if fw == nil {
		return nil, nil, ""
	}

	var rules []FirewallRule
	var tables []Flowtable
	var offloadDelay string

	for _, child := range fw.Children {
		if child.Name == "global-options" {
			for _, g := range child.Children {
				if g.Name == "hardware-offload-delay" {
					offloadDelay = g.Value
				}
			}
			continue
		}
		if strings.HasPrefix(child.Name, "flowtable ") {
			ft := Flowtable{Name: strings.TrimPrefix(child.Name, "flowtable ")}
			for _, f := range child.Children {
				switch f.Name {
				case "offload":
					ft.Offload = f.Value
				case "interface":
					ft.Interfaces = append(ft.Interfaces, f.Value)
				}
			}
			if ft.Offload == "" {
				ft.Offload = "software"
			}
			tables = append(tables, ft)
			continue
		}
		if child.Name == "ipv4" || child.Name == "ipv6" {
			fam := "IPv4"
			if child.Name == "ipv6" {
				fam = "IPv6"
			}
			walkFirewallHooks(fam, "", child.Children, &rules)
		}
	}
	return rules, tables, offloadDelay
}

func walkFirewallHooks(family, chainPath string, nodes []*Node, out *[]FirewallRule) {
	for _, n := range nodes {
		if strings.HasPrefix(n.Name, "rule ") {
			r := FirewallRule{
				Family: family,
				Chain:  chainPath,
				RuleID: strings.TrimPrefix(n.Name, "rule "),
			}
			var matchParts []string
			for _, attr := range n.Children {
				switch attr.Name {
				case "action":
					r.Action = attr.Value
				case "description":
					r.Description = attr.Value
				case "offload-target":
					matchParts = append(matchParts, "target "+attr.Value)
				default:
					if attr.Value != "" {
						matchParts = append(matchParts, attr.Name+" "+attr.Value)
					} else if len(attr.Children) > 0 {
						matchParts = append(matchParts, attr.Name)
					}
				}
			}
			if r.Action == "" {
				r.Action = "accept"
			}
			r.Match = strings.Join(matchParts, " · ")
			if r.Match == "" {
				r.Match = "any"
			}
			*out = append(*out, r)
			continue
		}
		if len(n.Children) > 0 {
			next := n.Name
			if chainPath != "" {
				next = chainPath + " / " + n.Name
			}
			walkFirewallHooks(family, next, n.Children, out)
		}
	}
}

// FirewallGroup summarizes a VyOS `firewall group <kind> <name>` object.
type FirewallGroup struct {
	Kind        string // e.g. "address-group", "network-group", "dynamic-group address-group"
	Name        string
	Description string
	Members     []string
}

// ExtractFirewallGroups returns the reusable address, network, port, interface and other
// firewall groups in configuration order.
func ExtractFirewallGroups(root *Node) []FirewallGroup {
	var out []FirewallGroup
	var walk func(prefix string, nodes []*Node)
	walk = func(prefix string, nodes []*Node) {
		for _, n := range nodes {
			kind, name, tagged := strings.Cut(n.Name, " ")
			if !tagged {
				if n.Block {
					walk(prefix+n.Name+" ", n.Children)
				}
				continue
			}
			g := FirewallGroup{Kind: prefix + kind, Name: name}
			for _, m := range n.Children {
				switch {
				case m.Name == "description":
					g.Description = m.Value
				case m.Value != "" && m.Name == "include":
					g.Members = append(g.Members, "include "+m.Value)
				case m.Value != "":
					g.Members = append(g.Members, m.Value)
				}
			}
			out = append(out, g)
		}
	}
	if groups := findChild(findChild(root, "firewall"), "group"); groups != nil {
		walk("", groups.Children)
	}
	return out
}
