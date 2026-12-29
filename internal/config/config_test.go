package config_test

import (
	"os"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	_ "ganigeorgiev.com/pocketbase/pocketbase/migrations"

	"github.com/xprees/pocketbase-mcp/internal/config"
)

const valid = `version: 1
publicUrl: https://pb.example.com
profiles:
  users:
    path: /mcp
    authCollection: users
    auth: { apiKeys: true }
    collections:
      posts:
        operations: [list, view]
        hiddenFields: [secret]
  admins:
    path: /mcp/admin
    authCollection: _superusers
    auth: { cimd: true }
    collections:
      posts: { operations: [delete] }
`

func schema(t *testing.T) []byte {
	raw, err := os.ReadFile("../../mcp.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestValid(t *testing.T) {
	c, err := config.Parse([]byte(valid), schema(t), "")
	if err != nil {
		t.Fatal(err)
	}
	p := c.Profiles["users"]
	if p.Auth.APIKeyMaxDays != 90 || len(p.Auth.APIKeyCreators) != 2 || c.Resource(p) != "https://pb.example.com/mcp" {
		t.Errorf("wrong defaults: %+v", p)
	}
	if got := strings.Join(p.Scopes(), " "); got != "posts:read" {
		t.Errorf("scopes: %s", got)
	}
	if got := strings.Join(c.Profiles["admins"].Scopes(), " "); got != "posts:write" {
		t.Errorf("admin scopes: %s", got)
	}
}

func TestPublicURLFromTheEnvironment(t *testing.T) {
	c, err := config.Parse([]byte(valid), schema(t), "https://staging.example.com")
	if err != nil || c.PublicURL != "https://staging.example.com" {
		t.Errorf("got %v, %v", c, err)
	}
	if _, err := config.Parse([]byte(valid), schema(t), "http://staging.example.com/"); err == nil {
		t.Error("the replacement is not checked")
	}
}

func TestExamplesParse(t *testing.T) {
	for _, name := range []string{"minimal", "basic"} {
		raw, err := os.ReadFile("../../examples/" + name + "/mcp.yaml")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := config.Parse(raw, schema(t), ""); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Every mistake must stop startup, with an error that names the bad key.
func TestInvalid(t *testing.T) {
	app := core.NewBaseApp(core.BaseAppConfig{DataDir: t.TempDir()})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = app.ResetBootstrapState() }()
	if err := app.RunAllMigrations(); err != nil {
		t.Fatal(err)
	}
	posts := core.NewBaseCollection("posts")
	posts.Fields.Add(&core.TextField{Name: "title"}, &core.TextField{Name: "secret"})
	view := core.NewViewCollection("totals")
	view.ViewQuery = "SELECT id, title FROM posts"
	for _, c := range []*core.Collection{posts, view} {
		if err := app.Save(c); err != nil {
			t.Fatal(err)
		}
	}
	load := func(text string) error {
		c, err := config.Parse([]byte(text), schema(t), "")
		if err != nil {
			return err
		}
		return c.Check(app)
	}
	if err := load(valid); err != nil {
		t.Fatal(err)
	}

	const auth = "    auth: { apiKeys: true }"
	for name, tt := range map[string]struct{ old, new, want string }{
		"unknown top-level key":    {"version: 1", "version: 1\nunknownKey: 1", "unknownKey"},
		"unknown nested key":       {"hiddenFields: [secret]", "hiddenFeilds: [secret]", "hiddenFeilds"},
		"wrong version":            {"version: 1", "version: 2", "version"},
		"plain HTTP":               {"https://pb", "http://pb", "publicUrl"},
		"path in the URL":          {"example.com", "example.com/x", "publicUrl"},
		"unknown operation":        {"[list, view]", "[list, read]", "operations"},
		"no operations":            {"[list, view]", "[]", "operations"},
		"no way to sign in":        {"{ apiKeys: true }", "{}", "auth"},
		"creators without keys":    {"{ cimd: true }", "{ cimd: true, apiKeyCreators: [self] }", "apiKeys"},
		"unknown creator":          {"{ apiKeys: true }", "{ apiKeys: true, apiKeyCreators: [anyone] }", "apiKeyCreators"},
		"DCR":                      {"{ cimd: true }", "{ cimd: true, dcr: true }", "profiles.admins.auth.dcr"},
		"path used twice":          {"/mcp/admin", "/mcp", "path"},
		"collection used twice":    {"_superusers", "users", "authCollection"},
		"profile written twice":    {"  admins:", "  users:", "users"},
		"tool without a scope":     {auth, auth + "\n    tools: [{ name: x, description: x, cron: x }]", "scope"},
		"route and cron":           {auth, auth + "\n    tools: [{ name: x, description: x, scope: 'a:b', cron: x, route: GET /x }]", "tools"},
		"built-in cron job":        {auth, auth + "\n    tools: [{ name: x, description: x, scope: 'a:b', cron: __pbLogsCleanup__ }]", "cron"},
		"unknown key of a tool":    {auth, auth + "\n    tools: [{ name: x, description: x, scope: 'a:b', cron: x, nope: 1 }]", "nope"},
		"view that does not exist": {auth, auth + "\n    resources: [{ name: x, description: x, scope: 'a:b', view: nope }]", "profiles.users.resources.x.view"},
		"view that is a table":     {auth, auth + "\n    resources: [{ name: x, description: x, scope: 'a:b', view: posts }]", "profiles.users.resources.x.view"},
		"nothing exposed":          {"    collections:\n      posts: { operations: [delete] }", "    collections: {}", "profiles.admins"},
		"missing collection":       {"posts: { operations: [delete] }", "nothing: { operations: [list] }", "profiles.admins.collections.nothing"},
		"collection in wrong case": {"posts: { operations: [delete] }", "Posts: { operations: [list] }", "profiles.admins.collections.Posts"},
		"system collection":        {"posts: { operations: [delete] }", "_superusers: { operations: [list] }", "collections"},
		"missing field":            {"[secret]", "[nope]", "profiles.users.collections.posts.hiddenFields"},
		"hidden id":                {"[secret]", "[id]", "profiles.users.collections.posts.hiddenFields"},
		"writable view":            {"posts: { operations: [delete] }", "totals: { operations: [update] }", "profiles.admins.collections.totals.operations"},
		"creating accounts":        {"posts: { operations: [delete] }", "users: { operations: [create] }", "profiles.admins.collections.users.operations"},
		"accounts not auth":        {"authCollection: users", "authCollection: posts", "profiles.users.authCollection"},
		"accounts missing":         {"authCollection: users", "authCollection: people", "profiles.users.authCollection"},
		"two documents":            {"version: 1", "version: 1\n---\nversion: 1", ""},
		"empty":                    {valid, "", "empty"},
	} {
		t.Run(name, func(t *testing.T) {
			text := strings.Replace(valid, tt.old, tt.new, 1)
			if text == valid {
				t.Fatal("the test changes nothing")
			}
			err := load(text)
			if err == nil {
				t.Fatal("accepted")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("the error does not name %q: %v", tt.want, err)
			}
		})
	}
}
