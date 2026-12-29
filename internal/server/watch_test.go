package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/xprees/pocketbase-mcp/internal/migrations"
)

// audited waits until n entries are saved, and returns them by tool name.
func (e *env) audited(n int) map[string]*core.Record {
	e.Helper()
	var rows []*core.Record
	for range 100 {
		var err error
		rows, err = e.app.FindRecordsByFilter(migrations.Audit, "id != ''", "created", 0, 0)
		e.ok(err)
		if len(rows) >= n {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(rows) != n {
		e.Fatalf("%d audit entries, want %d", len(rows), n)
	}
	out := map[string]*core.Record{}
	for _, row := range rows {
		out[row.GetString("name")] = row
	}
	return out
}

func TestAudit(t *testing.T) {
	config := strings.Replace(testConfig, "    collections: &collections\n", "    resources: [my_posts]\n    collections: &collections\n", 1)
	e := startWith(t, "", config, "testdata/hooks")
	secret, key := e.key(e.user)
	c := e.connect("/mcp", secret, nil)
	c.tools() // not a call
	created := c.must("create_posts", map[string]any{"title": "private-title", "author": e.user.Id})["id"]
	c.must("view_posts", map[string]any{"id": e.mine.Id})
	c.must("list_posts", map[string]any{"filter": `title = "private-title"`})
	c.refused("update_posts", map[string]any{"id": e.their.Id, "changes": map[string]any{"title": "private-title"}})
	c.refused("list_vault", nil)
	if _, err := c.s.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "pb://stats/posts/draft"}); err != nil {
		t.Fatal(err)
	}

	rows := e.audited(6)
	for name, want := range map[string][4]string{
		"create_posts": {"tool", "posts", created.(string), migrations.AuditOK},
		"view_posts":   {"tool", "posts", e.mine.Id, migrations.AuditOK},
		"list_posts":   {"tool", "posts", "", migrations.AuditOK},
		"update_posts": {"tool", "posts", e.their.Id, migrations.AuditFailed},
		"list_vault":   {"tool", "", "", migrations.AuditUnknown},
		"my_posts":     {"resource", "", "", migrations.AuditOK},
	} {
		row := rows[name]
		if row == nil {
			t.Errorf("%s is missing", name)
			continue
		}
		got := [4]string{row.GetString("kind"), row.GetString("collection"), row.GetString("record"), row.GetString("outcome")}
		if got != want {
			t.Errorf("%s: got %v, want %v", name, got, want)
		}
		if row.GetString("profile") != "users" || row.GetString("recordRef") != e.user.Id || row.GetString("connection") != key.ID || row.GetString("app") != "test" {
			t.Errorf("%s: wrong caller: %v", name, row.PublicExport())
		}
		raw, err := json.Marshal(row.FieldsData())
		e.ok(err)
		if strings.Contains(string(raw), "private-title") || strings.Contains(string(raw), secret) {
			t.Errorf("%s: the entry holds input or a secret: %s", name, raw)
		}
	}

	// Old entries go, new ones stay.
	old := rows["list_posts"].Id
	_, err := e.app.DB().NewQuery("UPDATE _mcpAudit SET created = '2020-01-01 00:00:00.000Z' WHERE id = '" + old + "'").Execute()
	e.ok(err)
	for _, job := range e.app.Cron().Jobs() {
		if job.Id() == "__mcpAuditCleanup__" {
			job.Run()
		}
	}
	if e.audited(5)["list_posts"] != nil {
		t.Error("an old entry is still there")
	}
}

func TestRateLimit(t *testing.T) {
	config := strings.Replace(testConfig, "    path: /mcp\n", "    path: /mcp\n    rateLimit: 10\n", 1)
	e := startWith(t, "", config, "")
	first, _ := e.key(e.user)
	second, _ := e.key(e.user)
	c := e.connect("/mcp", first, nil)
	worked, refused := 0, 0
	for range 20 {
		text, ok := c.call("list_posts", nil)
		switch {
		case ok:
			worked++
		case text == tooMany:
			refused++
		default:
			t.Fatal(text)
		}
	}
	// Connecting uses some, and a slow machine earns a few back.
	if worked < 5 || worked > 14 || refused == 0 {
		t.Errorf("%d calls worked and %d were refused", worked, refused)
	}
	if _, err := c.s.ListTools(context.Background(), nil); err == nil {
		t.Error("other requests are not limited")
	}
	// Another connection has its own limit.
	if _, ok := e.connect("/mcp", second, nil).call("list_posts", nil); !ok {
		t.Error("the limit is shared between connections")
	}
	time.Sleep(3 * time.Second)
	n, err := e.app.CountRecords(migrations.Audit)
	e.ok(err)
	if n != int64(worked)+2 { // one entry for all refusals, one for the other key
		t.Errorf("%d audit entries for %d calls that worked", n, worked)
	}
}

func TestRequestSize(t *testing.T) {
	e := start(t)
	key, _ := e.key(e.user)
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"create_logs","arguments":{"line":"` + strings.Repeat("x", maxRequest) + `"}}}`
	req, err := http.NewRequest(http.MethodPost, e.url+"/mcp", strings.NewReader(body))
	e.ok(err)
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	res, err := http.DefaultClient.Do(req)
	e.ok(err)
	res.Body.Close()
	if res.StatusCode < 400 {
		t.Errorf("a request of over 2 MB got %d", res.StatusCode)
	}
}
