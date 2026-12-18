package live

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mihakralj/vyview/internal/demo"
)

// installerCopy is where scripts/install.sh keeps itself for upgrades and maintenance.
// It is absent when vyview was not installed by install.sh or ran with --no-persist.
var installerCopy = "/config/user-data/vyview/install.sh"

func (p *Provider) dataStore() *demo.DataStore {
	h, adv := p.store.StorageHealth()
	if h == nil {
		note := "History is kept in memory only and is lost on restart (-data-path none)."
		if adv != "" {
			note = "History is kept in memory only because vyview.ring could not be opened: " + adv
		}
		return &demo.DataStore{Note: note}
	}
	tiers := []string{tierSpan("1-minute", h.T2Capacity, time.Minute)}
	if h.T3Capacity > 0 {
		tiers = append(tiers, tierSpan("5-minute", h.T3Capacity, 5*time.Minute))
	}
	if h.T4Capacity > 0 {
		tiers = append(tiers, tierSpan("hourly", h.T4Capacity, time.Hour))
	}
	ds := &demo.DataStore{
		Path:      h.Path,
		Profile:   h.Profile,
		Size:      formatBytes(uint64(max(h.FileBytes, 0))),
		Retention: strings.Join(tiers, " · "),
	}
	if _, err := os.Stat(installerCopy); err != nil {
		ds.Note = fmt.Sprintf("This vyview was not installed with install.sh, so there is no reset command. To clear history, stop the service that runs vyview, rename %s to a backup name, and start the service again.", h.Path)
	} else {
		ds.ResetCommand = "sudo bash " + installerCopy + " --reset-data --data-dir " + shellQuote(filepath.Dir(h.Path))
	}
	return ds
}

func tierSpan(label string, slots int, step time.Duration) string {
	days := int(time.Duration(slots) * step / (24 * time.Hour))
	if days >= 365 && days%365 < 7 {
		return fmt.Sprintf("%s for %d y", label, days/365)
	}
	return fmt.Sprintf("%s for %d d", label, days)
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
