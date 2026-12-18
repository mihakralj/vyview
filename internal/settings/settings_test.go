package settings

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSpeedTestProvidersPersistAcrossOpen(t *testing.T) {
	dir := t.TempDir()
	users := `{"vyos":{"theme":"dark"}}`
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(`{"version":1,"users":`+users+`}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil || !s.Persistent() || s.SpeedTestProviders() != nil {
		t.Fatalf("Open = %v, persistent %v", err, s.Persistent())
	}
	want := map[string]bool{"ookla": true, "mlab": false}
	if err := s.SetSpeedTestProviders(want); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, FileName))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("settings.json mode = %v, %v", info, err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.SpeedTestProviders(); len(got) != 2 || got["ookla"] != true || got["mlab"] != false {
		t.Fatalf("reopened providers = %v", got)
	}
	var doc document
	data, _ := os.ReadFile(filepath.Join(dir, FileName))
	var compact bytes.Buffer
	if json.Unmarshal(data, &doc) != nil || doc.Version != Version || json.Compact(&compact, doc.Users) != nil || compact.String() != users {
		t.Fatalf("write lost user records or version: %s", data)
	}
}

func TestCorruptFileIsSetAside(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil || s.SpeedTestProviders() != nil {
		t.Fatalf("Open corrupt = %v", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || !strings.HasSuffix(entries[0].Name(), ".corrupt") {
		t.Fatalf("corrupt file not set aside: %v", entries)
	}
}

func TestNewerVersionRefusesWrites(t *testing.T) {
	dir := t.TempDir()
	body := `{"version":99,"speedtest":{"providers":{"fast":false}}}`
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil || s.Persistent() || s.SpeedTestProviders()["fast"] {
		t.Fatalf("Open newer = %v, persistent %v, providers %v", err, s.Persistent(), s.SpeedTestProviders())
	}
	if err := s.SetSpeedTestProviders(map[string]bool{"fast": true}); !errors.Is(err, ErrNewerVersion) {
		t.Fatalf("write to newer file = %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, FileName)); string(data) != body {
		t.Fatalf("newer file rewritten: %s", data)
	}
}
