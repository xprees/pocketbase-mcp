// Package records turns the whitelisted collections of a profile into MCP tools.
//
// PocketBase enforces its API rules, but superusers skip those and may read
// hidden fields. So everything here is an allow list of its own.
package records

import (
	"slices"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/xprees/pocketbase-mcp/internal/auth"
	"github.com/xprees/pocketbase-mcp/internal/config"
	"github.com/xprees/pocketbase-mcp/internal/dispatch"
	"github.com/xprees/pocketbase-mcp/internal/tool"
)

// Set holds the exposed collections of one profile.
type Set struct {
	app         core.App
	dispatcher  *dispatch.Dispatcher
	collections []*exposed // in name order
}

// exposed is one whitelisted collection. IDs are kept from startup, so renaming
// a field or collection in the dashboard does not reveal it.
type exposed struct {
	name     string
	id       string
	rules    *config.Collection
	hidden   []string // names and IDs
	readonly []string // names and IDs
}

// New resolves the whitelist. The config must have passed Check.
func New(app core.App, d *dispatch.Dispatcher, p *config.Profile) (*Set, error) {
	s := &Set{app: app, dispatcher: d}
	for name, rules := range p.Collections {
		col, err := app.FindCollectionByNameOrId(name)
		if err != nil {
			return nil, err
		}
		s.collections = append(s.collections, &exposed{
			name: name, id: col.Id, rules: rules,
			hidden: withIDs(col, rules.HiddenFields), readonly: withIDs(col, rules.ReadonlyFields),
		})
	}
	slices.SortFunc(s.collections, func(a, b *exposed) int { return strings.Compare(a.name, b.name) })
	return s, nil
}

func withIDs(col *core.Collection, names []string) []string {
	all := slices.Clone(names)
	for _, name := range names {
		if f := col.Fields.GetByName(name); f != nil {
			all = append(all, f.GetId())
		}
	}
	return all
}

// Tools returns the tools for the collections as they are now.
func (s *Set) Tools() []tool.Tool {
	var tools []tool.Tool
	for _, x := range s.collections {
		col, err := s.app.FindCachedCollectionByNameOrId(x.id)
		if err != nil {
			s.app.Logger().Warn("A collection in mcp.yaml was deleted", "collection", x.name)
			continue
		}
		for _, op := range []config.Operation{config.List, config.View, config.Create, config.Update, config.Delete} {
			if x.rules.Can(op) {
				tools = append(tools, s.tool(x, col, op))
			}
		}
	}
	return tools
}

// readable returns the collection if this caller may do one of ops there.
func (s *Set) readable(c *auth.Caller, id string, ops ...config.Operation) (*exposed, *core.Collection) {
	i := slices.IndexFunc(s.collections, func(x *exposed) bool { return x.id == id })
	if i < 0 || !s.collections[i].rules.Can(ops...) || !c.Has(config.ReadScope(s.collections[i].name)) {
		return nil, nil
	}
	col, err := s.app.FindCachedCollectionByNameOrId(id)
	if err != nil {
		return nil, nil
	}
	return s.collections[i], col
}

// visible reports whether a client may see the field at all.
func (x *exposed) visible(f core.Field) bool {
	if f == nil || f.GetHidden() || f.Type() == core.FieldTypePassword || f.GetName() == core.FieldNameTokenKey {
		return false
	}
	return !slices.Contains(x.hidden, f.GetName()) && !slices.Contains(x.hidden, f.GetId())
}

// writable reports whether a client may set the field.
func (x *exposed) writable(col *core.Collection, f core.Field) bool {
	if !x.visible(f) || f.GetName() == core.FieldNameId ||
		slices.Contains(x.readonly, f.GetName()) || slices.Contains(x.readonly, f.GetId()) {
		return false
	}
	switch f.Type() {
	case core.FieldTypeAutodate, core.FieldTypeFile:
		return false
	}
	// Changing these takes over an account.
	if col.IsAuth() && (f.GetName() == core.FieldNameEmail || f.GetName() == core.FieldNameVerified) {
		return false
	}
	return true
}

func (x *exposed) visibleNames(col *core.Collection) []string {
	var names []string
	for _, f := range col.Fields {
		if x.visible(f) {
			names = append(names, f.GetName())
		}
	}
	return names
}
