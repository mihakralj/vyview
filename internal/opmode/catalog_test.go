package opmode

import (
	"encoding/json"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
)

func TestLoadReadsOnlySafeHelp(t *testing.T) {
	root := fstest.MapFS{
		"show/interfaces/node.def":          {Data: []byte("help: Interface summary\nrun: private-directive\nallowed: secret\n")},
		"show/interfaces/node.tag/node.def": {Data: []byte("help: Interface name\n")},
		"show/broken/node.def":              {Data: []byte("run: private-directive")},
		"show/alias/node.def":               {Mode: fs.ModeSymlink, Data: []byte("../../interfaces/node.def")},
		"show/pipe/node.def":                {Mode: fs.ModeNamedPipe},
		"set/node.def":                      {Data: []byte("help: outside tree")},
		"monitor/log/priority/err/node.def": {Data: []byte("help: Monitor errors\nrun: private-directive")},
	}
	c := Load(root)
	b, _ := json.Marshal(c)
	if len(c.Nodes) != 3 || !c.Nodes["show interfaces"].Run || c.Nodes["show interfaces node.tag"].Help != "Interface name" || !c.Nodes["monitor log priority err"].Run ||
		strings.Contains(string(b), "private-directive") || strings.Contains(string(b), "secret") || !strings.Contains(c.Message, "Partial") {
		t.Fatal(string(b))
	}
	if c := Load(fstest.MapFS{}); len(c.Nodes) != 0 || !strings.Contains(c.Message, "unavailable") {
		t.Fatalf("missing metadata: %+v", c)
	}
}
