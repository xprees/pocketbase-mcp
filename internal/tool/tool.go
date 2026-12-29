// Package tool is what every MCP tool looks like, whatever it does.
package tool

import (
	"context"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/xprees/pocketbase-mcp/internal/auth"
)

// Tool is one MCP tool of a profile. A result that is a string is sent as text,
// anything else as JSON.
type Tool struct {
	Name        string
	Description string
	Scope       string
	Collection  string         // only for record tools, whose "id" is then a record ID
	Input       map[string]any // JSON Schema of an object
	Annotations *mcp.ToolAnnotations
	Call        func(ctx context.Context, c Call) (any, error)
}

// Resource is read-only data with an address.
type Resource struct {
	Name         string
	Description  string
	Scope        string
	URI          string // with parameters as {name}, if it is a template
	Template     bool
	MIMEType     string
	Input        map[string]any // JSON Schema of the parameters
	CacheSeconds int
	CacheScope   string
	// Params reads the parameters from an address. They are not validated.
	Params func(uri string) (map[string]any, bool)
	Read   func(ctx context.Context, c Call) (any, error)
}

// Call is one use of a tool. The server has checked the scope and the input.
type Call struct {
	Caller *auth.Caller
	HTTP   *http.Request // the request that the client sent
	Input  map[string]any
}

// Error is a problem that the client may read. Other errors are only logged.
type Error string

func (e Error) Error() string { return string(e) }
