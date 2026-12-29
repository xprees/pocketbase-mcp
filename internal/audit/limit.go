package audit

import (
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// Limiter limits the calls of each connection. It forgets them on a restart.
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

func NewLimiter(perMinute int) *Limiter {
	return &Limiter{perMinute: perMinute, seen: map[string]*bucket{}}
}

// Allow reports whether the connection may make a call now, and if not, whether
// this is the first refusal within a minute. Only that one is worth logging.
func (l *Limiter) Allow(connection string, now time.Time) (ok, first bool) {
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
	b := l.seen[connection]
	if b == nil {
		b = &bucket{Limiter: rate.NewLimiter(rate.Limit(float64(l.perMinute)/60), l.perMinute)}
		l.seen[connection] = b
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
