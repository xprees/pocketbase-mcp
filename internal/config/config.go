// Package config loads mcp.yaml. Nothing is exposed unless this file lists it,
// and the server does not start when the file is missing or wrong.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/google/jsonschema-go/jsonschema"
	"go.yaml.in/yaml/v3"
)

// Operation is something a client may do with the records of a collection.
type Operation string

const (
	List   Operation = "list"
	View   Operation = "view"
	Create Operation = "create"
	Update Operation = "update"
	Delete Operation = "delete"
)

// Who may create API keys.
const (
	CreatorSelf      = "self"
	CreatorSuperuser = "superuser"
)

type Config struct {
	Version   int                 `yaml:"version"`
	PublicURL string              `yaml:"publicUrl"`
	Profiles  map[string]*Profile `yaml:"profiles"`
}

type Profile struct {
	Name           string                 `yaml:"-"`
	Path           string                 `yaml:"path"`
	AuthCollection string                 `yaml:"authCollection"`
	Auth           Auth                   `yaml:"auth"`
	Collections    map[string]*Collection `yaml:"collections"`
	Tools          []any                  `yaml:"tools"`
	Resources      []any                  `yaml:"resources"`
}

type Auth struct {
	CIMD           bool     `yaml:"cimd"`
	DCR            bool     `yaml:"dcr"`
	APIKeys        bool     `yaml:"apiKeys"`
	APIKeyMaxDays  int      `yaml:"apiKeyMaxDays"`
	APIKeyCreators []string `yaml:"apiKeyCreators"`
}

type Collection struct {
	Operations     []Operation `yaml:"operations"`
	ReadonlyFields []string    `yaml:"readonlyFields"`
	HiddenFields   []string    `yaml:"hiddenFields"`
}

// Can reports whether any of the operations is allowed.
func (c *Collection) Can(ops ...Operation) bool {
	return slices.ContainsFunc(ops, func(op Operation) bool { return slices.Contains(c.Operations, op) })
}

// ReadScope and WriteScope return the scopes of a collection.
func ReadScope(collection string) string  { return collection + ":read" }
func WriteScope(collection string) string { return collection + ":write" }

// Resource returns the full URL of the profile's MCP endpoint.
func (c *Config) Resource(p *Profile) string { return c.PublicURL + p.Path }

// Sorted returns the profiles in a stable order.
func (c *Config) Sorted() []*Profile {
	var all []*Profile
	for _, name := range slices.Sorted(maps.Keys(c.Profiles)) {
		all = append(all, c.Profiles[name])
	}
	return all
}

// Scopes returns every scope that the profile has, sorted.
func (p *Profile) Scopes() []string {
	var scopes []string
	for name, c := range p.Collections {
		if c.Can(List, View) {
			scopes = append(scopes, ReadScope(name))
		}
		if c.Can(Create, Update, Delete) {
			scopes = append(scopes, WriteScope(name))
		}
	}
	slices.Sort(scopes)
	return scopes
}

// Parse reads the file and checks it against the JSON Schema and the rules that
// a schema cannot express. Check does the part that needs the database.
// publicURL replaces the address in the file, unless it is empty.
func Parse(raw, schema []byte, publicURL string) (*Config, error) {
	c := &Config{}
	dec := yaml.NewDecoder(strings.NewReader(string(raw)))
	dec.KnownFields(true) // gives errors with a line number
	if err := dec.Decode(c); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("the file is empty")
		}
		return nil, err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, errors.New("only one YAML document is allowed")
	}
	if err := validate(raw, schema, publicURL); err != nil {
		return nil, err
	}

	if publicURL != "" {
		c.PublicURL = publicURL
	}

	paths, collections := map[string]string{}, map[string]string{}
	for name, p := range c.Profiles {
		p.Name = name
		if p.Auth.APIKeyMaxDays == 0 {
			p.Auth.APIKeyMaxDays = 90
		}
		if len(p.Auth.APIKeyCreators) == 0 {
			p.Auth.APIKeyCreators = []string{CreatorSelf, CreatorSuperuser}
		}
	}
	for _, p := range c.Sorted() {
		at := "profiles." + p.Name
		if other, ok := paths[p.Path]; ok {
			return nil, fmt.Errorf("%s.path: %q is already used by profile %q", at, p.Path, other)
		}
		if other, ok := collections[p.AuthCollection]; ok {
			return nil, fmt.Errorf("%s.authCollection: %q is already used by profile %q", at, p.AuthCollection, other)
		}
		paths[p.Path], collections[p.AuthCollection] = p.Name, p.Name

		if p.Auth.DCR {
			return nil, fmt.Errorf("%s.auth.dcr: this version does not support dynamic client registration", at)
		}
		if len(p.Tools) > 0 {
			return nil, fmt.Errorf("%s.tools: this version does not support custom tools", at)
		}
		if len(p.Resources) > 0 {
			return nil, fmt.Errorf("%s.resources: this version does not support resources", at)
		}
		if len(p.Collections) == 0 {
			return nil, fmt.Errorf("%s.collections: the profile exposes nothing", at)
		}
	}
	return c, nil
}

func validate(raw, schema []byte, publicURL string) error {
	var doc any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return err
	}
	// Through JSON, so that the validator sees JSON types.
	asJSON, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(asJSON, &doc); err != nil {
		return err
	}
	if root, ok := doc.(map[string]any); ok && publicURL != "" {
		root["publicUrl"] = publicURL
	}
	s := &jsonschema.Schema{}
	if err := json.Unmarshal(schema, s); err != nil {
		return fmt.Errorf("mcp.schema.json: %w", err)
	}
	resolved, err := s.Resolve(nil)
	if err != nil {
		return fmt.Errorf("mcp.schema.json: %w", err)
	}
	return resolved.Validate(doc)
}

// Check compares the config with the collections in the database. Run it after
// the migrations.
func (c *Config) Check(app core.App) error {
	for _, p := range c.Sorted() {
		at := "profiles." + p.Name
		accounts, err := find(app, p.AuthCollection)
		if err != nil {
			return fmt.Errorf("%s.authCollection: %w", at, err)
		}
		if !accounts.IsAuth() {
			return fmt.Errorf("%s.authCollection: %q is not an auth collection", at, p.AuthCollection)
		}

		for _, name := range slices.Sorted(maps.Keys(p.Collections)) {
			at, rules := at+".collections."+name, p.Collections[name]
			col, err := find(app, name)
			if err != nil {
				return fmt.Errorf("%s: %w", at, err)
			}
			if col.System {
				return fmt.Errorf("%s: system collections are never exposed", at)
			}
			if col.IsView() && rules.Can(Create, Update, Delete) {
				return fmt.Errorf("%s.operations: %q is a view, so it allows only list and view", at, name)
			}
			if col.IsAuth() && rules.Can(Create) {
				return fmt.Errorf("%s.operations: accounts cannot be created through MCP", at)
			}
			for key, fields := range map[string][]string{"readonlyFields": rules.ReadonlyFields, "hiddenFields": rules.HiddenFields} {
				for _, field := range fields {
					if col.Fields.GetByName(field) == nil {
						return fmt.Errorf("%s.%s: %q has no field %q", at, key, name, field)
					}
				}
			}
			if slices.Contains(rules.HiddenFields, core.FieldNameId) {
				return fmt.Errorf("%s.hiddenFields: the id cannot be hidden", at)
			}
		}
	}
	return nil
}

// find wants the exact name. PocketBase also accepts IDs and other letter cases,
// and scopes would then not match the file.
func find(app core.App, name string) (*core.Collection, error) {
	col, err := app.FindCollectionByNameOrId(name)
	if err != nil {
		return nil, fmt.Errorf("collection %q does not exist", name)
	}
	if col.Name != name {
		return nil, fmt.Errorf("collection %q must be written as %q", name, col.Name)
	}
	return col, nil
}
