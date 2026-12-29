package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	_ "ganigeorgiev.com/pocketbase/pocketbase/migrations"
	"ganigeorgiev.com/pocketbase/pocketbase/plugins/jsvm"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/xprees/pocketbase-mcp/internal/apikeys"
	"github.com/xprees/pocketbase-mcp/internal/config"
	"github.com/xprees/pocketbase-mcp/internal/custom"
	"github.com/xprees/pocketbase-mcp/internal/migrations"
	"github.com/xprees/pocketbase-mcp/internal/oauth"
)

// "vault" is not listed in either profile. "tags" can be listed but not opened,
// "badges" the other way round, and "logs" can only be written.
const testConfig = `version: 1
publicUrl: https://pb.example.com
profiles:
  users:
    path: /mcp
    authCollection: users
    auth: { apiKeys: true, cimd: true, apiKeyMaxDays: 30 }
    collections: &collections
      posts:
        operations: [list, view, create, update, delete]
        readonlyFields: [status]
        hiddenFields: [notes, reviewer]
      users: { operations: [list, view, update] }
      tags: { operations: [list] }
      badges: { operations: [view] }
      logs: { operations: [create] }
  admins:
    path: /mcp/admin
    authCollection: _superusers
    auth: { apiKeys: true, apiKeyCreators: [self] }
    collections: *collections
  staff:
    path: /mcp/staff
    authCollection: staff
    auth: { cimd: true }
    collections:
      posts: { operations: [list] }
`

type env struct {
	*testing.T
	app         core.App
	keys        *apikeys.Keys
	url         string
	user, admin *core.Record
	other       *core.Record
	staff       *core.Record
	mine, their *core.Record // posts
}

func (e *env) ok(err error) {
	e.Helper()
	if err != nil {
		e.Fatal(err)
	}
}

func (e *env) add(collection string, data map[string]any) *core.Record {
	e.Helper()
	col, err := e.app.FindCollectionByNameOrId(collection)
	e.ok(err)
	r := core.NewRecord(col)
	r.Load(data)
	e.ok(e.app.Save(r))
	return r
}

func start(t *testing.T) *env { return startAt(t, "") }

// startAt serves at the listener's own address when publicURL is "local".
func startAt(t *testing.T, publicURL string) *env { return startWith(t, publicURL, testConfig, "") }

// startWith can use another config and load JS hooks.
func startWith(t *testing.T, publicURL, configText, hooks string) *env {
	t.Parallel()
	e := &env{T: t}
	ts := httptest.NewUnstartedServer(nil)
	e.url = "http://" + ts.Listener.Addr().String()
	if publicURL == "local" {
		publicURL = e.url
	}
	e.app = core.NewBaseApp(core.BaseAppConfig{DataDir: t.TempDir()})
	// The ticker of PocketBase has a data race when it is stopped after its first
	// tick, so a test failed if a new minute began. Tests start jobs themselves.
	e.app.OnServe().Unbind("__pbCronStart__")
	reg := custom.NewRegistry()
	if hooks != "" {
		e.ok(jsvm.Register(e.app, jsvm.Config{HooksDir: hooks, MigrationsDir: t.TempDir(), HooksPoolSize: 1, OnInit: reg.BindJS}))
	}
	e.ok(e.app.Bootstrap())
	e.ok(e.app.RunAllMigrations())
	t.Cleanup(func() {
		_ = e.app.OnTerminate().Trigger(&core.TerminateEvent{App: e.app}) // ends the audit log
		_ = e.app.ResetBootstrapState()
	})

	users, err := e.app.FindCollectionByNameOrId("users")
	e.ok(err)
	e.ok(e.app.Save(core.NewAuthCollection("staff")))
	open := types.Pointer("")
	base := func(name string, fields ...core.Field) *core.Collection {
		c := core.NewBaseCollection(name)
		c.Fields.Add(fields...)
		c.ListRule, c.ViewRule, c.CreateRule, c.UpdateRule, c.DeleteRule = open, open, open, open, open
		e.ok(e.app.Save(c))
		return c
	}
	vault := base("vault", &core.TextField{Name: "code"})
	tags := base("tags", &core.TextField{Name: "label"})
	badges := base("badges", &core.TextField{Name: "label"})
	base("logs", &core.TextField{Name: "line"})
	posts := base("posts",
		&core.TextField{Name: "title", Required: true},
		&core.TextField{Name: "status"},
		&core.TextField{Name: "notes"},
		&core.TextField{Name: "internal", Hidden: true}, // hidden in PocketBase
		&core.JSONField{Name: "meta"},
		&core.FileField{Name: "file"},
		&core.RelationField{Name: "author", CollectionId: users.Id, MaxSelect: 1},
		&core.RelationField{Name: "reviewer", CollectionId: users.Id, MaxSelect: 1},
		&core.RelationField{Name: "vault", CollectionId: vault.Id, MaxSelect: 1},
		&core.RelationField{Name: "badge", CollectionId: badges.Id, MaxSelect: 1},
		&core.RelationField{Name: "tags", CollectionId: tags.Id, MaxSelect: 5},
	)
	own := types.Pointer("author = @request.auth.id")
	posts.ListRule, posts.ViewRule, posts.UpdateRule, posts.DeleteRule = own, own, own, own
	e.ok(e.app.Save(posts))

	account := func(collection, email string) *core.Record {
		return e.add(collection, map[string]any{"email": email, "password": "1234567890"})
	}
	e.user, e.other = account("users", "user@example.com"), account("users", "other@example.com")
	e.staff = account("staff", "staff@example.com")
	e.admin = account(core.CollectionNameSuperusers, "admin@example.com")
	view := core.NewViewCollection("totals")
	view.ViewQuery = "SELECT p.author AS id, p.author AS author, MAX(p.notes) AS note, COUNT(p.id) AS total FROM posts p GROUP BY p.author"
	view.ListRule = types.Pointer("author = @request.auth.id")
	e.ok(e.app.Save(view))
	v, tag := e.add("vault", map[string]any{"code": "vault-secret"}), e.add("tags", map[string]any{"label": "tag-secret"})
	post := func(author *core.Record, title string) *core.Record {
		return e.add("posts", map[string]any{
			"title": title, "status": "draft", "notes": "notes-secret", "internal": "internal-secret", "meta": map[string]any{"a": "b"},
			"author": author.Id, "reviewer": e.other.Id, "vault": v.Id, "tags": []string{tag.Id},
		})
	}
	e.mine, e.their = post(e.user, "mine"), post(e.other, "theirs")

	schema, err := os.ReadFile("../../mcp.schema.json")
	e.ok(err)
	cfg, err := config.Parse([]byte(configText), schema, publicURL)
	e.ok(err)
	e.ok(reg.Resolve(cfg))
	e.keys = apikeys.New(e.app, cfg)

	r, err := apis.NewRouter(e.app)
	e.ok(err)
	ev := &core.ServeEvent{App: e.app, Router: r, Server: &http.Server{}}
	e.app.OnServe().BindFunc(func(ev *core.ServeEvent) error { return serve(ev, cfg, reg, &http.Client{Transport: clientDocument{}}) })
	e.ok(e.app.OnServe().Trigger(ev, func(ev *core.ServeEvent) error {
		ev.Server.Handler, err = ev.Router.BuildMux()
		return err
	}))
	ts.Config.Handler = ev.Server.Handler
	ts.Start()
	t.Cleanup(ts.Close)
	return e
}

func (e *env) key(account *core.Record, scopes ...string) (string, *apikeys.Key) {
	e.Helper()
	secret, key, err := e.keys.Create(apikeys.Request{Account: account, Creator: config.CreatorSelf, Name: "test", Scopes: scopes})
	e.ok(err)
	return secret, key
}

type withKey struct {
	key    string
	header http.Header
}

func (k withKey) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	maps.Copy(r.Header, k.header)
	r.Header.Set("Authorization", "Bearer "+k.key)
	return http.DefaultTransport.RoundTrip(r)
}

type client struct {
	*env
	s *mcp.ClientSession
}

func (e *env) connect(path, key string, header http.Header) *client {
	e.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	s, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: e.url + path, HTTPClient: &http.Client{Transport: withKey{key, header}}, DisableStandaloneSSE: true,
	}, nil)
	e.ok(err)
	e.Cleanup(func() { _ = s.Close() })
	return &client{e, s}
}

func (c *client) tools() []string {
	c.Helper()
	res, err := c.s.ListTools(context.Background(), nil)
	c.ok(err)
	var names []string
	for _, t := range res.Tools {
		names = append(names, t.Name)
	}
	slices.Sort(names)
	return names
}

// call returns the text of the result and whether it worked.
func (c *client) call(name string, args map[string]any) (string, bool) {
	c.Helper()
	res, err := c.s.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return err.Error(), false
	}
	return res.Content[0].(*mcp.TextContent).Text, !res.IsError
}

func (c *client) must(name string, args map[string]any) map[string]any {
	c.Helper()
	text, ok := c.call(name, args)
	if !ok {
		c.Fatalf("%s %v: %s", name, args, text)
	}
	out := map[string]any{}
	c.ok(json.Unmarshal([]byte(text), &out))
	return out
}

func (c *client) refused(name string, args map[string]any) {
	c.Helper()
	if text, ok := c.call(name, args); ok {
		c.Errorf("%s %v worked: %s", name, args, text)
	} else if strings.Contains(text, "Internal error") {
		c.Errorf("%s %v failed instead of being refused", name, args)
	}
}

// both runs a test as a normal account and as a superuser. API rules do not
// limit superusers, so our own checks must hold alone.
func both(t *testing.T, f func(c *client)) {
	t.Run("user", func(t *testing.T) {
		e := start(t)
		key, _ := e.key(e.user)
		f(e.connect("/mcp", key, nil))
	})
	t.Run("superuser", func(t *testing.T) {
		e := start(t)
		key, _ := e.key(e.admin)
		f(e.connect("/mcp/admin", key, nil))
	})
}

func TestToolsMatchConfig(t *testing.T) {
	both(t, func(c *client) {
		want := []string{
			"create_logs", "create_posts", "delete_posts", "list_posts", "list_tags", "list_users",
			"update_posts", "update_users", "view_badges", "view_posts", "view_users",
		}
		if got := c.tools(); !slices.Equal(got, want) {
			t.Errorf("got %v", got)
		}
		for _, name := range []string{"view_tags", "list_logs", "list_vault", "create_users", "delete_users", "list__superusers"} {
			c.refused(name, map[string]any{"id": "x"})
		}
	})
}

func TestScopes(t *testing.T) {
	e := start(t)
	key, _ := e.key(e.user, "posts:read")
	c := e.connect("/mcp", key, nil)
	if got := c.tools(); !slices.Equal(got, []string{"list_posts", "view_posts"}) {
		t.Errorf("got %v", got)
	}
	c.refused("update_posts", map[string]any{"id": e.mine.Id, "changes": map[string]any{"title": "x"}})
	// Relations need the scope of their target too.
	c.refused("view_posts", map[string]any{"id": e.mine.Id, "expand": []string{"author"}})
	c.refused("list_posts", map[string]any{"filter": `author.name != "x"`})

	key, _ = e.key(e.user, "posts:write")
	c = e.connect("/mcp", key, nil)
	if got := c.must("update_posts", map[string]any{"id": e.mine.Id, "changes": map[string]any{"title": "blind"}}); len(got) != 1 {
		t.Errorf("a write-only key can read: %v", got)
	}
}

func TestNothingHiddenGetsOut(t *testing.T) {
	both(t, func(c *client) {
		results := []map[string]any{
			c.must("view_posts", map[string]any{"id": c.mine.Id, "expand": []string{"author"}}),
			c.must("list_posts", map[string]any{"expand": []string{"author"}}),
			c.must("create_posts", map[string]any{"title": "new", "author": c.user.Id}),
			c.must("update_posts", map[string]any{"id": c.mine.Id, "changes": map[string]any{"title": "changed"}}),
			c.must("create_logs", map[string]any{"line": "written"}),
			c.must("list_users", nil),
		}
		raw, err := json.Marshal(results)
		c.ok(err)
		for _, bad := range []string{"secret", "notes", "internal", "reviewer", "tokenKey", "password", "written", "collectionId"} {
			if strings.Contains(string(raw), bad) {
				c.Errorf("%q is in a result: %s", bad, raw)
			}
		}
		author, _ := results[0]["expand"].(map[string]any)["author"].(map[string]any)
		if author["id"] != c.user.Id {
			c.Errorf("the allowed expand is missing: %v", results[0])
		}

		tools, err := c.s.ListTools(context.Background(), nil)
		c.ok(err)
		raw, err = json.Marshal(tools)
		c.ok(err)
		for _, bad := range []string{"notes", "internal", "reviewer", "tokenKey", "password"} {
			if strings.Contains(string(raw), bad) {
				c.Errorf("%q is in the tool list", bad)
			}
		}
	})
}

func TestQueriesCannotReachHiddenValues(t *testing.T) {
	both(t, func(c *client) {
		for _, good := range []string{
			`title = "mine"`, `title ~ "min" && (status = "draft" || created > @now)`, `author.id = "x"`, `tags:length > 0`,
			`meta.a = "b"`, `title:lower = "mine" // comment`, `author = null`, `tags.label ~ "t"`, ``,
		} {
			if strings.Contains(good, "created") { // posts has no such field
				c.refused("list_posts", map[string]any{"filter": good})
				continue
			}
			c.must("list_posts", map[string]any{"filter": good})
		}
		for _, bad := range []string{
			`notes ~ "n"`, `internal ~ "i"`, `"n" ~ notes`, `title = "x" || (title = "y" || ((notes ~ "n")))`, `notes:lower ~ "n"`,
			`reviewer.name = ""`, `reviewer = "x"`, `vault.code ~ "v"`, `badge.label ~ "t"`,
			`author.tokenKey ~ "a"`, `author.password != ""`, `author.posts_via_author.notes ~ "n"`, `posts_via_vault.id != ""`,
			`@collection.vault.code ~ "v"`, `@request.auth.tokenKey ~ "a"`, `@request.headers.authorization ~ "a"`, `@collection.posts.notes ~ "n"`,
			`geoDistance(notes, 1, 2, 3) > 0`, `strftime("%Y", notes) = "1"`, `title:isset = true`, `title = `, `nope = 1`, `Notes ~ "n"`,
		} {
			c.refused("list_posts", map[string]any{"filter": bad})
		}
		c.must("list_posts", map[string]any{"sort": "-title,id"})
		for _, bad := range []string{"notes", "-internal", "title,notes", "@random", "author.tokenKey", "reviewer.name", "--notes", " notes"} {
			c.refused("list_posts", map[string]any{"sort": bad})
		}
		for _, bad := range []string{"reviewer", "vault", "tags", "author.posts_via_author", "posts_via_author", "title", "author,vault", ""} {
			c.refused("list_posts", map[string]any{"expand": []string{bad}})
			c.refused("view_posts", map[string]any{"id": c.mine.Id, "expand": []string{bad}})
		}
		c.must("list_posts", map[string]any{"expand": []string{"badge"}})
		c.refused("list_posts", map[string]any{"fields": []string{"notes"}})
		c.refused("list_posts", map[string]any{"perPage": 101})
		c.refused("list_posts", map[string]any{"skipTotal": true})
		c.refused("view_posts", map[string]any{"id": "../../vault/records"})
		if got := c.must("view_posts", map[string]any{"id": c.mine.Id, "fields": []string{"title"}}); len(got) != 2 {
			c.Errorf("fields: %v", got)
		}
	})
}

func TestWritesAreLimited(t *testing.T) {
	both(t, func(c *client) {
		for _, field := range []string{"notes", "internal", "status", "reviewer", "file", "id", "title+", "notes+", "nope", "collectionId"} {
			c.refused("update_posts", map[string]any{"id": c.mine.Id, "changes": map[string]any{field: "x"}})
			c.refused("create_posts", map[string]any{"title": "x", "author": c.user.Id, field: "x"})
		}
		for _, field := range []string{"password", "passwordConfirm", "oldPassword", "tokenKey", "email", "verified"} {
			c.refused("update_users", map[string]any{"id": c.user.Id, "changes": map[string]any{field: "x"}})
		}
		c.refused("update_posts", map[string]any{"id": c.mine.Id, "changes": map[string]any{}})
		c.refused("update_posts", map[string]any{"changes": map[string]any{"title": "x"}})

		// PocketBase's own validation reaches the client.
		if text, ok := c.call("create_posts", map[string]any{"author": c.user.Id}); ok || !strings.Contains(text, "title") {
			c.Errorf("missing title: %s", text)
		}
		c.must("delete_posts", map[string]any{"id": c.mine.Id})
		if _, err := c.app.FindRecordById("posts", c.mine.Id); err == nil {
			c.Error("the post still exists")
		}
	})
}

func TestAPIRulesAndHooks(t *testing.T) {
	e := start(t)
	var hookAuth, hookIP atomic.Value
	e.app.OnRecordUpdateRequest("posts").BindFunc(func(ev *core.RecordRequestEvent) error {
		hookAuth.Store(ev.Auth.Id)
		hookIP.Store(ev.RealIP())
		return ev.Next()
	})
	e.app.Settings().TrustedProxy.Headers = []string{"X-Real-IP"}

	key, _ := e.key(e.user)
	c := e.connect("/mcp", key, http.Header{"X-Real-Ip": {"203.0.113.7"}})
	if n := c.must("list_posts", nil)["totalItems"]; n != 1.0 {
		t.Errorf("sees %v posts instead of 1", n)
	}
	change := map[string]any{"title": "x"}
	c.refused("view_posts", map[string]any{"id": e.their.Id})
	c.refused("update_posts", map[string]any{"id": e.their.Id, "changes": change})
	c.refused("delete_posts", map[string]any{"id": e.their.Id})
	c.must("update_posts", map[string]any{"id": e.mine.Id, "changes": change})
	if hookAuth.Load() != e.user.Id || hookIP.Load() != "203.0.113.7" {
		t.Errorf("the hook saw %v from %v", hookAuth.Load(), hookIP.Load())
	}

	key, _ = e.key(e.admin)
	if n := e.connect("/mcp/admin", key, nil).must("list_posts", nil)["totalItems"]; n != 2.0 {
		t.Errorf("a superuser sees %v posts instead of 2", n)
	}
}

// A new name for a hidden field must not show it before the config is updated.
func TestRenamedFieldStaysHidden(t *testing.T) {
	both(t, func(c *client) {
		posts, err := c.app.FindCollectionByNameOrId("posts")
		c.ok(err)
		posts.Fields.GetByName("notes").SetName("remarks")
		c.ok(c.app.Save(posts))
		if got := c.must("view_posts", map[string]any{"id": c.mine.Id}); got["remarks"] != nil {
			c.Errorf("visible: %v", got)
		}
		c.refused("list_posts", map[string]any{"filter": `remarks ~ "n"`})
	})
}

func (e *env) http(method, path, token string, header http.Header, body string) (*http.Response, string) {
	e.Helper()
	req, err := http.NewRequest(method, e.url+path, strings.NewReader(body))
	e.ok(err)
	maps.Copy(req.Header, header)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	e.ok(err)
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	e.ok(err)
	return res, string(raw)
}

const listCall = `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`

func (e *env) status(path, token string, want int) {
	e.Helper()
	res, body := e.http("POST", path, token, nil, listCall)
	if res.StatusCode != want {
		e.Errorf("%s: got %d instead of %d: %s", path, res.StatusCode, want, body)
	}
	if want == 401 && !strings.Contains(res.Header.Get("WWW-Authenticate"), `resource_metadata="https://pb.example.com/.well-known/oauth-protected-resource`+path+`"`) {
		e.Errorf("%s: WWW-Authenticate is %q", path, res.Header.Get("WWW-Authenticate"))
	}
}

func TestWhoGetsIn(t *testing.T) {
	e := start(t)
	userKey, _ := e.key(e.user)
	adminKey, _ := e.key(e.admin)
	e.status("/mcp", userKey, 200)
	e.status("/mcp/admin", adminKey, 200)
	pbToken, err := e.user.NewAuthToken()
	e.ok(err)
	for _, bad := range []string{"", "random", apikeys.Prefix, apikeys.Prefix + "random", adminKey, pbToken, userKey + "x", strings.ToLower(userKey)} {
		e.status("/mcp", bad, 401)
	}
	e.status("/mcp/admin", userKey, 401)

	if res, _ := e.http("POST", "/mcp", userKey, http.Header{"Origin": {"https://evil.example"}}, listCall); res.StatusCode != 403 {
		t.Errorf("foreign origin: %d", res.StatusCode)
	}
	if res, _ := e.http("POST", "/mcp?token="+userKey, "", nil, listCall); res.StatusCode != 401 {
		t.Errorf("key in the URL: %d", res.StatusCode)
	}
	// Keys are for MCP only.
	for _, key := range []string{userKey, adminKey} {
		for _, path := range []string{"/api/collections/posts/records", "/api/collections", "/api/mcp/keys", "/api/mcp/admin/keys"} {
			method := "GET"
			if strings.HasSuffix(path, "keys") {
				method = "POST"
			}
			if res, body := e.http(method, path, key, nil, `{"name":"x","profile":"users","account":"user@example.com"}`); res.StatusCode != 401 {
				t.Errorf("%s with an MCP key: %d %s", path, res.StatusCode, body)
			}
		}
	}

	for path, servers := range map[string]int{"/mcp": 1, "/mcp/admin": 0} {
		_, body := e.http("GET", metadataPrefix+path, "", nil, "")
		var meta struct {
			Resource string   `json:"resource"`
			Servers  []string `json:"authorization_servers"`
			Scopes   []string `json:"scopes_supported"`
		}
		e.ok(json.Unmarshal([]byte(body), &meta))
		if meta.Resource != "https://pb.example.com"+path || len(meta.Servers) != servers || !slices.Contains(meta.Scopes, "posts:read") {
			t.Errorf("metadata of %s: %s", path, body)
		}
	}
}

// fakeOAuth accepts its own value as the token.
type fakeOAuth struct {
	oauth.AuthServer
	id *oauth.Identity
}

func (f fakeOAuth) VerifyToken(_ context.Context, token string) (*oauth.Identity, error) {
	if token != "good" {
		return nil, oauth.ErrInvalidToken
	}
	return f.id, nil
}

func TestOAuthToken(t *testing.T) {
	e := start(t)
	schema, err := os.ReadFile("../../mcp.schema.json")
	e.ok(err)
	cfg, err := config.Parse([]byte(testConfig), schema, "")
	e.ok(err)
	id := &oauth.Identity{Account: e.user, Profile: "users", Scopes: []string{"posts:read"}, GrantID: "g", ClientName: "App", ExpiresAt: time.Now().Add(time.Minute)}
	s := &server{app: e.app, cfg: cfg, keys: e.keys, oauth: fakeOAuth{id: id}}
	ctx := context.Background()
	c, err := s.caller(ctx, cfg.Profiles["users"], "good")
	e.ok(err)
	if c.Account.Id != e.user.Id || !c.Has("posts:read") || c.Has("posts:write") || c.Connection != "g" || c.App != "App" {
		t.Errorf("got %+v", c)
	}
	if _, err := s.caller(ctx, cfg.Profiles["users"], "bad"); !errors.Is(err, oauth.ErrInvalidToken) {
		t.Errorf("bad token: %v", err)
	}
	if _, err := s.caller(ctx, cfg.Profiles["admins"], "good"); !errors.Is(err, oauth.ErrInvalidToken) {
		t.Errorf("token of another profile: %v", err)
	}
}

func TestKeysStopWorking(t *testing.T) {
	for name, stop := range map[string]func(e *env, id string){
		"revoked": func(e *env, id string) { e.ok(e.keys.Revoke(id)) },
		"expired": func(e *env, id string) {
			_, err := e.app.DB().Update(migrations.APIKeys, dbx.Params{"expires": time.Now().Unix()}, dbx.HashExp{"id": id}).Execute()
			e.ok(err)
		},
		"password changed": func(e *env, _ string) {
			e.user.SetPassword("another password")
			e.ok(e.app.Save(e.user))
		},
		"account deleted": func(e *env, _ string) {
			e.ok(e.app.Delete(e.mine))
			e.ok(e.app.Delete(e.user))
		},
		"account may not sign in any more": func(e *env, _ string) {
			users := e.user.Collection()
			users.AuthRule = types.Pointer("verified = true")
			e.ok(e.app.Save(users))
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := start(t)
			key, info := e.key(e.user)
			e.status("/mcp", key, 200)
			stop(e, info.ID)
			e.status("/mcp", key, 401)
		})
	}
}

func TestCreateKeys(t *testing.T) {
	e := start(t)
	token := func(r *core.Record) string {
		s, err := r.NewAuthToken()
		e.ok(err)
		return s
	}
	post := func(path, token, body string, want int) string {
		e.Helper()
		res, text := e.http("POST", path, token, nil, body)
		if res.StatusCode != want {
			e.Errorf("%s %s: got %d instead of %d: %s", path, body, res.StatusCode, want, text)
		}
		return text
	}
	secret := func(text string) string {
		var out struct{ Key string }
		e.ok(json.Unmarshal([]byte(text), &out))
		return out.Key
	}
	const self, admin = "/api/mcp/keys", "/api/mcp/admin/keys"

	e.status("/mcp", secret(post(self, token(e.user), `{"name":"laptop","days":7,"scopes":["posts:read"]}`, 201)), 200)
	e.status("/mcp/admin", secret(post(self, token(e.admin), `{"name":"laptop"}`, 201)), 200)
	e.status("/mcp", secret(post(admin, token(e.admin), `{"name":"ci","profile":"users","account":"user@example.com"}`, 201)), 200)

	post(self, "", `{"name":"x"}`, 401)
	post(self, token(e.user), `{}`, 400)
	post(self, token(e.user), `{"name":"x","days":31}`, 400)
	post(self, token(e.user), `{"name":"x","days":-1}`, 400)
	post(self, token(e.user), `{"name":"x","scopes":["vault:read"]}`, 400)
	post(self, token(e.user), `{"name":"x","account":"other@example.com"}`, 400)
	post(admin, token(e.user), `{"name":"x","profile":"users","account":"user@example.com"}`, 403)
	post(admin, token(e.admin), `{"name":"x","profile":"users","account":"nobody@example.com"}`, 400)
	// This profile has apiKeyCreators: [self].
	post(admin, token(e.admin), `{"name":"x","profile":"admins","account":"admin@example.com"}`, 400)

	static, err := e.user.NewStaticAuthToken(time.Minute)
	e.ok(err)
	post(self, static, `{"name":"x"}`, 403)

	// Only the hash is stored.
	key, info := e.key(e.user)
	row, err := e.app.FindRecordById(migrations.APIKeys, info.ID)
	e.ok(err)
	raw, err := json.Marshal(row.FieldsData())
	e.ok(err)
	if strings.Contains(string(raw), key) {
		t.Error("the key is stored in plain text")
	}
}
