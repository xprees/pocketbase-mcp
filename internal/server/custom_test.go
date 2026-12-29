package server

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/plugins/jsvm"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/xprees/pocketbase-mcp/internal/config"
	"github.com/xprees/pocketbase-mcp/internal/custom"
	"github.com/xprees/pocketbase-mcp/internal/dispatch"
	"github.com/xprees/pocketbase-mcp/internal/migrations"
)

const customConfig = `version: 1
publicUrl: https://pb.example.com
profiles:
  users:
    path: /mcp
    authCollection: users
    auth: { apiKeys: true }
    collections:
      totals: { operations: [view], hiddenFields: [note] }
    tools: &tools
      - rename_post
      - misbehave
      - count_posts
      - other_job
      - name: write_log
        description: Writes a line.
        cron: writeLog
        scope: test:cron
      - name: order
        description: Orders something.
        route: POST /api/shop/{id}/order
        scope: shop:order
        destructive: true
        input:
          type: object
          properties: { id: { type: [string, integer] }, amount: { type: integer } }
          required: [id]
      - name: search
        description: Searches.
        route: GET /api/shop/search
        scope: shop:read
        readOnly: true
        input:
          type: object
          properties: { q: { type: string }, tags: { type: array }, max: { type: number } }
    resources: &resources
      - my_posts
      - motto
      - name: post_totals
        description: Posts per author.
        view: totals
        scope: posts:totals
        maxRows: 1
        cacheSeconds: 5
  admins:
    path: /mcp/admin
    authCollection: _superusers
    auth: { apiKeys: true }
    tools: *tools
    resources: *resources
  staff:
    path: /mcp/staff
    authCollection: staff
    auth: { apiKeys: true }
    tools: [rename_post]
`

func startCustom(t *testing.T) *env { return startWith(t, "", customConfig, "testdata/hooks") }

func (e *env) as(path string, account *core.Record, scopes ...string) *client {
	e.Helper()
	key, _ := e.key(account, scopes...)
	return e.connect(path, key, nil)
}

func TestCustomTools(t *testing.T) {
	e := startCustom(t)
	c, admin := e.as("/mcp", e.user), e.as("/mcp/admin", e.admin)
	want := []string{"count_posts", "get_job_status", "misbehave", "my_posts", "order", "other_job", "post_totals", "rename_post", "search", "view_totals", "write_log"}
	if got := c.tools(); !slices.Equal(got, want) {
		t.Errorf("tools: %v", got)
	}
	if got := e.as("/mcp/staff", e.staff).tools(); !slices.Equal(got, []string{"rename_post"}) {
		t.Errorf("staff: %v", got)
	}
	if got := e.as("/mcp", e.user, "posts:rename").tools(); !slices.Equal(got, []string{"rename_post"}) {
		t.Errorf("one scope: %v", got)
	}
	c.refused("unlisted", nil)

	args := func(post *core.Record, title string) map[string]any {
		return map[string]any{"id": post.Id, "title": title}
	}
	if got := c.must("rename_post", args(e.mine, "new")); got["by"] != e.user.Id {
		t.Errorf("wrong caller: %v", got)
	}
	c.refused("rename_post", args(e.their, "new"))
	c.refused("rename_post", args(e.mine, strings.Repeat("x", 21)))
	c.refused("rename_post", map[string]any{"id": e.mine.Id})
	c.refused("rename_post", map[string]any{"id": e.mine.Id, "title": "x", "extra": 1})
	e.as("/mcp", e.user, "test:run").refused("rename_post", args(e.mine, "x"))
	if got := admin.must("rename_post", args(e.their, "by admin")); got["by"] != e.admin.Id {
		t.Errorf("wrong caller: %v", got)
	}
}

func TestCustomToolResults(t *testing.T) {
	c := func() *client { e := startCustom(t); return e.as("/mcp", e.user) }()
	for how, want := range map[string]struct {
		ok   bool
		text string
	}{
		"":        {true, `{"fine":true}`},
		"text":    {true, "plain text"},
		"list":    {true, "[1,2]"},
		"nothing": {true, `{"ok":true}`},
		"refuse":  {false, "Not today. title: Too odd"},
		"crash":   {false, "Something went wrong"},
		"server":  {false, "Internal error."},
		"missing": {false, "wasn't found"},
		"large":   {false, "too large"},
		"loop":    {false, "too long"},
	} {
		text, ok := c.call("misbehave", map[string]any{"how": how})
		if ok != want.ok || !strings.Contains(text, want.text) || strings.Contains(text, "secret") {
			t.Errorf("%q: %v %.200s", how, ok, text)
		}
		// The next handler gets the same JS runtime.
		if text, ok := c.call("misbehave", nil); !ok {
			t.Errorf("after %q: %s", how, text)
		}
	}
}

func TestInternalRoutesRefuseDirectCalls(t *testing.T) {
	e := startCustom(t)
	key, _ := e.key(e.admin)
	token, err := e.admin.NewAuthToken()
	e.ok(err)
	for _, name := range []string{"rename_post", "count_posts", "my_posts", "unlisted"} {
		for _, auth := range []string{"", token} {
			if res, body := e.http("POST", "/api/mcp/internal/"+name, auth, nil, "{}"); res.StatusCode != 404 {
				t.Errorf("%s: %d %s", name, res.StatusCode, body)
			}
		}
		if res, _ := e.http("POST", "/api/mcp/internal/"+name, key, nil, "{}"); res.StatusCode != 401 && res.StatusCode != 404 {
			t.Errorf("%s with a key: %d", name, res.StatusCode)
		}
	}
	if res, body := e.http("POST", "/api/mcp/cron", token, nil, `{"id":"writeLog"}`); res.StatusCode != 404 {
		t.Errorf("cron: %d %s", res.StatusCode, body)
	}
}

func (c *client) wait(id any, state string) map[string]any {
	c.Helper()
	for range 400 {
		if got := c.must("get_job_status", map[string]any{"id": id}); got["state"] == state {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
	c.Fatalf("the job is not %s: %v", state, c.must("get_job_status", map[string]any{"id": id}))
	return nil
}

func TestJobs(t *testing.T) {
	e := startCustom(t)
	c, other := e.as("/mcp", e.user), e.as("/mcp", e.other)
	job := c.must("count_posts", map[string]any{"until": "go", "words": []string{"ab", "c"}})
	id := job["id"]
	for range 400 {
		if c.must("get_job_status", map[string]any{"id": id})["progress"] == 40.0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := c.wait(id, "running"); got["progress"] != 40.0 || got["message"] != "Counting" {
		t.Errorf("progress: %v", got)
	}
	other.refused("count_posts", nil) // one at a time, whoever asks
	other.refused("get_job_status", map[string]any{"id": id})
	e.as("/mcp/admin", e.admin).refused("get_job_status", map[string]any{"id": id})
	e.as("/mcp", e.user, "test:run").refused("get_job_status", map[string]any{"id": id})
	e.as("/mcp", e.user, "test:other").refused("get_job_status", map[string]any{"id": id})
	c.refused("get_job_status", map[string]any{"id": "nope"})
	c.wait(c.must("other_job", nil)["id"], "succeeded")

	e.add("logs", map[string]any{"line": "go"})
	got := c.wait(id, "succeeded")
	result, _ := got["result"].(map[string]any)
	if result["total"] != 5.0 || result["by"] != e.user.Id || got["finished"] == "" {
		t.Errorf("result: %v", got)
	}
	other.refused("get_job_status", map[string]any{"id": id})

	for until, want := range map[string]string{"fail": "Could not count.", "crash": "Something went wrong"} {
		got := c.wait(c.must("count_posts", map[string]any{"until": until})["id"], "failed")
		if text, _ := got["error"].(string); !strings.Contains(text, want) {
			t.Errorf("%s: %v", until, got)
		}
	}
	c.refused("count_posts", map[string]any{"words": "x"})
}

func TestRestartEndsJobs(t *testing.T) {
	e := startCustom(t)
	row := e.add(migrations.Jobs, map[string]any{
		"name": "count_posts", "profile": "users", "state": "running", "collectionRef": e.user.Collection().Id, "recordRef": e.user.Id,
	})
	_, err := custom.NewJobs(e.app, dispatch.New(e.app))
	e.ok(err)
	if got := e.as("/mcp", e.user).wait(row.Id, "failed"); !strings.Contains(got["error"].(string), "restarted") {
		t.Errorf("got %v", got)
	}

	old := e.add(migrations.Jobs, map[string]any{"name": "x", "state": "failed", "finished": time.Now().Add(-8 * 24 * time.Hour)})
	for _, job := range e.app.Cron().Jobs() {
		if job.Id() == "__mcpJobsCleanup__" {
			job.Run()
		}
	}
	if _, err := e.app.FindRecordById(migrations.Jobs, old.Id); err == nil {
		t.Error("an old job is still there")
	}
	if _, err := e.app.FindRecordById(migrations.Jobs, row.Id); err != nil {
		t.Error("a new job was removed")
	}
}

func TestCronTool(t *testing.T) {
	e := startCustom(t)
	c := e.as("/mcp", e.user)
	if got := c.must("write_log", nil); got["started"] != true {
		t.Errorf("got %v", got)
	}
	c.refused("write_log", nil)
	c.refused("write_log", map[string]any{"x": 1})
	time.Sleep(600 * time.Millisecond)
	if n, err := e.app.CountRecords("logs", dbx.HashExp{"line": "from cron"}); err != nil || n != 1 {
		t.Errorf("ran %d times: %v", n, err)
	}
	c.must("write_log", nil)
}

func TestCronToolRespectsSuperuserIPs(t *testing.T) {
	e := startCustom(t)
	// Before the first request: PocketBase logs a request after answering it, and
	// reads its settings then without a lock.
	settings := e.app.Settings()
	settings.SuperuserIPs = []string{"10.9.9.9"}
	e.ok(e.app.Save(settings))
	c := e.as("/mcp/admin", e.admin)
	c.refused("write_log", nil)
	c.refused("search", nil)
	time.Sleep(100 * time.Millisecond)
	if n, err := e.app.CountRecords("logs", dbx.HashExp{"line": "from cron"}); err != nil || n != 0 {
		t.Errorf("ran %d times: %v", n, err)
	}
	e.as("/mcp", e.user).must("write_log", nil)
}

// The token of an internal request would work for the whole API.
func TestHandlersDoNotSeeTheToken(t *testing.T) {
	e := startCustom(t)
	c := e.as("/mcp/admin", e.admin)
	for name, args := range map[string]map[string]any{"misbehave": {"how": "headers"}, "search": nil} {
		got, ok := c.call(name, args)
		if !ok || strings.Contains(got, "eyJ") || strings.Contains(strings.ToLower(got), "authorization\"") || !strings.Contains(got, "user_agent") {
			t.Errorf("%s: %s", name, got)
		}
	}
}

func TestRouteTools(t *testing.T) {
	e := startCustom(t)
	c := e.as("/mcp", e.user)
	got := c.must("order", map[string]any{"id": "a b&c", "amount": 2})
	body, _ := got["body"].(map[string]any)
	if got["id"] != "a b&c" || got["by"] != e.user.Id || body["amount"] != 2.0 || len(body) != 1 {
		t.Errorf("got %v", got)
	}
	if got := c.must("order", map[string]any{"id": 1000000}); got["id"] != "1000000" {
		t.Errorf("got %v", got)
	}
	for _, id := range []string{"", ".", "..", "a/b", "../../mcp/keys", "a%2Fb", "a?b", "a#b", `a\b`} {
		c.refused("order", map[string]any{"id": id})
	}
	// This value selects a more specific route, which is not a tool.
	c.refused("order", map[string]any{"id": "everything"})
	c.refused("order", map[string]any{"id": "x", "price": 1})
	q, _ := c.must("search", map[string]any{"q": "a&b=c", "max": 1.5})["query"].(map[string]any)
	if q["q"] != "a&b=c" || q["max"] != "1.5" {
		t.Errorf("got %v", q)
	}
}

func TestResources(t *testing.T) {
	e := startCustom(t)
	ctx := context.Background()
	c, other := e.as("/mcp", e.user), e.as("/mcp", e.other)
	list, err := c.s.ListResources(ctx, nil)
	e.ok(err)
	templates, err := c.s.ListResourceTemplates(ctx, nil)
	e.ok(err)
	if len(list.Resources) != 2 || len(templates.ResourceTemplates) != 1 || list.CacheScope != "private" {
		t.Errorf("listed: %+v %+v", list, templates)
	}
	read := func(c *client, uri string) *mcp.ReadResourceResult {
		t.Helper()
		res, err := c.s.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
		e.ok(err)
		return res
	}
	res := read(c, "pb://stats/posts/draft")
	stats := map[string]any{}
	e.ok(json.Unmarshal([]byte(res.Contents[0].Text), &stats))
	if stats["total"] != 1.0 || stats["status"] != "draft" || len(stats) != 2 || res.CacheScope != "private" || res.TTLMs != 60_000 || res.Contents[0].MIMEType != "application/json" {
		t.Errorf("got %+v %+v", res, res.Contents[0])
	}
	if got := read(c, "pb://stats/posts/a%20b%2Fc").Contents[0].Text; !strings.Contains(got, `"a b/c"`) {
		t.Errorf("got %s", got)
	}
	if got := c.must("my_posts", map[string]any{"status": "draft"}); got["total"] != 1.0 {
		t.Errorf("as a tool: %v", got)
	}
	if res := read(c, "pb://motto"); res.Contents[0].Text != "Ship it" || res.CacheScope != "public" || res.Contents[0].MIMEType != "text/plain" {
		t.Errorf("got %+v", res)
	}

	// The view's own rule applies, and what is hidden in the collection stays hidden.
	for _, tt := range []struct {
		c  *client
		id string
	}{{c, e.user.Id}, {other, e.other.Id}} {
		text := read(tt.c, "pb://views/totals").Contents[0].Text
		if !strings.Contains(text, tt.id) || !strings.Contains(text, `"total":1}`) || strings.Contains(text, "note") {
			t.Errorf("got %s", text)
		}
	}
	admin := e.as("/mcp/admin", e.admin).must("post_totals", nil)
	if items, _ := admin["items"].([]any); len(items) != 1 || admin["total"] != 2.0 {
		t.Errorf("maxRows: %v", admin)
	}

	limited := e.as("/mcp", e.user, "posts:totals")
	for _, tt := range []struct {
		c   *client
		uri string
	}{
		{c, "pb://stats/posts/deleted"}, {c, "pb://stats/posts/"}, {c, "pb://stats/posts/draft/x"}, {c, "pb://nope"}, {c, "pb://views/posts"},
		{limited, "pb://stats/posts/draft"}, {limited, "pb://motto"},
	} {
		_, err := tt.c.s.ReadResource(ctx, &mcp.ReadResourceParams{URI: tt.uri})
		var rpc *jsonrpc.Error
		if !errors.As(err, &rpc) || rpc.Code != jsonrpc.CodeInvalidParams {
			t.Errorf("%s: %v", tt.uri, err)
		}
	}
	if got := limited.tools(); !slices.Equal(got, []string{"post_totals"}) {
		t.Errorf("limited: %v", got)
	}
	if e.as("/mcp/staff", e.staff).s.InitializeResult().Capabilities.Resources != nil {
		t.Error("a profile without resources says that it has some")
	}
}

func TestCustomScopesReachSignIn(t *testing.T) {
	e := startCustom(t)
	_, body := e.http("GET", "/.well-known/oauth-protected-resource/mcp/staff", "", nil, "")
	var meta struct {
		Scopes []string `json:"scopes_supported"`
	}
	e.ok(json.Unmarshal([]byte(body), &meta))
	if !slices.Equal(meta.Scopes, []string{"posts:rename"}) {
		t.Errorf("got %s", body)
	}
}

// Mistakes that stop startup.
func TestInvalidCustomConfig(t *testing.T) {
	schema, err := os.ReadFile("../../mcp.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	reg := custom.NewRegistry()
	noop := func(*core.RequestEvent) error { return nil }
	for _, d := range []*custom.Def{
		{Kind: custom.KindTool, Name: "tool", Description: "x", Scope: "a:b", Handler: noop},
		{Kind: custom.KindTool, Name: "list_posts", Description: "x", Scope: "a:b", Handler: noop},
		{Kind: custom.KindResource, Name: "res", Description: "x", Scope: "a:b", URI: "pb://views/v", Handler: noop},
	} {
		if err := reg.Add(d); err != nil {
			t.Fatal(err)
		}
	}
	base := "version: 1\npublicUrl: https://x.example.com\nprofiles:\n  p:\n    path: /mcp\n    authCollection: users\n    auth: { apiKeys: true }\n    collections: { posts: { operations: [list] } }\n"
	route := func(route, props string) string {
		return "    tools: [{ name: r, description: x, scope: 'a:b', route: '" + route + "', input: { type: object, required: [id], properties: { " + props + " } } }]"
	}
	for name, tt := range map[string]struct{ text, want string }{
		"unknown tool":        {"    tools: [nope]", "tools.nope"},
		"unknown resource":    {"    resources: [nope]", "resources.nope"},
		"tool twice":          {"    tools: [tool, tool]", "tools.tool"},
		"resource as tool":    {"    tools: [res]", "tools.res"},
		"tool as resource":    {"    resources: [tool]", "resources.tool"},
		"name of record tool": {"    tools: [list_posts]", "tools.list_posts"},
		"name from code":      {"    tools: [{ name: tool, description: x, scope: 'a:b', cron: x }]", "tools.tool"},
		"built-in name":       {"    tools: [{ name: get_job_status, description: x, scope: 'a:b', cron: x }]", "get_job_status"},
		"same address":        {"    resources: [res, { name: v, description: x, scope: 'a:b', view: v }]", "pb://views/v"},
		"input not an object": {"    tools: [{ name: r, description: x, scope: 'a:b', route: GET /x, input: { type: string } }]", "tools.r.input"},
		"contradiction":       {"    tools: [{ name: r, description: x, scope: 'a:b', route: GET /x, readOnly: true, destructive: true }]", "tools.r"},
		"keys endpoint":       {route("POST /api/mcp/keys", "id: {}"), "tools.r.route"},
		"MCP endpoint":        {route("POST /mcp", "id: {}"), "tools.r.route"},
		"superusers":          {route("GET /api/collections/_superusers/records", "id: {}"), "tools.r.route"},
		"settings":            {route("GET /api/settings", "id: {}"), "tools.r.route"},
		"dashboard":           {route("GET /_/", "id: {}"), "tools.r.route"},
		"double slash":        {route("POST /api//mcp/keys", "id: {}"), "tools.r.route"},
		"dots":                {route("POST /api/x/../mcp/keys", "id: {}"), "tools.r.route"},
		"escaped":             {route("POST /api/%6dcp/keys", "id: {}"), "tools.r.route"},
		"missing parameter":   {route("GET /x/{nope}", "id: {}"), "{nope}"},
		"optional parameter":  {route("GET /x/{other}", "id: {}, other: {}"), "{other}"},
		"wildcard":            {route("GET /x/{id...}", "id: {}"), "tools.r.route"},
		"part of a segment":   {route("GET /x/a-{id}", "id: {}"), "tools.r.route"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := config.Parse([]byte(base+tt.text), schema, "")
			if err == nil {
				err = reg.Resolve(cfg)
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("got %v", err)
			}
		})
	}

	if cfg, err := config.Parse([]byte(base+route("GET /x/{id}", "id: {}")), schema, ""); err != nil || reg.Resolve(cfg) != nil {
		t.Errorf("a correct route is refused: %v", err)
	}
}

func TestMissingRouteOrCronStopsStartup(t *testing.T) {
	for name, tool := range map[string]string{"cron": "cron: nope", "route": "route: GET /api/nope"} {
		t.Run(name, func(t *testing.T) {
			text := strings.Replace(customConfig, "cron: writeLog", tool, 1)
			e := &env{T: t, app: core.NewBaseApp(core.BaseAppConfig{DataDir: t.TempDir()})}
			reg := custom.NewRegistry()
			e.ok(jsvm.Register(e.app, jsvm.Config{HooksDir: "testdata/hooks", MigrationsDir: t.TempDir(), OnInit: reg.BindJS}))
			e.ok(e.app.Bootstrap())
			defer func() { _ = e.app.ResetBootstrapState() }()
			schema, err := os.ReadFile("../../mcp.schema.json")
			e.ok(err)
			cfg, err := config.Parse([]byte(text), schema, "")
			e.ok(err)
			e.ok(reg.Resolve(cfg))
			r, err := apis.NewRouter(e.app)
			e.ok(err)
			err = custom.CheckRoutes(&core.ServeEvent{App: e.app, Router: r}, cfg)
			if err == nil || !strings.Contains(err.Error(), "tools.write_log."+name) {
				t.Errorf("got %v", err)
			}
		})
	}
}

func TestInvalidDefinitions(t *testing.T) {
	const f = ", (e) => {})"
	for name, tt := range map[string]struct{ js, want string }{
		"no name":            {`mcpTool({ description: "x", scope: "a:b" }` + f, "name"},
		"no description":     {`mcpTool({ name: "x", scope: "a:b" }` + f, "description"},
		"no scope":           {`mcpTool({ name: "x", description: "x" }` + f, "scope"},
		"unknown option":     {`mcpTool({ name: "x", description: "x", scope: "a:b", inputs: {} }` + f, "inputs"},
		"no handler":         {`mcpTool({ name: "x", description: "x", scope: "a:b" })`, "function"},
		"bad schema":         {`mcpTool({ name: "x", description: "x", scope: "a:b", input: { type: "string" } }` + f, "input"},
		"too slow":           {`mcpTool({ name: "x", description: "x", scope: "a:b", timeoutSeconds: 1000 }` + f, "timeout"},
		"twice":              {`for (const n of [1, 2]) mcpTool({ name: "x", description: "x", scope: "a:b" }` + f, "already"},
		"job and tool":       {`mcpJob({ name: "x", description: "x", scope: "a:b" }` + f + `; mcpTool({ name: "x", description: "x", scope: "a:b" }` + f, "already"},
		"no address":         {`mcpResource({ name: "x", description: "x", scope: "a:b" }` + f, "uri"},
		"unknown parameter":  {`mcpResource({ name: "x", description: "x", scope: "a:b", uri: "pb://x/{a}" }` + f, "{a}"},
		"parameter not used": {`mcpResource({ name: "x", description: "x", scope: "a:b", uri: "pb://x", params: { a: { type: "string" } } }` + f, `"a"`},
		"bad cache scope":    {`mcpResource({ name: "x", description: "x", scope: "a:b", uri: "pb://x", cacheScope: "all" }` + f, "cacheScope"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "a.pb.js"), []byte(tt.js), 0o600); err != nil {
				t.Fatal(err)
			}
			defer func() {
				v := recover()
				err, _ := v.(error)
				if err == nil || !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), "a.pb.js") {
					t.Errorf("got %v", v)
				}
			}()
			app := core.NewBaseApp(core.BaseAppConfig{DataDir: t.TempDir()})
			_ = jsvm.Register(app, jsvm.Config{HooksDir: dir, MigrationsDir: t.TempDir(), OnInit: custom.NewRegistry().BindJS})
		})
	}
}
