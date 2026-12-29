package custom

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/xprees/pocketbase-mcp/internal/config"
	"github.com/xprees/pocketbase-mcp/internal/dispatch"
	"github.com/xprees/pocketbase-mcp/internal/tool"
)

// builtIn are PocketBase's own endpoints. A route tool to one of them would
// bypass the whitelist, or hand out tokens.
var builtIn = []string{
	"/_", "/api/backups", "/api/batch", "/api/collections", "/api/crons", "/api/files", "/api/health", "/api/logs",
	"/api/oauth2-redirect", "/api/realtime", "/api/settings", "/api/sql",
}

// ours would let a tool create keys or call itself.
var ours = []string{"/api/mcp", "/mcp", "/.well-known"}

// checkPath refuses paths that a route tool must not reach. It looks at the
// path before and after the parameters are filled in.
func checkPath(p string) error {
	if !strings.HasPrefix(p, "/") || strings.ContainsAny(p, "%?#\\") || path.Clean(p) != strings.TrimSuffix(p, "/") {
		return errors.New("the path must be plain and complete, such as /api/shop/sync")
	}
	inside := func(prefix string) bool { return p == prefix || strings.HasPrefix(p, prefix+"/") }
	if slices.ContainsFunc(builtIn, inside) {
		return errors.New("PocketBase's own endpoints cannot be tools. Use collections, or write your own route")
	}
	if slices.ContainsFunc(ours, inside) {
		return errors.New("the MCP server's own endpoints cannot be tools")
	}
	return nil
}

type route struct {
	method string
	path   string // with parameters as {name}
	names  []string
}

func parseRoute(text string, input map[string]any) (*route, error) {
	method, p, _ := strings.Cut(text, " ")
	if err := checkPath(p); err != nil {
		return nil, err
	}
	names, err := placeholders(p, input)
	if err != nil {
		return nil, err
	}
	for _, segment := range strings.Split(p, "/") {
		if strings.Contains(segment, "{") && !(strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") && strings.Count(segment, "{") == 1) {
			return nil, errors.New("a parameter must be a whole part of the path")
		}
	}
	return &route{method: method, path: p, names: names}, nil
}

// request fills in the parameters. The rest of the input becomes the query of a
// GET or DELETE request, and the JSON body of any other.
func (r *route) request(input map[string]any) (dispatch.Request, error) {
	rest := maps.Clone(input)
	plain, escaped := r.path, r.path
	for _, name := range r.names {
		value := text(input[name])
		if value == "" || value == "." || value == ".." || strings.ContainsAny(value, "/\\%?#{}") {
			return dispatch.Request{}, tool.Error(fmt.Sprintf("Invalid arguments: %q cannot be used here", name))
		}
		plain = strings.ReplaceAll(plain, "{"+name+"}", value)
		escaped = strings.ReplaceAll(escaped, "{"+name+"}", url.PathEscape(value))
		delete(rest, name)
	}
	if err := checkPath(plain); err != nil {
		return dispatch.Request{}, tool.Error("Invalid arguments: they lead to an address that is not allowed")
	}
	out := dispatch.Request{Method: r.method, Path: escaped}
	if len(r.names) > 0 {
		out.Pattern = r.method + " " + r.path
	}
	if r.method != http.MethodGet && r.method != http.MethodDelete {
		out.Body = rest
		return out, nil
	}
	out.Query = url.Values{}
	for name, value := range rest {
		if list, ok := value.([]any); ok {
			for _, item := range list {
				out.Query.Add(name, text(item))
			}
		} else {
			out.Query.Set(name, text(value))
		}
	}
	return out, nil
}

func text(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(raw)
}

func (s *Set) routeTool(t *config.Tool, input map[string]any, r *route) func(context.Context, tool.Call) (any, error) {
	return func(ctx context.Context, c tool.Call) (any, error) {
		in, err := r.request(c.Input)
		if err != nil {
			return nil, err
		}
		in.Account, in.Origin, in.Timeout = c.Caller.Account, c.HTTP, timeout(t)
		raw, err := send(ctx, s.dispatcher, in)
		if err != nil {
			return nil, err
		}
		return answer(raw), nil
	}
}
