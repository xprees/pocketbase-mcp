package server

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/xprees/pocketbase-mcp/internal/apikeys"
	"github.com/xprees/pocketbase-mcp/internal/config"
)

const (
	clientID = "https://app.example.com/client.json"
	callback = "http://127.0.0.1:3118/callback"
)

// clientDocument answers for the app's website.
type clientDocument struct{}

func (clientDocument) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.String() != clientID {
		return nil, errors.New("unexpected request to " + r.URL.String())
	}
	raw, err := json.Marshal(map[string]any{
		"client_id": clientID, "client_name": "Test App", "application_type": "native",
		"redirect_uris": []string{"http://127.0.0.1/callback"}, "grant_types": []string{"authorization_code", "refresh_token"},
		"response_types": []string{"code"}, "token_endpoint_auth_method": "none",
	})
	return &http.Response{StatusCode: 200, Header: http.Header{}, Request: r, Body: io.NopCloser(strings.NewReader(string(raw)))}, err
}

var formAction = regexp.MustCompile(`<form id="mcp-signin" method="post" action="([^"]+)"`)

// signIn connects with the OAuth client of the MCP Go SDK, which finds
// everything from the MCP address alone. A person's part is played here.
func (e *env) signIn(path string, account *core.Record) (*client, string) {
	e.Helper()
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	person := func(_ context.Context, args *mcpauth.AuthorizationArgs) (*mcpauth.AuthorizationResult, error) {
		res, err := noRedirect.Get(args.URL)
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		page, err := io.ReadAll(res.Body)
		if err != nil {
			return nil, err
		}
		action := formAction.FindSubmatch(page)
		if action == nil {
			return nil, errors.New("no consent form: " + string(page))
		}
		token, err := account.NewAuthToken()
		if err != nil {
			return nil, err
		}
		res, err = noRedirect.PostForm(html.UnescapeString(string(action[1])), url.Values{"decision": {"approve"}, "token": {token}})
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		back, err := res.Location()
		if err != nil {
			return nil, err
		}
		q := back.Query()
		return &mcpauth.AuthorizationResult{Code: q.Get("code"), State: q.Get("state"), Iss: q.Get("iss")}, nil
	}
	h, err := mcpauth.NewAuthorizationCodeHandler(&mcpauth.AuthorizationCodeHandlerConfig{
		ClientIDMetadataDocumentConfig: &mcpauth.ClientIDMetadataDocumentConfig{URL: clientID},
		RedirectURL:                    callback, AuthorizationCodeFetcher: person,
	})
	e.ok(err)
	s, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(context.Background(),
		&mcp.StreamableClientTransport{Endpoint: e.url + path, OAuthHandler: h, DisableStandaloneSSE: true}, nil)
	e.ok(err)
	e.Cleanup(func() { _ = s.Close() })
	source, err := h.TokenSource(context.Background())
	e.ok(err)
	token, err := source.Token()
	e.ok(err)
	return &client{e, s}, token.AccessToken
}

type listed struct {
	ID, Type, Profile, Name, Prefix, LastUsed string
	Account                                   *struct{ Collection, ID string }
}

func (e *env) connections(path string, account *core.Record) []listed {
	e.Helper()
	token, err := account.NewAuthToken()
	e.ok(err)
	res, body := e.http("GET", path, token, nil, "")
	if res.StatusCode != 200 {
		e.Fatalf("%s: %d %s", path, res.StatusCode, body)
	}
	for _, bad := range []string{"hash", "tokenKey", `"key":`} {
		if strings.Contains(body, bad+`"`) || strings.Contains(strings.ToLower(body), bad+"hash") {
			e.Errorf("%s contains %s: %s", path, bad, body)
		}
	}
	var out struct{ Items []listed }
	e.ok(json.Unmarshal([]byte(body), &out))
	return out.Items
}

func TestSignInAndDisconnect(t *testing.T) {
	e := startAt(t, "local")
	c, userToken := e.signIn("/mcp", e.user)
	if n := c.must("list_posts", nil)["totalItems"]; n != 1.0 {
		t.Errorf("sees %v posts instead of 1", n)
	}
	_, staffToken := e.signIn("/mcp/staff", e.staff)
	key, info := e.key(e.user)

	// Every credential works at its own profile only.
	for _, tt := range []struct {
		path, token string
		want        int
	}{
		{"/mcp", userToken, 200}, {"/mcp", key, 200}, {"/mcp/staff", staffToken, 200},
		{"/mcp", staffToken, 401}, {"/mcp/staff", userToken, 401}, {"/mcp/staff", key, 401}, {"/mcp/admin", userToken, 401}, {"/mcp/admin", staffToken, 401},
	} {
		if res, body := e.http("POST", tt.path, tt.token, nil, listCall); res.StatusCode != tt.want {
			t.Errorf("%s: got %d instead of %d: %s", tt.path, res.StatusCode, tt.want, body)
		}
	}
	// None of them is a PocketBase sign-in.
	for _, token := range []string{userToken, staffToken, key} {
		for _, path := range []string{"/api/mcp/connections", "/api/mcp/admin/connections", "/api/collections/posts/records"} {
			if res, _ := e.http("GET", path, token, nil, ""); res.StatusCode != 401 {
				t.Errorf("%s accepts an MCP credential: %d", path, res.StatusCode)
			}
		}
	}

	const own, admin = "/api/mcp/connections", "/api/mcp/admin/connections"
	mine := e.connections(own, e.user)
	if len(mine) != 2 || mine[0].Account != nil || mine[0].LastUsed == "" {
		t.Fatalf("own connections: %+v", mine)
	}
	if got := e.connections(own, e.other); len(got) != 0 {
		t.Errorf("someone else sees %+v", got)
	}
	for query, want := range map[string]int{
		"": 3, "?profile=users": 2, "?profile=staff": 1, "?account=user@example.com": 2, "?account=" + e.user.Id: 2,
		"?account=nobody@example.com": 0, "?app=test+app": 2, "?app=" + url.QueryEscape(clientID): 2, "?app=test&profile=staff": 1,
	} {
		if got := e.connections(admin+query, e.admin); len(got) != want || want > 0 && got[0].Account == nil {
			t.Errorf("%q: got %+v, want %d", query, got, want)
		}
	}

	remove := func(path string, who *core.Record, id string, want int) {
		t.Helper()
		token, err := who.NewAuthToken()
		e.ok(err)
		if res, body := e.http("DELETE", path+"/"+id, token, nil, ""); res.StatusCode != want {
			t.Errorf("DELETE %s: got %d instead of %d: %s", path, res.StatusCode, want, body)
		}
	}
	app := mine[0].ID
	if mine[0].Type != "app" {
		app = mine[1].ID
	}
	remove(own, e.other, app, 404)
	remove(own, e.other, info.ID, 404)
	remove(admin, e.user, app, 403)
	e.status200("/mcp", userToken)
	remove(own, e.user, app, 204)
	if res, _ := e.http("POST", "/mcp", userToken, nil, listCall); res.StatusCode != 401 {
		t.Errorf("a disconnected app still works: %d", res.StatusCode)
	}
	e.status200("/mcp", key)
	remove(admin, e.admin, info.ID, 204)
	if res, _ := e.http("POST", "/mcp", key, nil, listCall); res.StatusCode != 401 {
		t.Errorf("a revoked key still works: %d", res.StatusCode)
	}
	remove(own, e.user, app, 404)
	remove(admin, e.admin, "nope", 404)
	if got := e.connections(own, e.user); len(got) != 0 {
		t.Errorf("still listed: %+v", got)
	}
}

func (e *env) status200(path, token string) {
	e.Helper()
	if res, body := e.http("POST", path, token, nil, listCall); res.StatusCode != 200 {
		e.Errorf("%s: %d %s", path, res.StatusCode, body)
	}
}

func TestDeadConnectionsAreNotListed(t *testing.T) {
	e := startAt(t, "local")
	e.signIn("/mcp", e.user)
	_, _, err := e.keys.Create(apikeys.Request{Account: e.user, Creator: config.CreatorSelf, Name: "x"})
	e.ok(err)
	e.user.SetPassword("another password")
	e.ok(e.app.Save(e.user))
	if got := e.connections("/api/mcp/connections", e.user); len(got) != 0 {
		t.Errorf("own: %+v", got)
	}
	if got := e.connections("/api/mcp/admin/connections", e.admin); len(got) != 0 {
		t.Errorf("all: %+v", got)
	}
}

func TestPages(t *testing.T) {
	e := start(t)
	for path, want := range map[string]int{
		"/api/mcp/apps/users": 200, "/api/mcp/apps/admins": 200, "/api/mcp/apps/nope": 404, "/api/mcp/apps": 404, "/api/mcp/ui-preview/connections": 404,
	} {
		res, body := e.http("GET", path, "", nil, "")
		if res.StatusCode != want {
			t.Errorf("%s: got %d instead of %d", path, res.StatusCode, want)
		}
		if want == 200 && (!strings.Contains(res.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") || !strings.Contains(body, "https://pb.example.com/mcp")) {
			t.Errorf("%s: %v", path, res.Header)
		}
	}
}
