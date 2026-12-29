package records

import (
	"fmt"
	"slices"
	"strings"

	"ganigeorgiev.com/fexpr"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/xprees/pocketbase-mcp/internal/auth"
	"github.com/xprees/pocketbase-mcp/internal/config"
	"github.com/xprees/pocketbase-mcp/internal/tool"
)

const maxDepth = 3

// Which records match a filter reveals the values it compares. So a filter may
// name only what the caller could also read.

var filterMacros = []string{
	"@now", "@yesterday", "@tomorrow", "@second", "@minute", "@hour", "@day", "@month", "@weekday", "@year",
	"@todayStart", "@todayEnd", "@monthStart", "@monthEnd", "@yearStart", "@yearEnd",
}

func (s *Set) checkFilter(c *auth.Caller, x *exposed, col *core.Collection, filter string) error {
	groups, err := fexpr.Parse(filter)
	if err != nil {
		return tool.Error("filter: " + err.Error())
	}
	return s.checkGroups(c, x, col, groups)
}

func (s *Set) checkGroups(c *auth.Caller, x *exposed, col *core.Collection, groups []fexpr.ExprGroup) error {
	for _, g := range groups {
		var err error
		switch item := g.Item.(type) {
		case fexpr.Expr:
			if err = s.checkToken(c, x, col, item.Left); err == nil {
				err = s.checkToken(c, x, col, item.Right)
			}
		case fexpr.ExprGroup:
			err = s.checkGroups(c, x, col, []fexpr.ExprGroup{item})
		case []fexpr.ExprGroup:
			err = s.checkGroups(c, x, col, item)
		default:
			err = tool.Error("filter: unsupported expression")
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Set) checkToken(c *auth.Caller, x *exposed, col *core.Collection, t fexpr.Token) error {
	switch t.Type {
	case fexpr.TokenText, fexpr.TokenNumber:
		return nil
	case fexpr.TokenFunction:
		args, ok := t.Meta.([]fexpr.Token)
		if !ok {
			return tool.Error("filter: unsupported function " + t.Literal)
		}
		for _, arg := range args {
			if err := s.checkToken(c, x, col, arg); err != nil {
				return err
			}
		}
		return nil
	case fexpr.TokenIdentifier:
		if slices.Contains(filterMacros, t.Literal) || slices.Contains([]string{"true", "false", "null"}, strings.ToLower(t.Literal)) {
			return nil
		}
		return s.checkPath(c, x, col, t.Literal)
	}
	return tool.Error("filter: unsupported value " + t.Literal)
}

// checkPath checks a field such as "title", "tags:each" or "author.name".
func (s *Set) checkPath(c *auth.Caller, x *exposed, col *core.Collection, path string) error {
	refused := tool.Error(fmt.Sprintf("filter: %q is not a field that you can use here", path))
	name, modifier, _ := strings.Cut(path, ":")
	if modifier != "" && modifier != "each" && modifier != "length" && modifier != "lower" {
		return refused
	}
	parts := strings.Split(name, ".")
	for i, part := range parts {
		f := col.Fields.GetByName(part)
		if !x.visible(f) {
			return refused
		}
		if i == len(parts)-1 {
			return nil
		}
		switch f := f.(type) {
		case *core.JSONField, *core.GeoPointField:
			return nil // the rest is a path inside the value
		case *core.RelationField:
			if i >= maxDepth {
				return refused
			}
			// Like PocketBase: a filter searches the records, so opening one by its
			// ID is not enough.
			if x, col = s.readable(c, f.CollectionId, config.List); x == nil {
				return refused
			}
		default:
			return refused
		}
	}
	return refused
}

func (x *exposed) checkSort(col *core.Collection, sort string) error {
	for _, part := range strings.Split(sort, ",") {
		name := strings.TrimLeft(strings.TrimSpace(part), "+-")
		if !x.visible(col.Fields.GetByName(name)) {
			return tool.Error(fmt.Sprintf("sort: %q is not a field that you can use here", name))
		}
	}
	return nil
}

// checkExpand allows only relations to collections whose records the caller may
// open.
func (s *Set) checkExpand(c *auth.Caller, x *exposed, col *core.Collection, paths []string) error {
	for _, path := range paths {
		x, col := x, col
		parts := strings.Split(path, ".")
		for _, part := range parts {
			f, ok := col.Fields.GetByName(part).(*core.RelationField)
			if ok && x.visible(f) && len(parts) <= maxDepth {
				x, col = s.readable(c, f.CollectionId, config.View)
			} else {
				x = nil
			}
			if x == nil {
				return tool.Error(fmt.Sprintf("expand: %q is not a relation that you can use here", path))
			}
		}
	}
	return nil
}

// clean keeps only what the caller may see. fields is empty for everything.
func (s *Set) clean(c *auth.Caller, x *exposed, col *core.Collection, record map[string]any, fields []string) map[string]any {
	out := map[string]any{}
	for _, f := range col.Fields {
		name := f.GetName()
		if !x.visible(f) || len(fields) > 0 && name != core.FieldNameId && !slices.Contains(fields, name) {
			continue
		}
		if value, ok := record[name]; ok {
			out[name] = value
		}
	}
	expanded := map[string]any{}
	raw, _ := record["expand"].(map[string]any)
	for key, value := range raw {
		f, ok := col.Fields.GetByName(key).(*core.RelationField)
		if !ok || !x.visible(f) {
			continue
		}
		target, targetCol := s.readable(c, f.CollectionId, config.View)
		if target == nil {
			continue
		}
		switch value := value.(type) {
		case map[string]any:
			expanded[key] = s.clean(c, target, targetCol, value, nil)
		case []any:
			list := []any{}
			for _, item := range value {
				if item, ok := item.(map[string]any); ok {
					list = append(list, s.clean(c, target, targetCol, item, nil))
				}
			}
			expanded[key] = list
		}
	}
	if len(expanded) > 0 {
		out["expand"] = expanded
	}
	return out
}
