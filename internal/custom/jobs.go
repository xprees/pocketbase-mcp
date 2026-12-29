package custom

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/xprees/pocketbase-mcp/internal/dispatch"
	"github.com/xprees/pocketbase-mcp/internal/migrations"
	"github.com/xprees/pocketbase-mcp/internal/tool"
)

const keepJobs = 7 * 24 * time.Hour

// Job is what the handler of a job gets.
type Job struct {
	Input map[string]any
	Auth  *core.Record

	mu       sync.Mutex
	progress int
	message  string
}

// Progress reports how far the job is, from 0 to 100. It only changes memory:
// a write to the database would wait forever inside a transaction of the job.
func (j *Job) Progress(percent float64, message string) {
	if math.IsNaN(percent) {
		percent = 0
	}
	if r := []rune(message); len(r) > 500 {
		message = string(r[:500])
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.progress, j.message = int(min(max(percent, 0), 100)), message
}

func (j *Job) state() (int, string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.progress, j.message
}

// Jobs runs jobs in the background and remembers how they ended.
type Jobs struct {
	app        core.App
	dispatcher *dispatch.Dispatcher

	mu      sync.Mutex
	names   map[string]bool // running now
	running map[string]*Job // by record ID
}

// NewJobs also ends the jobs that a restart cut off.
func NewJobs(app core.App, d *dispatch.Dispatcher) (*Jobs, error) {
	_, err := app.DB().Update(migrations.Jobs, dbx.Params{
		"state": migrations.JobFailed, "error": "The server restarted before the job ended.", "finished": types.NowDateTime(),
	}, dbx.HashExp{"state": migrations.JobRunning}).Execute()
	if err != nil {
		return nil, err
	}
	err = app.Cron().Add("__mcpJobsCleanup__", "17 * * * *", func() {
		before := types.NowDateTime().Add(-keepJobs)
		_, err := app.DB().Delete(migrations.Jobs, dbx.And(
			dbx.NewExp("finished != ''"), dbx.NewExp("finished < {:before}", dbx.Params{"before": before}),
		)).Execute()
		if err != nil {
			app.Logger().Error("Could not remove old MCP jobs", "error", err)
		}
	})
	return &Jobs{app: app, dispatcher: d, names: map[string]bool{}, running: map[string]*Job{}}, err
}

func (j *Jobs) start(d *Def, c tool.Call) (any, error) {
	j.mu.Lock()
	if j.names[d.Name] {
		j.mu.Unlock()
		return nil, tool.Error("This job is already running. Try again when it has ended.")
	}
	j.names[d.Name] = true
	j.mu.Unlock()

	started := false
	defer func() {
		if !started {
			j.mu.Lock()
			delete(j.names, d.Name)
			j.mu.Unlock()
		}
	}()

	col, err := j.app.FindCachedCollectionByNameOrId(migrations.Jobs)
	if err != nil {
		return nil, err
	}
	row := core.NewRecord(col)
	row.Load(map[string]any{
		"name": d.Name, "profile": c.Caller.Profile, "state": migrations.JobRunning,
		"collectionRef": c.Caller.Account.Collection().Id, "recordRef": c.Caller.Account.Id,
	})
	if err := j.app.Save(row); err != nil {
		return nil, err
	}
	job := &Job{Input: c.Input, Auth: c.Caller.Account}
	j.mu.Lock()
	j.running[row.Id] = job
	j.mu.Unlock()
	started = true

	// The request ends long before the job does.
	c.HTTP = c.HTTP.Clone(context.Background())
	go j.run(d, c, row, job)
	return map[string]any{"id": row.Id, "name": d.Name, "state": migrations.JobRunning}, nil
}

func (j *Jobs) run(d *Def, c tool.Call, row *core.Record, job *Job) {
	defer func() {
		if v := recover(); v != nil {
			j.app.Logger().Error("An MCP job panicked", "job", d.Name, "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
		}
		j.mu.Lock()
		defer j.mu.Unlock()
		delete(j.running, row.Id)
		delete(j.names, d.Name)
	}()

	result, err := j.call(d, c, job)
	progress, message := job.state()
	row.Set("progress", progress)
	row.Set("message", message)
	row.Set("finished", types.NowDateTime())
	if err != nil {
		text := "Internal error."
		var known tool.Error
		if errors.As(err, &known) {
			text = string(known)
		} else {
			j.app.Logger().Error("An MCP job failed", "job", d.Name, "id", row.Id, "error", err)
		}
		row.Set("state", migrations.JobFailed)
		row.Set("error", text)
	} else {
		row.Set("state", migrations.JobSucceeded)
		row.Set("result", result)
	}
	if err := j.app.Save(row); err != nil {
		j.app.Logger().Error("Could not save the end of an MCP job", "job", d.Name, "id", row.Id, "error", err)
	}
}

func (j *Jobs) call(d *Def, c tool.Call, job *Job) (types.JSONRaw, error) {
	raw, err := callInternal(j.app.Context(), j.dispatcher, d, c, job)
	if err != nil {
		return nil, err
	}
	var answer struct {
		Result types.JSONRaw `json:"result"`
	}
	err = json.Unmarshal(raw, &answer)
	return answer.Result, err
}

// status finds a job of the same account and profile. allowed are the jobs that
// the connection may use.
func (j *Jobs) status(c tool.Call, allowed []string) (any, error) {
	missing := tool.Error("There is no such job, or it is not yours.")
	id, _ := c.Input["id"].(string)
	// Before the database, so that a job which ends in between is not lost.
	j.mu.Lock()
	job := j.running[id]
	j.mu.Unlock()
	row, err := j.app.FindRecordById(migrations.Jobs, id)
	if err != nil {
		return nil, missing
	}
	if row.GetString("collectionRef") != c.Caller.Account.Collection().Id || row.GetString("recordRef") != c.Caller.Account.Id ||
		row.GetString("profile") != c.Caller.Profile || !slices.Contains(allowed, row.GetString("name")) {
		return nil, missing
	}
	state := row.GetString("state")
	out := map[string]any{"id": row.Id, "name": row.GetString("name"), "state": state, "started": row.GetString("created")}
	progress, message := row.GetInt("progress"), row.GetString("message")
	switch state {
	case migrations.JobRunning:
		if job != nil {
			progress, message = job.state()
		}
	case migrations.JobSucceeded:
		out["result"] = row.Get("result")
	case migrations.JobFailed:
		out["error"] = row.GetString("error")
	}
	if state != migrations.JobRunning {
		out["finished"] = row.GetString("finished")
	}
	out["progress"] = progress
	if message != "" {
		out["message"] = message
	}
	return out, nil
}
