package custom

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/xprees/pocketbase-mcp/internal/auth"
	"github.com/xprees/pocketbase-mcp/internal/config"
	"github.com/xprees/pocketbase-mcp/internal/dispatch"
	"github.com/xprees/pocketbase-mcp/internal/records"
	"github.com/xprees/pocketbase-mcp/internal/tool"
)

// Resolve compares the profiles with what is defined in code, and tells the
// config which scopes they have. It does not need the database.
func (r *Registry) Resolve(cfg *config.Config) error {
	for _, p := range cfg.Sorted() {
		at := "profiles." + p.Name
		names := map[string]string{jobStatus: "a built-in tool"}
		for col, rules := range p.Collections {
			for _, op := range rules.Operations {
				names[string(op)+"_"+col] = fmt.Sprintf("a tool of the collection %q", col)
			}
		}
		addresses := map[string]bool{}
		// take checks one entry and returns its definition, if it has one in code.
		take := func(at, name, scope string, inCode bool, kinds ...Kind) (*Def, error) {
			if other, ok := names[name]; ok {
				return nil, fmt.Errorf("%s: the name is already used by %s", at, other)
			}
			names[name] = "another entry"
			d := r.get(name)
			switch {
			case inCode && d == nil:
				return nil, fmt.Errorf("%s: no hook file or Go code defines it", at)
			case inCode && !slices.Contains(kinds, d.Kind):
				return nil, fmt.Errorf("%s: it is a %s, so it belongs in the other list", at, d.Kind)
			case !inCode && d != nil:
				return nil, fmt.Errorf("%s: a %s in the code has this name too", at, d.Kind)
			}
			if d != nil {
				scope = d.Scope
			}
			p.CustomScopes = append(p.CustomScopes, scope)
			return d, nil
		}
		for _, t := range p.Tools {
			at := at + ".tools." + t.Name
			if _, err := take(at, t.Name, t.Scope, t.InCode(), KindTool, KindJob); err != nil {
				return err
			}
			if t.ReadOnly && t.Destructive {
				return fmt.Errorf("%s: it cannot be both readOnly and destructive", at)
			}
			input, err := checkInput(t.Input)
			if err != nil {
				return fmt.Errorf("%s.%w", at, err)
			}
			if t.Route != "" {
				if _, err := parseRoute(t.Route, input); err != nil {
					return fmt.Errorf("%s.route: %w", at, err)
				}
			}
		}
		for _, res := range p.Resources {
			at := at + ".resources." + res.Name
			d, err := take(at, res.Name, res.Scope, res.InCode(), KindResource)
			if err != nil {
				return err
			}
			uri := viewURI(res.View)
			if d != nil {
				uri = d.URI
			}
			if addresses[uri] {
				return fmt.Errorf("%s: another resource already has the address %s", at, uri)
			}
			addresses[uri] = true
		}
	}
	return nil
}

func viewURI(view string) string { return "pb://views/" + view }

// CheckRoutes makes sure that the routes and cron jobs in the config exist. Run
// it when every hook has added its own.
func CheckRoutes(e *core.ServeEvent, cfg *config.Config) error {
	for _, p := range cfg.Sorted() {
		for _, t := range p.Tools {
			at := "profiles." + p.Name + ".tools." + t.Name
			if method, path, ok := strings.Cut(t.Route, " "); ok && !e.Router.HasRoute(method, path) {
				return fmt.Errorf("%s.route: no route %q exists. Write it exactly as in routerAdd", at, t.Route)
			}
			if t.Cron != "" && cronJob(e.App, t.Cron) == nil {
				return fmt.Errorf("%s.cron: no cron job %q exists", at, t.Cron)
			}
		}
	}
	return nil
}

// Set has the custom tools and resources of one profile.
type Set struct {
	app        core.App
	dispatcher *dispatch.Dispatcher
	jobs       *Jobs
	crons      *Crons
	tools      []tool.Tool
	resources  []tool.Resource
	jobDefs    []*Def
}

// New builds the set. The config must have passed Resolve and Check.
func New(app core.App, d *dispatch.Dispatcher, r *Registry, jobs *Jobs, crons *Crons, p *config.Profile) (*Set, error) {
	s := &Set{app: app, dispatcher: d, jobs: jobs, crons: crons}
	for _, t := range p.Tools {
		if t.InCode() {
			def := r.get(t.Name)
			if def.Kind == KindJob {
				s.jobDefs = append(s.jobDefs, def)
			}
			s.tools = append(s.tools, s.codeTool(def))
			continue
		}
		input, err := checkInput(t.Input)
		if err != nil {
			return nil, err
		}
		out := tool.Tool{Name: t.Name, Description: t.Description, Scope: t.Scope, Input: input, Annotations: annotations(t.ReadOnly, t.Destructive)}
		if t.Cron != "" {
			out.Call = func(ctx context.Context, c tool.Call) (any, error) {
				// Through the router, so that PocketBase's own limits apply, such as
				// the addresses that superusers may use.
				raw, err := send(ctx, d, dispatch.Request{
					Account: c.Caller.Account, Origin: c.HTTP, Method: http.MethodPost, Path: cronPath,
					Body: map[string]any{"id": t.Cron}, Internal: &dispatch.Internal{},
				})
				if err != nil {
					return nil, err
				}
				return answer(raw), nil
			}
		} else {
			r, err := parseRoute(t.Route, input)
			if err != nil {
				return nil, err
			}
			out.Call = s.routeTool(t, input, r)
		}
		s.tools = append(s.tools, out)
	}
	for _, entry := range p.Resources {
		res, asTool, err := s.resource(r, p, entry)
		if err != nil {
			return nil, err
		}
		s.resources = append(s.resources, res)
		if asTool {
			s.tools = append(s.tools, tool.Tool{
				Name: res.Name, Description: res.Description, Scope: res.Scope, Input: res.Input,
				Annotations: annotations(true, false), Call: res.Read,
			})
		}
	}
	return s, nil
}

func (s *Set) resource(r *Registry, p *config.Profile, entry *config.Resource) (tool.Resource, bool, error) {
	if entry.InCode() {
		d := r.get(entry.Name)
		return tool.Resource{
			Name: d.Name, Description: d.Description, Scope: d.Scope, URI: d.URI, MIMEType: d.MIMEType, Input: d.Input,
			Template: len(d.address.names) > 0, Params: d.address.params,
			CacheSeconds: d.CacheSeconds, CacheScope: d.CacheScope, Read: s.codeTool(d).Call,
		}, d.AsTool, nil
	}
	maxRows, scope := entry.MaxRows, entry.CacheScope
	if maxRows == 0 {
		maxRows = 200
	}
	if scope == "" {
		scope = "private"
	}
	read, err := records.NewView(s.app, s.dispatcher, p, entry.View, maxRows)
	if err != nil {
		return tool.Resource{}, false, err
	}
	input, err := checkInput(nil)
	return tool.Resource{
		Name: entry.Name, Description: entry.Description, Scope: entry.Scope, URI: viewURI(entry.View), MIMEType: "application/json",
		Input: input, Params: func(string) (map[string]any, bool) { return map[string]any{}, true },
		CacheSeconds: entry.CacheSeconds, CacheScope: scope, Read: read,
	}, entry.AsTool == nil || *entry.AsTool, err
}

func annotations(readOnly, destructive bool) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{ReadOnlyHint: readOnly, DestructiveHint: &destructive}
}

func timeout(t *config.Tool) time.Duration {
	if t.TimeoutSeconds == 0 {
		return defaultTimeout
	}
	return time.Duration(t.TimeoutSeconds) * time.Second
}

func (s *Set) codeTool(d *Def) tool.Tool {
	t := tool.Tool{Name: d.Name, Description: d.Description, Scope: d.Scope, Input: d.Input, Annotations: annotations(d.ReadOnly, d.Destructive)}
	if d.Kind == KindJob {
		t.Description += fmt.Sprintf(" Runs in the background: this returns a job ID for %s.", jobStatus)
		t.Call = func(_ context.Context, c tool.Call) (any, error) { return s.jobs.start(d, c) }
		return t
	}
	t.Call = func(ctx context.Context, c tool.Call) (any, error) {
		raw, err := callInternal(ctx, s.dispatcher, d, c, nil)
		if err != nil {
			return nil, err
		}
		return answer(raw), nil
	}
	return t
}

// Resources returns the resources that the caller may read.
func (s *Set) Resources(c *auth.Caller) []tool.Resource {
	return slices.DeleteFunc(slices.Clone(s.resources), func(r tool.Resource) bool { return !c.Has(r.Scope) })
}

// HasResources reports whether the profile has any, whoever calls.
func (s *Set) HasResources() bool { return len(s.resources) > 0 }

// Tools returns the tools that the caller may use.
func (s *Set) Tools(c *auth.Caller) []tool.Tool {
	tools := slices.DeleteFunc(slices.Clone(s.tools), func(t tool.Tool) bool { return !c.Has(t.Scope) })
	var jobs []string
	for _, d := range s.jobDefs {
		if c.Has(d.Scope) {
			jobs = append(jobs, d.Name)
		}
	}
	if len(jobs) == 0 {
		return tools
	}
	return append(tools, tool.Tool{
		Name:        jobStatus,
		Description: "Get the progress, result or error of a job that you started. Jobs are kept for 7 days.",
		Input: map[string]any{
			"type": "object", "additionalProperties": false, "required": []string{"id"},
			"properties": map[string]any{"id": map[string]any{"type": "string", "description": "Job ID", "minLength": 1, "maxLength": 100}},
		},
		Annotations: annotations(true, false),
		Call:        func(_ context.Context, c tool.Call) (any, error) { return s.jobs.status(c, jobs) },
	})
}

func callInternal(ctx context.Context, d *dispatch.Dispatcher, def *Def, c tool.Call, job *Job) ([]byte, error) {
	in := &dispatch.Internal{}
	if job != nil {
		in.Job = job
	}
	return send(ctx, d, dispatch.Request{
		Account: c.Caller.Account, Origin: c.HTTP, Method: http.MethodPost, Path: def.path(), Body: c.Input,
		Timeout: def.Timeout, Internal: in,
	})
}

// send calls a handler of the project and turns what goes wrong into something
// that the client may read.
func send(ctx context.Context, d *dispatch.Dispatcher, in dispatch.Request) ([]byte, error) {
	// A client that disconnects must not stop a handler halfway.
	status, raw, err := d.Do(context.WithoutCancel(ctx), in)
	switch {
	case errors.Is(err, dispatch.ErrTooLarge):
		return nil, tool.Error("The result is too large.")
	case errors.Is(err, context.DeadlineExceeded):
		return nil, tool.Error("This took too long and was stopped. Part of it may be done, so check before you try again.")
	case err != nil:
		return nil, err
	case status == http.StatusTooManyRequests:
		return nil, tool.Error("Too many requests. Wait a moment and try again.")
	case status >= 200 && status < 300:
		if !utf8.Valid(raw) {
			return nil, tool.Error("The result is not text.")
		}
		return raw, nil
	}
	message := dispatch.Message(raw, func(string) bool { return true })
	if status < 400 || status >= 500 || message == "" {
		return nil, fmt.Errorf("%s %s answered %d: %s", in.Method, in.Path, status, message)
	}
	return nil, tool.Error(message)
}

// answer keeps JSON as it is. Anything else is text.
func answer(raw []byte) any {
	switch {
	case len(raw) == 0:
		return map[string]any{"ok": true}
	case json.Valid(raw):
		return json.RawMessage(raw)
	}
	return string(raw)
}

const cronPath = "/api/mcp/cron"

// Crons starts cron jobs on request.
type Crons struct {
	app     core.App
	mu      sync.Mutex
	running map[string]bool
}

func NewCrons(app core.App) *Crons { return &Crons{app: app, running: map[string]bool{}} }

func cronJob(app core.App, id string) func() {
	for _, job := range app.Cron().Jobs() {
		if job.Id() == id {
			return job.Run
		}
	}
	return nil
}

// Mount adds the internal route that starts a cron job.
func (c *Crons) Mount(r *router.Router[*core.RequestEvent]) {
	r.POST(cronPath, func(e *core.RequestEvent) error {
		var body struct {
			ID string `json:"id"`
		}
		if err := e.BindBody(&body); err != nil {
			return e.BadRequestError("", err)
		}
		out, err := c.start(body.ID)
		if err != nil {
			return e.BadRequestError(err.Error(), nil)
		}
		return e.JSON(http.StatusOK, out)
	}).BindFunc(guard)
}

func (c *Crons) start(id string) (any, error) {
	run := cronJob(c.app, id)
	if run == nil {
		return nil, tool.Error("This job does not exist any more.")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running[id] {
		return nil, tool.Error("This job is already running. Try again when it has ended.")
	}
	c.running[id] = true
	go func() {
		defer func() {
			if v := recover(); v != nil {
				c.app.Logger().Error("A cron job started through MCP panicked", "job", id, "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			}
			c.mu.Lock()
			defer c.mu.Unlock()
			delete(c.running, id)
		}()
		run()
	}()
	return map[string]any{"started": true}, nil
}
