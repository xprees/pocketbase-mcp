// Package tool is what every MCP tool looks like, whatever it does.
package tool

import (
	"context"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/xprees/pocketbase-mcp/internal/auth"
)

// Tool is one MCP tool of a profile.
type Tool struct {
	Name        string
	Description string
	Scope       string
	Input       map[string]any // JSON Schema of an object
	Annotations *mcp.ToolAnnotations
	Call        func(ctx context.Context, c Call) (any, error)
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
