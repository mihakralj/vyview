package containers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// DefaultStatePath is the snapshot vyview-podman writes and vyview-probe reads.
// Only vyview-podman opens the Podman API socket; the probe reads this file.
const DefaultStatePath = "/run/vyview-podman/state.json"

// DefaultExportInterval is how often vyview-podman refreshes the snapshot.
const DefaultExportInterval = 10 * time.Second

// MaxStateAge is how old a snapshot may be before readers treat Podman as unavailable.
const MaxStateAge = 30 * time.Second

// WriteState atomically replaces path with snap (mode 0640), so readers never
// see a partial file.
func WriteState(path string, snap Snapshot) error {
	data, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".state-*.json")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0o640); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// ReadState returns the snapshot at path. A missing, unreadable, malformed,
// stale or future-dated snapshot is reported as ErrUnavailable, never as an
// empty container list.
func ReadState(path string, now time.Time) (Snapshot, error) {
	f, err := os.Open(path) //nolint:gosec // G304: vyview-podman state.json path from CLI flag
	if err != nil {
		return Snapshot{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxBody))
	if err != nil {
		return Snapshot{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	var snap Snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return Snapshot{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if age := now.Sub(snap.CollectedAt); age > MaxStateAge || age < -MaxStateAge {
		return Snapshot{}, fmt.Errorf("%w: snapshot age %s", ErrUnavailable, age.Round(time.Second))
	}
	return snap, nil
}

// Export collects from src every interval and writes the snapshot to path
// until ctx is canceled. When Podman does not answer, the snapshot is removed
// so readers report it unavailable at once instead of serving old state.
func Export(ctx context.Context, src *Source, path string, interval time.Duration, logf func(string, ...any)) error {
	if interval <= 0 {
		interval = DefaultExportInterval
	}
	failing := false
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		cctx, cancel := context.WithTimeout(ctx, interval)
		snap, err := src.Collect(cctx)
		cancel()
		switch {
		case ctx.Err() != nil:
			return nil
		case err != nil:
			if rmErr := os.Remove(path); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				logf("vyview-podman: remove %s: %v", path, rmErr)
			}
			if !failing {
				logf("vyview-podman: %v", err)
			}
			failing = true
		default:
			if err := WriteState(path, snap); err != nil {
				logf("vyview-podman: write %s: %v", path, err)
			} else if failing {
				logf("vyview-podman: Podman answering again")
				failing = false
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}
