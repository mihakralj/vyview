package live

import (
	"context"
	"time"
)

const negativeCacheTTL = 3 * time.Second

// cachedFetch deduplicates concurrent refreshes via singleflight, avoids holding
// p.cacheMu across I/O, and applies a short negative-cache TTL when a probe or
// collector is unavailable so failing requests never cause a thundering herd.
func cachedFetch[T any](
	p *Provider,
	key string,
	ttl time.Duration,
	slot *T,
	at *time.Time,
	okFlag *bool,
	fetch func(context.Context) (T, error),
	ctx context.Context,
) (T, bool) {
	p.cacheMu.Lock()
	if !at.IsZero() {
		age := time.Since(*at)
		if (*okFlag && age < ttl) || (!*okFlag && age < negativeCacheTTL) {
			val, ok := *slot, *okFlag
			p.cacheMu.Unlock()
			return val, ok
		}
	}
	p.cacheMu.Unlock()

	type result struct {
		val T
		ok  bool
	}
	v, _, _ := p.sfGroup.Do(key, func() (any, error) {
		val, err := fetch(context.WithoutCancel(ctx))
		now := time.Now()
		p.cacheMu.Lock()
		*at = now
		if err != nil {
			var zero T
			*slot = zero
			*okFlag = false
			p.cacheMu.Unlock()
			return result{}, nil //nolint:nilerr // availability signalled via ok=false in cached result
		}
		*slot = val
		*okFlag = true
		p.cacheMu.Unlock()
		return result{val: val, ok: true}, nil
	})
	res := v.(result)
	return res.val, res.ok
}
