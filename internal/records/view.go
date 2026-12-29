package records

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/xprees/pocketbase-mcp/internal/config"
	"github.com/xprees/pocketbase-mcp/internal/dispatch"
	"github.com/xprees/pocketbase-mcp/internal/tool"
)

// NewView returns a function that reads a SQL view as the caller, so that the
// view's API rules apply. If the profile also lists the view as a collection,
// the fields hidden there are hidden here too.
func NewView(app core.App, d *dispatch.Dispatcher, p *config.Profile, name string, maxRows int) (func(context.Context, tool.Call) (any, error), error) {
	rules := &config.Collection{Operations: []config.Operation{config.List}}
	if listed := p.Collections[name]; listed != nil {
		rules.HiddenFields = listed.HiddenFields
	}
	s, err := New(app, d, &config.Profile{Name: p.Name, Collections: map[string]*config.Collection{name: rules}})
	if err != nil {
		return nil, err
	}
	x := s.collections[0]
	return func(ctx context.Context, c tool.Call) (any, error) {
		col, err := app.FindCachedCollectionByNameOrId(x.id)
		if err != nil {
			return nil, errors.New("the view " + name + " was deleted")
		}
		var page struct {
			Total int              `json:"totalItems"`
			Items []map[string]any `json:"items"`
		}
		if err := s.do(ctx, c, x, col, http.MethodGet, "", url.Values{"perPage": {strconv.Itoa(maxRows)}}, nil, &page); err != nil {
			return nil, err
		}
		items := []any{}
		for _, item := range page.Items {
			items = append(items, s.clean(c.Caller, x, col, item, nil))
		}
		// total tells the client when rows are missing.
		return map[string]any{"items": items, "total": page.Total}, nil
	}, nil
}
