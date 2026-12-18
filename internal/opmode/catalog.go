// Package opmode reads display metadata, not executable VyOS definitions.
package opmode

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

type Node struct {
	Help string `json:"help"`
	Run  bool   `json:"leaf,omitempty"` // Presence only; never retain the directive.
}

type Catalog struct {
	Nodes   map[string]Node `json:"nodes"`
	Message string          `json:"message"`
}

var token = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

// Load accepts an FS rooted at vyatta-op/templates. Only ordinary directories
// and small, regular node.def files are considered. No wrappers, completions,
// variable expansion, or source directives are interpreted.
func Load(root fs.FS) Catalog {
	c := Catalog{Nodes: make(map[string]Node)}
	partial, entries := false, 0
	var bytesRead int64
	for _, start := range []string{"show", "monitor/log"} {
		if strings.Contains(start, "/") {
			info, err := fs.Lstat(root, "monitor")
			if err != nil || !info.IsDir() {
				continue
			}
		}
		info, err := fs.Lstat(root, start)
		if err != nil || !info.IsDir() {
			if start == "show" || !errors.Is(err, fs.ErrNotExist) {
				partial = true
			}
			continue
		}
		err = fs.WalkDir(root, start, func(name string, d fs.DirEntry, err error) error {
			entries++
			if entries > 65536 || len(c.Nodes) >= 16384 {
				partial = true
				return fs.SkipAll
			}
			if err != nil {
				if !(name == "monitor/log" && errors.Is(err, fs.ErrNotExist)) {
					partial = true
				}
				return nil //nolint:nilerr // partial=true records skipped entry without aborting walk
			}
			if d.Type()&fs.ModeSymlink != 0 {
				partial = true
				return nil //nolint:nilerr // partial=true records skipped entry without aborting walk
			}
			if d.IsDir() {
				if len(name) > 512 || (!token.MatchString(d.Name()) && d.Name() != "node.tag") {
					partial = true
					return fs.SkipDir
				}
				return nil //nolint:nilerr // partial=true records skipped entry without aborting walk
			}
			if d.Name() != "node.def" {
				return nil //nolint:nilerr // partial=true records skipped entry without aborting walk
			}
			info, err := d.Info()
			if err != nil || !info.Mode().IsRegular() || info.Size() > 64<<10 {
				partial = true
				return nil //nolint:nilerr // partial=true records skipped entry without aborting walk
			}
			bytesRead += info.Size()
			if bytesRead > 32<<20 {
				partial = true
				return fs.SkipAll
			}
			n, ok := readNode(root, name)
			if !ok {
				partial = true
				return nil //nolint:nilerr // partial=true records skipped entry without aborting walk
			}
			key := strings.ReplaceAll(path.Dir(name), "/", " ")
			c.Nodes[key] = n
			return nil
		})
		if err != nil {
			partial = true
		}
	}
	switch {
	case len(c.Nodes) == 0:
		c.Message = "Installed CLI definitions unavailable. Dashboard pages remain accessible."
	case partial:
		c.Message = "Partial installed CLI index: missing, unreadable or unsupported definitions were omitted."
	default:
		c.Message = "Installed CLI definitions. Dynamic argument completions are not evaluated."
	}
	return c
}

func readNode(root fs.FS, name string) (Node, bool) {
	f, err := root.Open(name)
	if err != nil {
		return Node{}, false
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, (64<<10)+1))
	if err != nil || len(b) > 64<<10 {
		return Node{}, false
	}
	var n Node
	for line := range bytes.SplitSeq(b, []byte{'\n'}) {
		if value, ok := bytes.CutPrefix(line, []byte("help:")); ok && n.Help == "" {
			h := strings.TrimSpace(string(value))
			if len(h) <= 512 && utf8.ValidString(h) && strings.IndexFunc(h, unicode.IsControl) == -1 {
				n.Help = h
			}
		}
		if bytes.HasPrefix(line, []byte("run:")) {
			n.Run = true
		}
	}
	return n, n.Help != ""
}
