// Package dispatch calls PocketBase's own API inside the process, as the
// caller. API rules, validation and request hooks therefore apply as usual,
// which app.Save would skip.
package dispatch

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sync/atomic"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
)

const (
	defaultTimeout = 30 * time.Second
	maxResponse    = 1 << 20
	tokenLifetime  = time.Minute
)

type (
	contextKey struct{}
	patternKey struct{}
)

// Internal marks a request to a route that only the MCP server may call. A
// request from outside cannot have it, because it lives in the Go context.
type Internal struct {
	Job any // the running job, if it is one
}

// FromContext returns nil for a request that came from outside.
func FromContext(ctx context.Context) *Internal {
	in, _ := ctx.Value(contextKey{}).(*Internal)
	return in
}

// ErrTooLarge means that the response passed the size limit.
var ErrTooLarge = errors.New("the response is too large")

// Dispatcher sends requests to the PocketBase router.
type Dispatcher struct {
	app     core.App
	handler atomic.Pointer[http.Handler]
}

func New(app core.App) *Dispatcher { return &Dispatcher{app: app} }

// SetHandler must be called once the router is built.
func (d *Dispatcher) SetHandler(h http.Handler) { d.handler.Store(&h) }

// Middleware must be bound to the whole router. For our own requests it hides the
// token from every hook and handler, which could otherwise log or return it, and
// checks that the expected route answers.
func (d *Dispatcher) Middleware() *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Id: "mcpDispatch",
		// Right after PocketBase has loaded the account and checked its address.
		Priority: apis.DefaultSuperuserIPsWhitelistMiddlewarePriority + 1,
		Func: func(e *core.RequestEvent) error {
			pattern, ours := e.Request.Context().Value(patternKey{}).(string)
			if !ours {
				return e.Next()
			}
			e.Request.Header.Del("Authorization")
			if pattern != "" && e.Request.Pattern != pattern {
				return e.NotFoundError("", nil)
			}
			return e.Next()
		},
	}
}

// Request is one internal call.
type Request struct {
	Account  *core.Record
	Origin   *http.Request // the client's request
	Method   string
	Path     string // escaped
	Query    url.Values
	Body     any
	Timeout  time.Duration // default 30 seconds
	Internal *Internal

	// Pattern is the route that must answer, such as "GET /api/shop/{id}". Without
	// it, a parameter could select a more specific route.
	Pattern string
}

// Do returns the status and the JSON body.
func (d *Dispatcher) Do(ctx context.Context, in Request) (int, []byte, error) {
	h := d.handler.Load()
	if h == nil {
		return 0, nil, errors.New("the server is not ready")
	}
	var body []byte
	if in.Body != nil {
		var err error
		if body, err = json.Marshal(in.Body); err != nil {
			return 0, nil, err
		}
	}
	timeout := cmp.Or(in.Timeout, defaultTimeout)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ctx = context.WithValue(ctx, patternKey{}, in.Pattern)
	if in.Internal != nil {
		ctx = context.WithValue(ctx, contextKey{}, in.Internal)
	}
	req, err := http.NewRequestWithContext(ctx, in.Method, in.Path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.URL.RawQuery = in.Query.Encode()
	req.RequestURI = req.URL.RequestURI()
	if in.Body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	// PocketBase limits requests per address, so it has to see the client's.
	req.RemoteAddr = in.Origin.RemoteAddr
	req.Host = in.Origin.Host
	for _, name := range append([]string{"User-Agent"}, d.app.Settings().TrustedProxy.Headers...) {
		if values := in.Origin.Header.Values(name); len(values) > 0 {
			req.Header[http.CanonicalHeaderKey(name)] = values
		}
	}

	// This token never leaves the server. Middleware removes it as soon as
	// PocketBase has read it, so it only has to be valid for a moment.
	token, err := in.Account.NewStaticAuthToken(tokenLifetime)
	if err != nil {
		return 0, nil, err
	}
	// Last, so that no forwarded header can replace it.
	req.Header.Set("Authorization", token)

	w := &recorder{header: http.Header{}}
	(*h).ServeHTTP(w, req)
	if w.tooLarge {
		return 0, nil, ErrTooLarge
	}
	if err := ctx.Err(); err != nil {
		return 0, nil, fmt.Errorf("%s %s: %w", in.Method, in.Path, err)
	}
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.status, w.body.Bytes(), nil
}

// recorder is an http.ResponseWriter that keeps a limited body in memory.
type recorder struct {
	header   http.Header
	status   int
	body     bytes.Buffer
	tooLarge bool
}

func (r *recorder) Header() http.Header { return r.header }

func (r *recorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
}

func (r *recorder) Write(p []byte) (int, error) {
	r.WriteHeader(http.StatusOK)
	if r.body.Len()+len(p) > maxResponse {
		r.tooLarge = true
		return 0, ErrTooLarge
	}
	return r.body.Write(p)
}

// Message reads the text of a PocketBase error response, with the problems of
// the fields that show allows. It is empty if raw is something else.
func Message(raw []byte, show func(field string) bool) string {
	var answer struct {
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	}
	if json.Unmarshal(raw, &answer) != nil || answer.Message == "" {
		return ""
	}
	message := answer.Message
	for _, name := range slices.Sorted(maps.Keys(answer.Data)) {
		problem, _ := answer.Data[name].(map[string]any)
		if text, ok := problem["message"].(string); ok && show(name) {
			message += fmt.Sprintf(" %s: %s", name, text)
		}
	}
	return message
}
