package logs

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	vyexec "github.com/mihakralj/vyview/internal/exec"
)

// Image is an installed but inactive VyOS image with its own persistent journal.
type Image struct {
	Name string
	// LastWrite is the journal directory's modification time, a cheap
	// stand-in for the image's last boot used to order the list.
	LastWrite time.Time
}

// ArchivedImages lists inactive images that kept a journal, most recently used first.
func ArchivedImages() []Image {
	return archivedImages(vyexec.ImageRoot, "/proc/cmdline")
}

func archivedImages(root, cmdline string) []Image {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	running := runningImage(cmdline)
	var out []Image
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || name == running {
			continue
		}
		if _, ok := vyexec.ImageJournalDir(name); !ok {
			continue
		}
		info, err := os.Stat(filepath.Join(root, name, "rw/var/log/journal"))
		if err != nil || !info.IsDir() {
			continue
		}
		out = append(out, Image{Name: name, LastWrite: info.ModTime().UTC()})
	}
	slices.SortFunc(out, func(a, b Image) int {
		return cmp.Or(b.LastWrite.Compare(a.LastWrite), cmp.Compare(a.Name, b.Name))
	})
	return out
}

// runningImage reads the booted image from the kernel command line
// (vyos-union=/boot/<image>), falling back to BOOT_IMAGE=/boot/<image>/vmlinuz.
func runningImage(cmdline string) string {
	raw, err := os.ReadFile(cmdline) //nolint:gosec // G304: reads /proc/cmdline (or test fixture path)
	if err != nil {
		return ""
	}
	var boot string
	for _, field := range strings.Fields(string(raw)) {
		if v, ok := strings.CutPrefix(field, "vyos-union=/boot/"); ok {
			return strings.Trim(v, "/")
		}
		if v, ok := strings.CutPrefix(field, "BOOT_IMAGE=/boot/"); ok {
			boot, _, _ = strings.Cut(v, "/")
		}
	}
	return boot
}

// An inactive image's journal no longer grows, so its end is read once.
var imageEnds sync.Map // image name -> time.Time

// ImageScope resolves an archived image to the journal scope its queries read.
func ImageScope(ctx context.Context, image string) (vyexec.JournalScope, error) {
	if image == "" {
		return vyexec.JournalScope{}, nil
	}
	dir, ok := vyexec.ImageJournalDir(image)
	if !ok {
		return vyexec.JournalScope{}, os.ErrNotExist
	}
	if end, ok := imageEnds.Load(image); ok {
		return vyexec.JournalScope{Dir: dir, End: end.(time.Time)}, nil
	}
	end, err := vyexec.JournalEnd(ctx, dir)
	if err != nil {
		return vyexec.JournalScope{}, err
	}
	imageEnds.Store(image, end)
	return vyexec.JournalScope{Dir: dir, End: end}, nil
}
