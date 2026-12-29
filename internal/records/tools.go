package records

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/xprees/pocketbase-mcp/internal/config"
	"github.com/xprees/pocketbase-mcp/internal/dispatch"
	"github.com/xprees/pocketbase-mcp/internal/tool"
)

const (
	defaultPerPage = 30
	maxPerPage     = 100
)

func (s *Set) tool(x *exposed, col *core.Collection, op config.Operation) tool.Tool {
	no, yes := false, true
	t := tool.Tool{
		Name:        string(op) + "_" + x.name,
		Scope:       config.WriteScope(x.name),
		Annotations: &mcp.ToolAnnotations{OpenWorldHint: &no, DestructiveHint: &no},
	}
	id := map[string]any{"type": "string", "description": "Record ID", "minLength": 1, "maxLength": 200, "pattern": `^[^/.\s][^/\s]*$`}
	props := map[string]any{}
	required := []string{"id"}

	switch op {
	case config.List:
		names := x.visibleNames(col)
		t.Description = fmt.Sprintf("List records of %q. Fields: %s.", x.name, strings.Join(names, ", "))
		t.Call = s.list(x, col)
		required = nil
		props["page"] = map[string]any{"type": "integer", "minimum": 1, "maximum": 1_000_000, "description": "Default 1"}
		props["perPage"] = map[string]any{"type": "integer", "minimum": 1, "maximum": maxPerPage, "description": fmt.Sprintf("Default %d", defaultPerPage)}
		props["filter"] = map[string]any{"type": "string", "maxLength": 2000, "description": `PocketBase filter, for example: title ~ "news" && created > "2026-01-31 00:00:00.000Z". Operators: = != > >= < <= ~ !~, joined with && and ||.`}
		props["sort"] = map[string]any{"type": "string", "maxLength": 200, "description": `Fields separated by commas. "-" means descending, for example: -id`}
		props["expand"] = expandSchema()
		props["fields"] = fieldsSchema(names)
	case config.View:
		t.Description = fmt.Sprintf("Get one record of %q by its ID.", x.name)
		t.Call = s.view(x, col)
		props["id"], props["expand"], props["fields"] = id, expandSchema(), fieldsSchema(x.visibleNames(col))
	case config.Create:
		t.Description = fmt.Sprintf("Create a record in %q.", x.name)
		t.Call = s.write(x, col, http.MethodPost)
		required = nil
		maps.Copy(props, s.writeSchema(x, col))
	case config.Update:
		t.Description = fmt.Sprintf("Change a record of %q. Send only the fields to change.", x.name)
		t.Annotations.DestructiveHint, t.Annotations.IdempotentHint = &yes, true
		t.Call = s.write(x, col, http.MethodPatch)
		// Nested, so that a field can never be confused with the ID.
		props["id"] = id
		props["changes"] = map[string]any{"type": "object", "minProperties": 1, "additionalProperties": false, "properties": s.writeSchema(x, col)}
		required = []string{"id", "changes"}
	case config.Delete:
		t.Description = fmt.Sprintf("Delete a record of %q. This cannot be undone.", x.name)
		t.Annotations.DestructiveHint = &yes
		t.Call = s.delete(x, col)
		props["id"] = id
	}
	if op == config.List || op == config.View {
		t.Scope = config.ReadScope(x.name)
		t.Annotations.ReadOnlyHint = true
	}
	t.Input = map[string]any{"type": "object", "additionalProperties": false, "properties": props}
	if required != nil {
		t.Input["required"] = required
	}
	return t
}

func expandSchema() map[string]any {
	return map[string]any{
		"type": "array", "items": map[string]any{"type": "string"}, "maxItems": 10,
		"description": `Relation fields whose records to include, for example ["author"]`,
	}
}

func fieldsSchema(names []string) map[string]any {
	return map[string]any{
		"type": "array", "items": map[string]any{"enum": names}, "minItems": 1,
		"description": "Return only these fields. Leave out for all of them.",
	}
}

func (s *Set) list(x *exposed, col *core.Collection) func(context.Context, tool.Call) (any, error) {
	return func(ctx context.Context, c tool.Call) (any, error) {
		q := url.Values{"page": {number(c.Input["page"], 1)}, "perPage": {number(c.Input["perPage"], defaultPerPage)}}
		if filter, _ := c.Input["filter"].(string); strings.TrimSpace(filter) != "" {
			if err := s.checkFilter(c.Caller, x, col, filter); err != nil {
				return nil, err
			}
			q.Set("filter", filter)
		}
		if sort, _ := c.Input["sort"].(string); strings.TrimSpace(sort) != "" {
			if err := x.checkSort(col, sort); err != nil {
				return nil, err
			}
			q.Set("sort", sort)
		}
		if err := s.setExpand(c, x, col, q); err != nil {
			return nil, err
		}
		var page struct {
			Page       int              `json:"page"`
			PerPage    int              `json:"perPage"`
			TotalItems int              `json:"totalItems"`
			TotalPages int              `json:"totalPages"`
			Items      []map[string]any `json:"items"`
		}
		if err := s.do(ctx, c, x, col, http.MethodGet, "", q, nil, &page); err != nil {
			return nil, err
		}
		for i, item := range page.Items {
			page.Items[i] = s.clean(c.Caller, x, col, item, stringList(c.Input["fields"]))
		}
		return page, nil
	}
}

func (s *Set) view(x *exposed, col *core.Collection) func(context.Context, tool.Call) (any, error) {
	return func(ctx context.Context, c tool.Call) (any, error) {
		q := url.Values{}
		if err := s.setExpand(c, x, col, q); err != nil {
			return nil, err
		}
		record := map[string]any{}
		if err := s.do(ctx, c, x, col, http.MethodGet, c.Input["id"].(string), q, nil, &record); err != nil {
			return nil, err
		}
		return s.clean(c.Caller, x, col, record, stringList(c.Input["fields"])), nil
	}
}

func (s *Set) write(x *exposed, col *core.Collection, method string) func(context.Context, tool.Call) (any, error) {
	return func(ctx context.Context, c tool.Call) (any, error) {
		id, body := "", c.Input
		if method == http.MethodPatch {
			id, body = c.Input["id"].(string), c.Input["changes"].(map[string]any)
		}
		// The input schema already refuses other fields. Check again, because
		// for superusers nothing else would.
		for name := range body {
			if f := col.Fields.GetByName(name); f == nil || !x.writable(col, f) {
				return nil, tool.Error(fmt.Sprintf("%q cannot be changed", name))
			}
		}
		record := map[string]any{}
		if err := s.do(ctx, c, x, col, method, id, nil, body, &record); err != nil {
			return nil, err
		}
		// Reading needs its own permission.
		if readable, _ := s.readable(c.Caller, x.id, config.List, config.View); readable == nil {
			return map[string]any{"id": record["id"]}, nil
		}
		return s.clean(c.Caller, x, col, record, nil), nil
	}
}

func (s *Set) delete(x *exposed, col *core.Collection) func(context.Context, tool.Call) (any, error) {
	return func(ctx context.Context, c tool.Call) (any, error) {
		id := c.Input["id"].(string)
		if err := s.do(ctx, c, x, col, http.MethodDelete, id, nil, nil, nil); err != nil {
			return nil, err
		}
		return map[string]any{"id": id, "deleted": true}, nil
	}
}

func (s *Set) setExpand(c tool.Call, x *exposed, col *core.Collection, q url.Values) error {
	expand := stringList(c.Input["expand"])
	if len(expand) == 0 {
		return nil
	}
	if err := s.checkExpand(c.Caller, x, col, expand); err != nil {
		return err
	}
	q.Set("expand", strings.Join(expand, ","))
	return nil
}

// do calls the record API as the caller and translates its errors.
func (s *Set) do(ctx context.Context, c tool.Call, x *exposed, col *core.Collection, method, id string, q url.Values, body map[string]any, out any) error {
	path := "/api/collections/" + url.PathEscape(x.id) + "/records"
	if id != "" {
		path += "/" + url.PathEscape(id)
	}
	in := dispatch.Request{Account: c.Caller.Account, Origin: c.HTTP, Method: method, Path: path, Query: q}
	if body != nil {
		in.Body = body
	}
	status, raw, err := s.dispatcher.Do(ctx, in)
	if errors.Is(err, dispatch.ErrTooLarge) {
		return tool.Error("The result is too large. Ask for fewer records.")
	}
	if err != nil {
		return err
	}
	if status >= 200 && status < 300 {
		if out == nil {
			return nil
		}
		return json.Unmarshal(raw, out)
	}
	return apiError(x, col, status, raw)
}

func apiError(x *exposed, col *core.Collection, status int, raw []byte) error {
	var answer struct {
		Message string `json:"message"`
		Data    map[string]struct {
			Message string `json:"message"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &answer)
	switch {
	case status == http.StatusNotFound:
		return tool.Error("Record not found, or you may not do this with it.")
	case status == http.StatusTooManyRequests:
		return tool.Error("Too many requests. Wait a moment and try again.")
	case status < 400 || status >= 500 || answer.Message == "":
		return fmt.Errorf("the record API answered %d: %s", status, answer.Message)
	}
	message := answer.Message
	for _, name := range slices.Sorted(maps.Keys(answer.Data)) {
		if x.visible(col.Fields.GetByName(name)) {
			message += fmt.Sprintf(" %s: %s", name, answer.Data[name].Message)
		}
	}
	return tool.Error(message)
}

func number(v any, fallback int) string {
	if n, ok := v.(float64); ok {
		return strconv.Itoa(int(n))
	}
	return strconv.Itoa(fallback)
}

func stringList(v any) []string {
	items, _ := v.([]any)
	var out []string
	for _, item := range items {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
