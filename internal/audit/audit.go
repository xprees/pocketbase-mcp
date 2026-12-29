// Package audit remembers who called what. It keeps no inputs, results or error
// texts, because those can hold private data.
package audit

import (
	"fmt"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/xprees/pocketbase-mcp/internal/auth"
	"github.com/xprees/pocketbase-mcp/internal/migrations"
)

const (
	flushEvery = 2 * time.Second
	flushAt    = 200   // entries
	maxWaiting = 10000 // entries, if the database cannot be written
)

// Entry is one call.
type Entry struct {
	Caller     *auth.Caller
	Kind       string // tool or resource
	Name       string
	Collection string // only for record tools
	Record     string
	Outcome    string
	Start      time.Time
}

// Log writes entries in groups, so that calls do not wait for the database.
type Log struct {
	app  core.App
	full chan struct{}

	mu      sync.Mutex
	waiting []dbx.Params

	writing sync.Mutex // keeps Flush from returning before another one is done
}

// New starts the log. Entries older than days are removed.
func New(app core.App, days int) (*Log, error) {
	l := &Log{app: app, full: make(chan struct{}, 1)}
	err := app.Cron().Add("__mcpAuditCleanup__", "23 * * * *", func() {
		before := types.NowDateTime().Add(-time.Duration(days) * 24 * time.Hour)
		_, err := app.DB().Delete(migrations.Audit, dbx.NewExp("created < {:before}", dbx.Params{"before": before})).Execute()
		if err != nil {
			app.Logger().Error("Could not remove old MCP audit entries", "error", err)
		}
	})
	if err != nil {
		return nil, err
	}
	stop := make(chan struct{})
	var once sync.Once
	app.OnTerminate().BindFunc(func(e *core.TerminateEvent) error {
		once.Do(func() { close(stop) })
		l.Flush()
		return e.Next()
	})
	go func() {
		tick := time.NewTicker(flushEvery)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
			case <-l.full:
			}
			l.Flush()
		}
	}()
	return l, nil
}

// Add never blocks on the database.
func (l *Log) Add(e Entry) {
	now := time.Now()
	created, _ := types.ParseDateTime(e.Start)
	row := dbx.Params{
		"id": core.GenerateDefaultRandomId(), "created": created, "updated": created,
		"profile": e.Caller.Profile, "collectionRef": e.Caller.Account.Collection().Id, "recordRef": e.Caller.Account.Id,
		"connection": e.Caller.Connection, "app": short(e.Caller.App),
		"kind": e.Kind, "name": short(e.Name), "collection": e.Collection, "record": short(e.Record),
		"outcome": e.Outcome, "duration": now.Sub(e.Start).Milliseconds(),
	}
	l.mu.Lock()
	l.waiting = append(l.waiting, row)
	n := len(l.waiting)
	l.mu.Unlock()
	if n >= flushAt {
		select {
		case l.full <- struct{}{}:
		default:
		}
	}
}

// Flush writes what is waiting.
func (l *Log) Flush() {
	l.writing.Lock()
	defer l.writing.Unlock()
	l.mu.Lock()
	rows := l.waiting
	l.waiting = nil
	l.mu.Unlock()
	if len(rows) == 0 {
		return
	}
	err := l.app.RunInTransaction(func(tx core.App) error {
		for _, row := range rows {
			if _, err := tx.DB().Insert(migrations.Audit, row).Execute(); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		return
	}
	l.app.Logger().Error("Could not write MCP audit entries. Trying again", "count", len(rows), "error", err)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.waiting = append(rows, l.waiting...)
	if lost := len(l.waiting) - maxWaiting; lost > 0 {
		l.waiting = l.waiting[lost:]
		l.app.Logger().Error(fmt.Sprintf("%d MCP audit entries are lost", lost))
	}
}

// short limits text that comes from the client.
func short(s string) string {
	if r := []rune(s); len(r) > 200 {
		return string(r[:200])
	}
	return s
}
