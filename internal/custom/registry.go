// Package custom holds the tools, jobs and resources that a project defines in
// JS hooks, in Go or in mcp.yaml. Defining one does not expose it: a profile has
// to list it.
package custom

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"
	"github.com/google/jsonschema-go/jsonschema"

	"github.com/xprees/pocketbase-mcp/internal/dispatch"
)

type Kind string

const (
	KindTool     Kind = "tool"
	KindJob      Kind = "job"
	KindResource Kind = "resource"
)

const (
	pathPrefix = "/api/mcp/internal/"
	jobStatus  = "get_job_status"

	defaultTimeout    = 30 * time.Second
	maxTimeout        = 2 * time.Minute
	defaultJobTimeout = time.Hour
	maxJobTimeout     = 24 * time.Hour
)

// The same patterns are in mcp.schema.json.
var (
	namePattern  = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	scopePattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]*:[a-z][a-z0-9_]*$`)
)

// Def is a tool, job or resource defined in code.
type Def struct {
	Kind        Kind
	Name        string
	Description string
	Scope       string
	Input       map[string]any // JSON Schema. For a resource: of its parameters
	ReadOnly    bool
	Destructive bool
	Timeout     time.Duration

	// Only for resources.
	URI          string // with parameters as {name}
	MIMEType     string
	CacheSeconds int
	CacheScope   string
	AsTool       bool

	// Handler is an internal route. It is nil for JS, which adds its own.
	Handler func(*core.RequestEvent) error

	address *address
}

func (d *Def) path() string { return pathPrefix + d.Name }

// Registry has everything that is defined in code.
type Registry struct {
	mu   sync.Mutex
	defs map[string]*Def
}

func NewRegistry() *Registry { return &Registry{defs: map[string]*Def{}} }

func (r *Registry) get(name string) *Def {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.defs[name]
}

// Add checks the definition and fills in its defaults.
func (r *Registry) Add(d *Def) error {
	if err := d.check(); err != nil {
		return fmt.Errorf("%s %q: %w", d.Kind, d.Name, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if other, ok := r.defs[d.Name]; ok {
		return fmt.Errorf("%s %q: a %s with this name already exists", d.Kind, d.Name, other.Kind)
	}
	r.defs[d.Name] = d
	return nil
}

func (d *Def) check() error {
	switch {
	case !namePattern.MatchString(d.Name):
		return errors.New("the name must have only a-z, 0-9 and _, and start with a letter")
	case d.Name == jobStatus:
		return errors.New("this name is taken by a built-in tool")
	case strings.TrimSpace(d.Description) == "":
		return errors.New("the description is missing")
	case !scopePattern.MatchString(d.Scope):
		return errors.New(`the scope must look like "posts:write"`)
	case d.ReadOnly && d.Destructive:
		return errors.New("it cannot be both read-only and destructive")
	}
	limit := maxTimeout
	fallback := defaultTimeout
	if d.Kind == KindJob {
		limit, fallback = maxJobTimeout, defaultJobTimeout
	}
	if d.Timeout == 0 {
		d.Timeout = fallback
	}
	if d.Timeout < 0 || d.Timeout > limit {
		return fmt.Errorf("the timeout must be between 1 second and %s", limit)
	}
	var err error
	if d.Input, err = checkInput(d.Input); err != nil {
		return err
	}
	if d.Kind != KindResource {
		return nil
	}
	if d.CacheSeconds < 0 {
		return errors.New("cacheSeconds must not be negative")
	}
	if d.CacheScope == "" {
		d.CacheScope = "private"
	}
	if d.CacheScope != "private" && d.CacheScope != "public" {
		return errors.New(`cacheScope must be "private" or "public"`)
	}
	if d.MIMEType == "" {
		d.MIMEType = "application/json"
	}
	d.address, err = parseAddress(d.URI, d.Input)
	return err
}

// checkInput makes sure that the schema describes an object and is valid.
// Unless it says otherwise, unknown properties are refused.
func checkInput(in map[string]any) (map[string]any, error) {
	out := maps.Clone(in)
	if out == nil {
		out = map[string]any{}
	}
	if len(out) == 0 {
		out["type"] = "object"
	}
	if out["type"] != "object" {
		return nil, errors.New(`input: the type must be "object"`)
	}
	if _, ok := out["properties"]; !ok {
		out["properties"] = map[string]any{}
	}
	if _, ok := out["additionalProperties"]; !ok {
		out["additionalProperties"] = false
	}
	// Through JSON, so that later code sees only JSON types.
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("input: %w", err)
	}
	s := &jsonschema.Schema{}
	if err := json.Unmarshal(raw, s); err != nil {
		return nil, fmt.Errorf("input: %w", err)
	}
	if _, err := s.Resolve(nil); err != nil {
		return nil, fmt.Errorf("input: %w", err)
	}
	out = map[string]any{}
	return out, json.Unmarshal(raw, &out)
}

func properties(input map[string]any) map[string]any {
	props, _ := input["properties"].(map[string]any)
	return props
}

func isRequired(input map[string]any, name string) bool {
	required, _ := input["required"].([]any)
	return slices.Contains(required, any(name))
}

// guard refuses every request that does not come from the MCP server.
func guard(e *core.RequestEvent) error {
	if dispatch.FromContext(e.Request.Context()) == nil {
		return e.NotFoundError("", nil)
	}
	return e.Next()
}

// Mount adds the routes of the handlers written in Go.
func (r *Registry) Mount(rt *router.Router[*core.RequestEvent]) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, d := range r.defs {
		if d.Handler != nil {
			rt.Route(http.MethodPost, d.path(), d.Handler).BindFunc(guard)
		}
	}
}
