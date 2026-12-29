package server

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/xprees/pocketbase-mcp/internal/audit"
	"github.com/xprees/pocketbase-mcp/internal/auth"
	"github.com/xprees/pocketbase-mcp/internal/migrations"
	"github.com/xprees/pocketbase-mcp/internal/tool"
)

const tooMany = "Too many requests. Wait a minute and try again."

// watch applies the rate limit and writes the audit log. It sees every message,
// also calls of tools that this connection does not have.
func (s *server) watch(caller *auth.Caller, tools []tool.Tool, resources []tool.Resource) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			entry := audit.Entry{Caller: caller, Outcome: migrations.AuditUnknown, Start: time.Now()}
			switch r := req.(type) {
			case *mcp.CallToolRequest:
				entry.Kind = "tool"
				if r.Params != nil {
					describeCall(&entry, r.Params, tools)
				}
			case *mcp.ReadResourceRequest:
				entry.Kind = "resource"
				if r.Params != nil {
					describeRead(&entry, r.Params.URI, resources)
				}
			}
			if !strings.HasPrefix(method, "notifications/") {
				ok, first := s.limits[caller.Profile].Allow(caller.Connection, entry.Start)
				if !ok {
					// One entry a minute, or a client could fill the disk.
					if first && entry.Kind != "" {
						entry.Outcome = migrations.AuditLimited
						s.audit.Add(entry)
					}
					if entry.Kind == "tool" {
						// The model reads this one.
						return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: tooMany}}}, nil
					}
					return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: tooMany}
				}
			}
			result, err := next(ctx, method, req)
			if entry.Kind == "" {
				return result, err
			}
			call, _ := result.(*mcp.CallToolResult)
			if err != nil || call != nil && call.IsError {
				if entry.Outcome == "" {
					entry.Outcome = migrations.AuditFailed
				}
			} else {
				entry.Outcome = migrations.AuditOK
				if call != nil && entry.Collection != "" && entry.Record == "" {
					entry.Record = recordID(call.StructuredContent) // a new record
				}
			}
			s.audit.Add(entry)
			return result, err
		}
	}
}

func describeCall(entry *audit.Entry, params *mcp.CallToolParamsRaw, tools []tool.Tool) {
	entry.Name = params.Name
	for _, t := range tools {
		if t.Name == params.Name {
			entry.Outcome = ""
			if entry.Collection = t.Collection; t.Collection != "" {
				entry.Record = recordID(params.Arguments)
			}
		}
	}
}

// describeRead uses the name of the resource. Its address can hold parameters.
func describeRead(entry *audit.Entry, uri string, resources []tool.Resource) {
	for _, res := range resources {
		// Every address belongs to a view that has no parameters.
		if !res.Template && res.URI != uri {
			continue
		}
		if _, ok := res.Params(uri); ok {
			entry.Name, entry.Outcome = res.Name, ""
			return
		}
	}
}

// recordID reads "id" from a JSON object.
func recordID(v any) string {
	raw, _ := v.(json.RawMessage)
	var record struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &record)
	return record.ID
}
