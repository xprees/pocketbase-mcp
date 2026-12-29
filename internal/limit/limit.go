// Package limit counts requests in memory, so that nobody can flood the server.
package limit

import (
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// Limiter limits the requests of each key, such as a connection or an address.
// It forgets them on a restart.
type Limiter struct {
	perMinute int

	mu    sync.Mutex
	seen  map[string]*bucket
	sweep time.Time
}

type bucket struct {
	*rate.Limiter
	last     time.Time
	reported time.Time
}

func New(perMinute int) *Limiter {
	return &Limiter{perMinute: perMinute, seen: map[string]*bucket{}}
}

// Allow reports whether the key may make a request now, and if not, whether
// this is the first refusal within a minute. Only that one is worth logging.
func (l *Limiter) Allow(key string, now time.Time) (ok, first bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.sweep) > time.Minute {
		l.sweep = now
		for id, b := range l.seen {
			// Its allowance is full again, so nothing is lost.
			if now.Sub(b.last) > time.Minute {
				delete(l.seen, id)
			}
		}
	}
	b := l.seen[key]
	if b == nil {
		b = &bucket{Limiter: rate.NewLimiter(rate.Limit(float64(l.perMinute)/60), l.perMinute)}
		l.seen[key] = b
	}
	b.last = now
	if b.AllowN(now, 1) {
		return true, false
	}
	first = now.Sub(b.reported) > time.Minute
	if first {
		b.reported = now
	}
	return false, first
}
