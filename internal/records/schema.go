package records

import (
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// writeSchema describes the fields that a client may set. PocketBase still does
// the full validation, so this only has to be good enough to guide a client.
func (s *Set) writeSchema(x *exposed, col *core.Collection) map[string]any {
	props := map[string]any{}
	for _, f := range col.Fields {
		if x.writable(col, f) {
			props[f.GetName()] = s.fieldSchema(f)
		}
	}
	return props
}

func (s *Set) fieldSchema(f core.Field) map[string]any {
	schema := map[string]any{"type": "string"}
	var notes []string
	required := false

	many := func(max int) {
		if max > 1 {
			item := schema
			schema = map[string]any{"type": "array", "items": item, "maxItems": max}
		}
	}
	switch f := f.(type) {
	case *core.TextField:
		required = f.Required
		if f.Max > 0 {
			schema["maxLength"] = f.Max
		}
		if f.Pattern != "" {
			notes = append(notes, "Must match "+f.Pattern)
		}
	case *core.EditorField:
		required = f.Required
		notes = append(notes, "HTML")
	case *core.EmailField:
		required = f.Required
		notes = append(notes, "Email address")
	case *core.URLField:
		required = f.Required
		notes = append(notes, "URL")
	case *core.DateField:
		required = f.Required
		notes = append(notes, "UTC time, such as 2026-01-31 12:00:00.000Z")
	case *core.NumberField:
		required = f.Required
		schema["type"] = "number"
		if f.OnlyInt {
			schema["type"] = "integer"
		}
		if f.Min != nil {
			schema["minimum"] = *f.Min
		}
		if f.Max != nil {
			schema["maximum"] = *f.Max
		}
	case *core.BoolField:
		schema["type"] = "boolean"
	case *core.SelectField:
		required = f.Required
		values := append([]string{}, f.Values...)
		if !f.Required && f.MaxSelect <= 1 {
			values = append(values, "") // clears the field
		}
		schema["enum"] = values
		many(f.MaxSelect)
	case *core.RelationField:
		required = f.Required
		many(f.MaxSelect)
		note := "Record ID"
		for _, x := range s.collections {
			if x.id == f.CollectionId {
				note += " from " + x.name
			}
		}
		notes = append(notes, note)
	case *core.GeoPointField:
		schema = map[string]any{
			"type": "object", "additionalProperties": false, "required": []string{"lon", "lat"},
			"properties": map[string]any{"lon": map[string]any{"type": "number"}, "lat": map[string]any{"type": "number"}},
		}
	default: // JSON, and field types that a project adds
		schema = map[string]any{}
	}
	if required {
		notes = append(notes, "Required")
	}
	if len(notes) > 0 {
		schema["description"] = strings.Join(notes, ". ")
	}
	return schema
}
