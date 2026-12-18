// Package release identifies the running vyview build and checks the
// published release feed for a newer version.
package release

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/mod/semver"
)

// Version is the running build. Release builds set it at link time with
// -ldflags "-X github.com/mihakralj/vyview/internal/release.Version=v0.1.7".
var Version = "dev"

const (
	Repository = "https://github.com/mihakralj/vyview"
	// DefaultFeedURL resolves to version.json of the newest non-prerelease.
	DefaultFeedURL = Repository + "/releases/latest/download/version.json"

	maxFeedBytes = 64 << 10
)

// Status is the result of the most recent update check.
type Status struct {
	Current   string    // running build
	Latest    string    // newest published release; empty until a check succeeds
	URL       string    // release page of Latest
	Published time.Time // feed timestamp of Latest, zero if absent
	Available bool      // Latest has higher precedence than Current
	CheckedAt time.Time // last successful check
	Err       string    // last failure, cleared by the next success
}

// Entry is one element of version.json. The array shape and the version, url
// and timestamp fields follow the VyOS update-check feed.
type Entry struct {
	Version   string `json:"version"`
	URL       string `json:"url"`
	Timestamp string `json:"timestamp"`
}

// canonical accepts only the release tag form vMAJOR.MINOR.PATCH[-PRE][+BUILD].
func canonical(v string) string {
	if !semver.IsValid(v) || semver.Canonical(v) != strings.TrimSuffix(v, semver.Build(v)) {
		return ""
	}
	return v
}

// Newer reports whether latest has higher SemVer precedence than current.
// Build metadata is ignored, so v0.1.6+tree.abc is not older than v0.1.6.
// Versions that do not parse, such as "dev", are never compared.
func Newer(latest, current string) bool {
	l, c := canonical(latest), canonical(current)
	return l != "" && c != "" && semver.Compare(l, c) > 0
}

// ReleaseURL returns the release page of a published tag, or "" for builds
// that are not tags (dev, or versions with build metadata).
func ReleaseURL(v string) string {
	if v == "" || semver.Canonical(v) != v {
		return ""
	}
	return Repository + "/releases/tag/" + v
}

// Checker periodically fetches the release feed. Its zero schedule fields use
// the defaults: first check after 15 s, then every 12 h like VyOS, with
// failures retried after 1 min doubling to at most 1 h.
type Checker struct {
	FirstDelay time.Duration
	Interval   time.Duration
	MaxRetry   time.Duration

	feed    *url.URL
	current string
	client  *http.Client

	mu     sync.RWMutex
	status Status
}

func allowed(u *url.URL) bool {
	if u.Host == "" || u.Hostname() == "" {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		host := u.Hostname()
		if host == "localhost" {
			return true
		}
		ip := net.ParseIP(host)
		return ip != nil && ip.IsLoopback()
	}
	return false
}

// NewChecker validates feedURL, which must be https (http only on loopback).
func NewChecker(feedURL, current string) (*Checker, error) {
	u, err := url.Parse(feedURL)
	if err != nil || !allowed(u) {
		return nil, fmt.Errorf("update feed %q must be an https URL", feedURL)
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	client := &http.Client{
		Timeout: 20 * time.Second,
		Transport: &http.Transport{
			Proxy:                  http.ProxyFromEnvironment,
			DialContext:            dialer.DialContext,
			TLSHandshakeTimeout:    5 * time.Second,
			ResponseHeaderTimeout:  10 * time.Second,
			DisableKeepAlives:      true,
			MaxResponseHeaderBytes: 32 << 10,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if !allowed(req.URL) {
				return fmt.Errorf("refusing redirect to %s", req.URL.Redacted())
			}
			return nil
		},
	}
	return &Checker{feed: u, current: current, client: client, status: Status{Current: current}}, nil
}

// Status returns a copy of the latest result.
func (c *Checker) Status() Status {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.status
}

// Check fetches the feed once. On failure the last good result is kept and
// Err records why.
func (c *Checker) Check(ctx context.Context) error {
	entry, published, err := c.fetch(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.status.Err = err.Error()
		return err
	}
	c.status = Status{
		Current:   c.current,
		Latest:    entry.Version,
		URL:       entry.URL,
		Published: published,
		Available: Newer(entry.Version, c.current),
		CheckedAt: time.Now().UTC(),
	}
	return nil
}

func (c *Checker) fetch(ctx context.Context) (Entry, time.Time, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.feed.String(), nil)
	if err != nil {
		return Entry{}, time.Time{}, err
	}
	req.Header.Set("User-Agent", "vyview/"+c.current)
	req.Header.Set("Accept", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return Entry{}, time.Time{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return Entry{}, time.Time{}, fmt.Errorf("update feed: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFeedBytes+1))
	if err != nil {
		return Entry{}, time.Time{}, err
	}
	if len(body) > maxFeedBytes {
		return Entry{}, time.Time{}, fmt.Errorf("update feed exceeds %d bytes", maxFeedBytes)
	}
	var entries []Entry
	if err := json.Unmarshal(body, &entries); err != nil {
		return Entry{}, time.Time{}, fmt.Errorf("update feed: %w", err)
	}
	if len(entries) == 0 {
		return Entry{}, time.Time{}, errors.New("update feed lists no release")
	}
	e := entries[0]
	if canonical(e.Version) == "" {
		return Entry{}, time.Time{}, fmt.Errorf("update feed version %q is not SemVer", e.Version)
	}
	if u, err := url.Parse(e.URL); err != nil || u.Scheme != "https" || u.Host == "" {
		return Entry{}, time.Time{}, fmt.Errorf("update feed url %q is not https", e.URL)
	}
	published, _ := time.Parse(time.RFC3339, e.Timestamp)
	return e, published.UTC(), nil
}

func (c *Checker) nextDelay(err error, failures int) time.Duration {
	if err == nil {
		return orDefault(c.Interval, 12*time.Hour)
	}
	limit := orDefault(c.MaxRetry, time.Hour)
	d := time.Minute
	for i := 1; i < failures && d < limit; i++ {
		d *= 2
	}
	return min(d, limit)
}

func orDefault(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// Run checks the feed until ctx ends, logging only changes in the outcome.
func (c *Checker) Run(ctx context.Context) {
	timer := time.NewTimer(orDefault(c.FirstDelay, 15*time.Second))
	defer timer.Stop()
	failures, lastLog := 0, ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		err := c.Check(ctx)
		if ctx.Err() != nil {
			return
		}
		msg := ""
		if err != nil {
			failures++
			msg = "update check failed: " + err.Error()
		} else {
			failures = 0
			s := c.Status()
			if s.Available {
				msg = fmt.Sprintf("update available: vyview %s (running %s) %s", s.Latest, s.Current, s.URL)
			} else {
				msg = fmt.Sprintf("update check: latest release %s, running %s", s.Latest, s.Current)
			}
		}
		if msg != lastLog {
			log.Print(msg)
			lastLog = msg
		}
		timer.Reset(c.nextDelay(err, failures))
	}
}
