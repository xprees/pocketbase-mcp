package pbmcp

import (
	"context"
	"net/http"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/xprees/pocketbase-mcp/internal/custom"
	"github.com/xprees/pocketbase-mcp/internal/dispatch"
)

// Handler does the work of a tool, job or resource. The result is sent as JSON.
//
// A client sees the message of an error from PocketBase's apis package, such as
// apis.NewBadRequestError. Of any other error it learns only that the call
// failed.
type Handler func(c *Call) (any, error)

// Call is one use of a tool, job or resource. Its input has been validated.
type Call struct {
	// Context ends when the time is up. Pass it on to slow work.
	Context context.Context
	// App skips API rules, so check access yourself, for example with
	// App.CanAccessRecord(record, c.RequestInfo, rule).
	App core.App
	// Auth is the account that connected the client.
	Auth        *core.Record
	RequestInfo *core.RequestInfo
	Input       map[string]any

	job *custom.Job
}

// String returns a text input, or "" if there is none.
func (c *Call) String(name string) string {
	s, _ := c.Input[name].(string)
	return s
}

// Progress reports how far a job is, from 0 to 100. In a tool or resource it
// does nothing.
func (c *Call) Progress(percent float64, message string) {
	if c.job != nil {
		c.job.Progress(percent, message)
	}
}

// Tool is an action with a quick result.
type Tool struct {
	Name        string // a-z, 0-9 and _
	Description string
	Scope       string // such as "posts:write"
	// Input is a JSON Schema of type "object". Unknown properties are refused
	// unless it sets additionalProperties.
	Input map[string]any
	// ReadOnly and Destructive are hints for the client, not protection.
	ReadOnly    bool
	Destructive bool
	Timeout     time.Duration // default 30 seconds, at most 2 minutes
	Handler     Handler
}

// Job is slow work. Its tool returns an ID at once, and get_job_status the
// progress and result. The same job does not run twice at once. A restart ends
// it, so a second run must be safe.
type Job struct {
	Name        string
	Description string
	Scope       string
	Input       map[string]any
	Destructive bool
	Timeout     time.Duration // default 1 hour, at most 24 hours
	Handler     Handler
}

// Resource is a read-only value with an address. Its handler must not change
// anything.
type Resource struct {
	Name        string
	Description string
	Scope       string
	URI         string // such as "pb://stats/posts/{period}"
	// Params has a JSON Schema for each parameter in URI.
	Params       map[string]any
	MIMEType     string // default "application/json"
	CacheSeconds int
	// Public tells caches that every caller gets the same answer.
	Public  bool
	AsTool  bool          // also offer it as a read-only tool
	Timeout time.Duration // default 30 seconds, at most 2 minutes
	Handler Handler
}

// AddTool defines a tool. Profiles in mcp.yaml have to list it. Like the other
// Add methods it panics on a mistake, such as a name that is already used.
func (s *Server) AddTool(t Tool) {
	s.add(&custom.Def{
		Kind: custom.KindTool, Name: t.Name, Description: t.Description, Scope: t.Scope, Input: t.Input,
		ReadOnly: t.ReadOnly, Destructive: t.Destructive, Timeout: t.Timeout,
	}, t.Handler)
}

// AddJob defines a job. Profiles in mcp.yaml list it under tools.
func (s *Server) AddJob(j Job) {
	s.add(&custom.Def{
		Kind: custom.KindJob, Name: j.Name, Description: j.Description, Scope: j.Scope, Input: j.Input,
		Destructive: j.Destructive, Timeout: j.Timeout,
	}, j.Handler)
}

// AddResource defines a resource. Profiles in mcp.yaml have to list it.
func (s *Server) AddResource(r Resource) {
	d := &custom.Def{
		Kind: custom.KindResource, Name: r.Name, Description: r.Description, Scope: r.Scope, Input: custom.ParamsSchema(r.Params),
		Timeout: r.Timeout, URI: r.URI, MIMEType: r.MIMEType, CacheSeconds: r.CacheSeconds, AsTool: r.AsTool,
	}
	if r.Public {
		d.CacheScope = "public"
	}
	s.add(d, r.Handler)
}

func (s *Server) add(d *custom.Def, h Handler) {
	if h == nil {
		panic(string(d.Kind) + " " + d.Name + ": the handler is missing")
	}
	d.Handler = func(e *core.RequestEvent) error {
		info, err := e.RequestInfo()
		if err != nil {
			return err
		}
		c := &Call{Context: e.Request.Context(), App: e.App, Auth: e.Auth, RequestInfo: info, Input: info.Body}
		if in := dispatch.FromContext(c.Context); in != nil {
			c.job, _ = in.Job.(*custom.Job)
		}
		result, err := h(c)
		if err != nil {
			return err
		}
		if c.job != nil {
			result = map[string]any{"result": result}
		}
		return e.JSON(http.StatusOK, result)
	}
	if err := s.registry.Add(d); err != nil {
		panic(err)
	}
}
