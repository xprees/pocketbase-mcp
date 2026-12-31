// Package oauthtest holds the tests that every oauth.AuthServer must pass.
// They use only HTTP and the interface, so they do not depend on a library.
package oauthtest

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	_ "ganigeorgiev.com/pocketbase/pocketbase/migrations"

	_ "github.com/xprees/pocketbase-mcp/internal/migrations"
	"github.com/xprees/pocketbase-mcp/internal/oauth"
)

const (
	issuer   = "https://pb.example.com"
	clientID = "https://app.example.com/oauth/client.json"
	callback = "http://localhost:3118/callback"
	webBack  = "https://app.example.com/callback"
	verifier = "a-verifier-that-is-long-enough-for-the-pkce-rules-1234567890"
	password = "1234567890"
)

// New creates the server under test.
type New func(oauth.Config) (oauth.AuthServer, error)

// Env is a PocketBase app with the server under test mounted on it.
type Env struct {
	t      *testing.T
	App    core.App
	Server oauth.AuthServer
	Config oauth.Config
	User   *core.Record // in "users"
	Admin  *core.Record // in "_superusers"
	URL    string       // where the test server listens

	client  *http.Client
	ui      *fakeUI
	fetched *fetcher
}

type fakeUI struct {
	mu   sync.Mutex
	last oauth.ConsentRequest
}

func (u *fakeUI) Consent(w http.ResponseWriter, _ *http.Request, c oauth.ConsentRequest) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.last = c
	_, err := io.WriteString(w, "consent page")
	return err
}

func (u *fakeUI) Error(w http.ResponseWriter, _ *http.Request, status int, message string) error {
	w.WriteHeader(status)
	_, err := io.WriteString(w, "error page: "+message)
	return err
}

// fetcher answers the server's outgoing requests and remembers them.
type fetcher struct {
	mu   sync.Mutex
	docs map[string]map[string]any
	urls []string
}

func (f *fetcher) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.urls = append(f.urls, r.URL.String())
	res := &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}, Request: r, Body: http.NoBody}
	if doc, ok := f.docs[r.URL.String()]; ok {
		raw, err := json.Marshal(doc)
		if err != nil {
			return nil, err
		}
		res.StatusCode, res.Body = http.StatusOK, io.NopCloser(strings.NewReader(string(raw)))
	}
	return res, nil
}

func (f *fetcher) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.urls)
}

func document(id string, changes map[string]any) map[string]any {
	doc := map[string]any{
		"client_id": id, "client_name": "Test App", "application_type": "native",
		"redirect_uris":  []string{"http://localhost/callback", "http://127.0.0.1/callback", webBack},
		"grant_types":    []string{"authorization_code", "refresh_token"},
		"response_types": []string{"code"}, "token_endpoint_auth_method": "none",
	}
	maps.Copy(doc, changes)
	return doc
}

// NewEnv starts a server. change may adjust the config first.
func NewEnv(t *testing.T, create New, change func(*oauth.Config)) *Env {
	t.Helper()
	app := core.NewBaseApp(core.BaseAppConfig{DataDir: t.TempDir()})
	ok(t, app.Bootstrap())
	ok(t, app.RunAllMigrations())
	t.Cleanup(func() { _ = app.ResetBootstrapState() })

	e := &Env{t: t, App: app, ui: &fakeUI{}, fetched: &fetcher{docs: map[string]map[string]any{clientID: document(clientID, nil)}}}
	e.User = e.NewAccount("users", "user@example.com")
	e.Admin = e.NewAccount(core.CollectionNameSuperusers, "admin@example.com")
	e.Config = oauth.Config{
		App: app, Issuer: issuer, UI: e.ui, HTTPClient: &http.Client{Transport: e.fetched},
		Profiles: []oauth.Profile{
			{Name: "users", Resource: issuer + "/mcp", AuthCollection: "users", Scopes: []string{"posts:read", "posts:write"}},
			{Name: "admins", Resource: issuer + "/mcp/admin", AuthCollection: core.CollectionNameSuperusers, Scopes: []string{"posts:read", "posts:delete"}},
		},
	}
	if change != nil {
		change(&e.Config)
	}
	server, err := create(e.Config)
	ok(t, err)
	e.Server = server

	r, err := apis.NewRouter(app)
	ok(t, err)
	ok(t, server.Mount(r))
	mux, err := r.BuildMux()
	ok(t, err)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	e.URL = srv.URL
	e.client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return e
}

func (e *Env) NewAccount(collection, email string) *core.Record {
	e.t.Helper()
	c, err := e.App.FindCollectionByNameOrId(collection)
	ok(e.t, err)
	r := core.NewRecord(c)
	r.SetEmail(email)
	r.SetPassword(password)
	ok(e.t, e.App.Save(r))
	return r
}

type answer struct {
	status   int
	body     string
	location *url.URL
	json     map[string]any
}

func (e *Env) read(res *http.Response, err error) answer {
	e.t.Helper()
	ok(e.t, err)
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	ok(e.t, err)
	a := answer{status: res.StatusCode, body: string(raw), location: &url.URL{}}
	if l := res.Header.Get("Location"); l != "" {
		a.location, err = url.Parse(l)
		ok(e.t, err)
	}
	_ = json.Unmarshal(raw, &a.json)
	return a
}

// authorize opens the consent page. An empty value in changes removes a parameter.
func (e *Env) authorize(resource string, changes map[string]string) answer {
	e.t.Helper()
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"client_id": {clientID}, "redirect_uri": {callback}, "response_type": {"code"}, "state": {"some-state"},
		"scope": {"posts:read"}, "resource": {resource},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
	}
	for k, v := range changes {
		if q.Set(k, v); v == "" {
			q.Del(k)
		}
	}
	return e.read(e.client.Get(e.URL + oauth.PathPrefix + "/authorize?" + q.Encode()))
}

// decide answers the consent page that was opened last.
func (e *Env) decide(decision string, account *core.Record) answer {
	e.t.Helper()
	form := url.Values{oauth.FieldDecision: {decision}}
	if account != nil {
		token, err := account.NewAuthToken()
		ok(e.t, err)
		form.Set(oauth.FieldToken, token)
	}
	return e.read(e.client.PostForm(e.URL+strings.TrimPrefix(e.ui.last.Action, e.Config.Issuer), form))
}

// code signs in and returns an authorization code.
func (e *Env) code(resource string, account *core.Record) string {
	e.t.Helper()
	if a := e.authorize(resource, nil); a.body != "consent page" {
		e.t.Fatalf("no consent page: %+v", a)
	}
	code := e.decide(oauth.DecisionApprove, account).location.Query().Get("code")
	if code == "" {
		e.t.Fatal("no code after approval")
	}
	return code
}

func (e *Env) token(form url.Values) answer {
	e.t.Helper()
	if !form.Has("client_id") {
		form.Set("client_id", clientID)
	}
	return e.read(e.client.PostForm(e.URL+oauth.PathPrefix+"/token", form))
}

func (e *Env) redeem(code string, changes map[string]string) answer {
	e.t.Helper()
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {callback}, "code_verifier": {verifier}}
	for k, v := range changes {
		form.Set(k, v)
	}
	return e.token(form)
}

func (e *Env) refresh(token string) answer {
	e.t.Helper()
	return e.token(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token}})
}

// connect signs in and returns an access and a refresh token.
func (e *Env) connect(resource string, account *core.Record) (access, refresh string) {
	e.t.Helper()
	return e.tokens(e.redeem(e.code(resource, account), nil))
}

func (e *Env) tokens(a answer) (access, refresh string) {
	e.t.Helper()
	access, _ = a.json["access_token"].(string)
	refresh, _ = a.json["refresh_token"].(string)
	if a.status != http.StatusOK || access == "" || refresh == "" {
		e.t.Fatalf("no tokens: %d %s", a.status, a.body)
	}
	return access, refresh
}

func (e *Env) valid(token string) bool {
	e.t.Helper()
	_, err := e.Server.VerifyToken(context.Background(), token)
	if err != nil && !errors.Is(err, oauth.ErrInvalidToken) {
		e.t.Fatalf("unexpected error: %v", err)
	}
	return err == nil
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func check(t *testing.T, passed bool, format string, args ...any) {
	t.Helper()
	if !passed {
		t.Errorf(format, args...)
	}
}

// Run runs every test against the server that create returns.
func Run(t *testing.T, create New) {
	ctx := context.Background()
	users, admins := issuer+"/mcp", issuer+"/mcp/admin"
	start := func(t *testing.T) *Env { return NewEnv(t, create, nil) }
	run := func(name string, test func(t *testing.T)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t)
		})
	}

	run("metadata", func(t *testing.T) {
		e := start(t)
		m := e.read(e.client.Get(e.URL + oauth.MetadataPath)).json
		check(t, m["issuer"] == issuer, "issuer: %v", m["issuer"])
		check(t, m["client_id_metadata_document_supported"] == true, "CIMD is not advertised")
		check(t, m["registration_endpoint"] == nil, "dynamic registration is advertised")
		check(t, fmt.Sprint(m["code_challenge_methods_supported"]) == "[S256]", "PKCE: %v", m["code_challenge_methods_supported"])
		check(t, !strings.Contains(fmt.Sprint(m["scopes_supported"]), "openid"), "OpenID is advertised")
		for _, path := range []string{"/userinfo", "/register", "/introspect"} {
			a := e.read(e.client.Get(e.URL + oauth.PathPrefix + path))
			check(t, a.status == http.StatusNotFound, "%s gives %d", path, a.status)
		}
	})

	// The document of claude.ai, as published in December 2026.
	run("an app may list grant types that we do not have", func(t *testing.T) {
		const id, back, jwtBearer = "https://claude.ai/oauth/mcp-oauth-client-metadata", "https://claude.ai/api/mcp/auth_callback", "urn:ietf:params:oauth:grant-type:jwt-bearer"
		e := start(t)
		doc := map[string]any{
			"client_id": id, "client_name": "Claude", "client_uri": "https://claude.ai", "redirect_uris": []string{back},
			"grant_types":    []string{"authorization_code", "refresh_token", jwtBearer},
			"response_types": []string{"code"}, "token_endpoint_auth_method": "none",
		}
		e.fetched.docs[id] = doc
		app := map[string]string{"client_id": id, "redirect_uri": back}
		if a := e.authorize(users, app); a.body != "consent page" {
			t.Fatalf("no consent page: %+v", a)
		}
		code := e.decide(oauth.DecisionApprove, e.User).location.Query().Get("code")
		_, refresh := e.tokens(e.redeem(code, app))
		e.tokens(e.token(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {id}}))

		a := e.token(url.Values{"grant_type": {jwtBearer}, "assertion": {"x"}, "client_id": {id}})
		check(t, a.status >= 400 && a.json["access_token"] == nil, "the other grant type works: %+v", a)

		// Without a grant type in common, the app cannot work here.
		const other = "https://other.example.com/client.json"
		e.fetched.docs[other] = document(other, map[string]any{"grant_types": []string{jwtBearer}})
		a = e.authorize(users, map[string]string{"client_id": other})
		check(t, a.status >= 400 && strings.Contains(a.body, "invalid client"), "no common grant type: %+v", a)
	})

	run("sign-in", func(t *testing.T) {
		e := start(t)
		e.authorize(users, nil)
		c := e.ui.last
		check(t, c.Profile.Name == "users" && c.ClientID == clientID && c.ClientName == "Test App" && c.RedirectURI == callback && fmt.Sprint(c.Scopes) == "[posts:read]", "consent request: %+v", c)

		a := e.decide(oauth.DecisionApprove, e.User)
		q := a.location.Query()
		check(t, strings.HasPrefix(a.location.String(), callback+"?"), "redirected to %s", a.location)
		check(t, q.Get("state") == "some-state" && q.Get("iss") == issuer, "redirect parameters: %v", q)

		access, _ := e.tokens(e.redeem(q.Get("code"), nil))
		id, err := e.Server.VerifyToken(ctx, access)
		ok(t, err)
		check(t, id.Account.Id == e.User.Id && id.Account.Collection().Name == "users", "account: %v", id.Account)
		check(t, id.Profile == "users" && fmt.Sprint(id.Scopes) == "[posts:read]" && id.ClientID == clientID && id.ClientName == "Test App", "identity: %+v", id)
		left := time.Until(id.ExpiresAt)
		check(t, left > 14*time.Minute && left <= 15*time.Minute, "access token lives %s", left)
	})

	run("superuser sign-in", func(t *testing.T) {
		e := start(t)
		access, _ := e.connect(admins, e.Admin)
		id, err := e.Server.VerifyToken(ctx, access)
		ok(t, err)
		check(t, id.Account.IsSuperuser() && id.Profile == "admins", "identity: %+v", id)
	})

	run("an account from another collection is refused", func(t *testing.T) {
		e := start(t)
		for resource, account := range map[string]*core.Record{admins: e.User, users: e.Admin} {
			e.authorize(resource, nil)
			a := e.decide(oauth.DecisionApprove, account)
			check(t, a.body == "consent page" && e.ui.last.Problem != "", "%s: %+v", resource, a)
		}
		// The page stays open, so the right account can still sign in.
		e.authorize(users, nil)
		e.decide(oauth.DecisionApprove, e.Admin)
		check(t, e.decide(oauth.DecisionApprove, e.User).location.Query().Get("code") != "", "the right account was refused")
	})

	run("approval needs a sign-in and a decision", func(t *testing.T) {
		e := start(t)
		access, _ := e.connect(users, e.User)
		e.authorize(users, nil)
		a := e.decide(oauth.DecisionApprove, nil)
		check(t, a.body == "consent page", "approved without an account: %+v", a)
		static, err := e.User.NewStaticAuthToken(time.Minute) // as from the impersonate endpoint
		ok(t, err)
		a = e.read(e.client.PostForm(e.URL+strings.TrimPrefix(e.ui.last.Action, e.Config.Issuer), url.Values{
			oauth.FieldDecision: {oauth.DecisionApprove}, oauth.FieldToken: {static},
		}))
		check(t, a.location.Query().Get("code") == "" && e.ui.last.Problem != "", "a token that is not from a sign-in was accepted: %+v", a)
		a = e.decide("", e.User)
		check(t, a.body == "consent page", "approved without a decision: %+v", a)
		// An app must not be able to approve another app.
		a = e.read(e.client.PostForm(e.URL+strings.TrimPrefix(e.ui.last.Action, issuer), url.Values{"decision": {"approve"}, "token": {access}}))
		check(t, a.body == "consent page", "approved with an MCP token: %+v", a)
	})

	run("denial", func(t *testing.T) {
		e := start(t)
		e.authorize(users, nil)
		q := e.decide(oauth.DecisionDeny, nil).location.Query()
		check(t, q.Get("error") == "access_denied" && q.Get("code") == "", "denial: %v", q)
		a := e.decide(oauth.DecisionApprove, e.User)
		check(t, a.location.Query().Get("code") == "", "a denied request was approved later")
	})

	run("simultaneous approvals give one code", func(t *testing.T) {
		e := start(t)
		e.authorize(users, nil)
		codes := make(chan string)
		for range 8 {
			go func() { codes <- e.decide(oauth.DecisionApprove, e.User).location.Query().Get("code") }()
		}
		n := 0
		for range 8 {
			if <-codes != "" {
				n++
			}
		}
		check(t, n == 1, "%d codes", n)
	})

	run("strangers cannot fill the disk", func(t *testing.T) {
		e := start(t)
		a := e.authorize(users, map[string]string{"state": strings.Repeat("s", 10_000)})
		check(t, a.status == http.StatusRequestURITooLong, "long request: %+v", a)
		large := "https://large.example.com/client.json"
		e.fetched.docs[large] = document(large, map[string]any{"contacts": []string{strings.Repeat("x", 50_000)}})
		a = e.authorize(users, map[string]string{"client_id": large})
		check(t, a.status >= 400 && a.location.String() == "", "large document: %d", a.status)
		limited := false
		for range 100 {
			if limited = e.authorize(users, nil).status == http.StatusTooManyRequests; limited {
				break
			}
		}
		check(t, limited, "no limit")
	})

	run("a finished consent page cannot be used again", func(t *testing.T) {
		e := start(t)
		e.code(users, e.User)
		a := e.decide(oauth.DecisionApprove, e.User)
		check(t, a.status >= 400 && a.location.String() == "", "reused: %+v", a)
	})

	run("redirect addresses", func(t *testing.T) {
		e := start(t)
		for uri, allowed := range map[string]bool{
			"http://localhost:5555/callback":          true,
			"http://127.0.0.1:5555/callback":          true,
			webBack:                                   true,
			"http://localhost:5555/other":             false,
			"http://localhost.evil.com:5555/callback": false,
			"http://user@localhost:5555/callback":     false,
			"https://localhost:5555/callback":         false,
			"https://app.example.com:444/callback":    false,
			"https://evil.example.com/callback":       false,
		} {
			a := e.authorize(users, map[string]string{"redirect_uri": uri})
			// A refused address must never receive the browser, not even with an error.
			check(t, (a.body == "consent page") == allowed && a.location.String() == "", "%s: %+v", uri, a)
		}
	})

	run("bad authorization requests", func(t *testing.T) {
		e := start(t)
		for name, tc := range map[string]struct {
			resource string
			changes  map[string]string
			want     string
		}{
			"unknown resource":       {"https://evil.example.com/mcp", nil, "invalid target"},
			"no resource":            {"", map[string]string{"resource": ""}, ""},
			"no PKCE":                {users, map[string]string{"code_challenge": "", "code_challenge_method": ""}, "invalid request"},
			"plain PKCE":             {users, map[string]string{"code_challenge_method": "plain"}, "invalid request"},
			"unknown scope":          {users, map[string]string{"scope": "posts:read nonsense"}, "invalid scope"},
			"scope of other profile": {users, map[string]string{"scope": "posts:delete"}, "not available here"},
			"OpenID scope":           {users, map[string]string{"scope": "openid posts:read"}, "invalid scope"},
			"implicit flow":          {users, map[string]string{"response_type": "token"}, "response_type"},
			"form response":          {users, map[string]string{"response_mode": "form_post", "code_challenge": ""}, "response mode"},
		} {
			// Nobody has agreed to go to the app yet, so the browser stays here.
			a := e.authorize(tc.resource, tc.changes)
			check(t, a.status == http.StatusBadRequest && a.location.String() == "" && strings.Contains(a.body, tc.want), "%s: %+v", name, a)
		}
		e.authorize(users, map[string]string{"scope": ""})
		check(t, fmt.Sprint(e.ui.last.Scopes) == "[posts:read posts:write]", "without a scope: %v", e.ui.last.Scopes)
	})

	run("two resources are refused", func(t *testing.T) {
		e := start(t)
		// The second value is added through the raw query of the first.
		sum := sha256.Sum256([]byte(verifier))
		q := url.Values{
			"client_id": {clientID}, "redirect_uri": {callback}, "response_type": {"code"}, "scope": {"posts:read"},
			"resource": {users, admins}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
		}
		a := e.read(e.client.Get(e.URL + oauth.PathPrefix + "/authorize?" + q.Encode()))
		check(t, a.status == http.StatusBadRequest && a.location.String() == "" && strings.Contains(a.body, "resource"), "%+v", a)
	})

	run("bad code redemptions", func(t *testing.T) {
		e := start(t)
		other := "https://other.example.com/client.json"
		e.fetched.docs[other] = document(other, nil)
		for name, changes := range map[string]map[string]string{
			"wrong verifier": {"code_verifier": strings.Repeat("x", 50)},
			"wrong redirect": {"redirect_uri": "http://localhost:9999/callback"},
			"other client":   {"client_id": other},
			"other resource": {"resource": admins},
			"more scopes":    {"scope": "posts:read posts:write"},
		} {
			a := e.redeem(e.code(users, e.User), changes)
			check(t, a.status >= 400 && a.json["access_token"] == nil, "%s: %d %s", name, a.status, a.body)
		}
	})

	run("a code works once", func(t *testing.T) {
		e := start(t)
		code := e.code(users, e.User)
		access, _ := e.tokens(e.redeem(code, nil))
		check(t, e.redeem(code, nil).status == http.StatusBadRequest, "the code worked twice")
		check(t, !e.valid(access), "reusing the code did not revoke its token")
	})

	run("simultaneous requests succeed at most once", func(t *testing.T) {
		e := start(t)
		race := func(name string, request func() answer) int {
			var wg sync.WaitGroup
			results := make(chan answer, 8)
			for range cap(results) {
				wg.Go(func() { results <- request() })
			}
			wg.Wait()
			close(results)
			won := 0
			for a := range results {
				if a.status == http.StatusOK {
					won++
				} else {
					check(t, a.status == http.StatusBadRequest, "%s: %d %s", name, a.status, a.body)
				}
			}
			return won
		}
		for range 10 {
			code := e.code(users, e.User)
			// None may win: sending a code twice revokes what the first one got.
			won := race("code", func() answer { return e.redeem(code, nil) })
			check(t, won <= 1, "code: %d requests succeeded", won)
			_, refresh := e.connect(users, e.User)
			won = race("refresh", func() answer { return e.refresh(refresh) })
			check(t, won == 1, "refresh: %d requests succeeded", won)
		}
	})

	run("refresh", func(t *testing.T) {
		e := start(t)
		_, first := e.connect(users, e.User)
		access, second := e.tokens(e.refresh(first))
		check(t, second != first, "the refresh token did not change")
		check(t, e.valid(access), "the new access token does not work")
		id, err := e.Server.VerifyToken(ctx, access)
		ok(t, err)
		check(t, fmt.Sprint(id.Scopes) == "[posts:read]" && id.Profile == "users", "identity after refresh: %+v", id)

		// Within the grace period the old one is refused, but nothing is revoked.
		check(t, e.refresh(first).status == http.StatusBadRequest, "the old refresh token worked")
		check(t, e.valid(access), "a double refresh disconnected the app")
	})

	run("reusing an old refresh token disconnects the app", func(t *testing.T) {
		e := NewEnv(t, create, func(c *oauth.Config) { c.RefreshReuseGrace = -1 })
		_, first := e.connect(users, e.User)
		_, second := e.tokens(e.refresh(first))
		access, third := e.tokens(e.refresh(second))
		// Two generations old: a thief who refreshed twice must be noticed too.
		check(t, e.refresh(first).status == http.StatusBadRequest, "the old refresh token worked")
		check(t, !e.valid(access), "the access token still works")
		check(t, e.refresh(third).status == http.StatusBadRequest, "the newest refresh token still works")
	})

	run("only access tokens are accepted", func(t *testing.T) {
		e := start(t)
		access, refresh := e.connect(users, e.User)
		pb, err := e.User.NewAuthToken()
		ok(t, err)
		for name, token := range map[string]string{"empty": "", "random": "not-a-token", "refresh token": refresh, "PocketBase token": pb} {
			check(t, !e.valid(token), "%s was accepted", name)
		}
		check(t, e.valid(access), "the access token was refused")

		req, err := http.NewRequest(http.MethodGet, e.URL+"/api/collections/users/records/"+e.User.Id, nil)
		ok(t, err)
		req.Header.Set("Authorization", access)
		check(t, e.read(e.client.Do(req)).status == http.StatusUnauthorized, "PocketBase accepted an MCP token")
	})

	run("access tokens expire", func(t *testing.T) {
		e := NewEnv(t, create, func(c *oauth.Config) { c.AccessTokenTTL = time.Second })
		access, _ := e.connect(users, e.User)
		time.Sleep(2100 * time.Millisecond)
		check(t, !e.valid(access), "an expired token was accepted")
	})

	run("account changes end the connection", func(t *testing.T) {
		e := start(t)
		for name, change := range map[string]func(*core.Record) error{
			"password": func(r *core.Record) error { r.SetPassword("another-password"); return e.App.Save(r) },
			"deletion": func(r *core.Record) error { return e.App.Delete(r) },
		} {
			account := e.NewAccount("users", name+"@example.com")
			access, refresh := e.connect(users, account)
			check(t, e.valid(access), "%s: the token never worked", name)
			ok(t, change(account))
			check(t, !e.valid(access), "%s: the access token still works", name)
			check(t, e.refresh(refresh).status == http.StatusBadRequest, "%s: the refresh token still works", name)
		}
	})

	run("config changes apply to connected apps", func(t *testing.T) {
		e := start(t)
		e.authorize(users, map[string]string{"scope": "posts:read posts:write"})
		access, _ := e.tokens(e.redeem(e.decide(oauth.DecisionApprove, e.User).location.Query().Get("code"), nil))

		cfg := e.Config
		cfg.Profiles = slices.Clone(cfg.Profiles)
		cfg.Profiles[0].Scopes = []string{"posts:read"}
		narrower, err := create(cfg)
		ok(t, err)
		id, err := narrower.VerifyToken(ctx, access)
		ok(t, err)
		check(t, fmt.Sprint(id.Scopes) == "[posts:read]", "a removed scope still works: %v", id.Scopes)

		cfg.Profiles[0].AuthCollection = core.CollectionNameSuperusers
		other, err := create(cfg)
		ok(t, err)
		_, err = other.VerifyToken(ctx, access)
		check(t, errors.Is(err, oauth.ErrInvalidToken), "an account of the old collection still works: %v", err)
	})

	run("list and revoke", func(t *testing.T) {
		e := start(t)
		other := e.NewAccount("users", "other@example.com")
		e.code(users, e.User) // approved but never redeemed, so not a connection
		access, refresh := e.connect(users, e.User)
		kept, _ := e.connect(users, other)

		grants, err := e.Server.ListGrants(ctx, e.User)
		ok(t, err)
		if len(grants) != 1 {
			t.Fatalf("grants: %+v", grants)
		}
		g := grants[0]
		check(t, g.Profile == "users" && g.ClientName == "Test App" && g.ClientID == clientID && fmt.Sprint(g.Scopes) == "[posts:read]" && !g.Created.IsZero(), "grant: %+v", g)

		check(t, g.Account == e.User.Id && g.Collection == e.User.Collection().Id && !g.LastUsed.IsZero(), "grant: %+v", g)
		all, err := e.Server.ListAllGrants(ctx)
		ok(t, err)
		check(t, len(all) == 2, "all grants: %+v", all)

		ok(t, e.Server.RevokeGrant(ctx, g.ID))
		check(t, !e.valid(access), "the access token still works")
		check(t, e.refresh(refresh).status == http.StatusBadRequest, "the refresh token still works")
		check(t, e.valid(kept), "another account was disconnected")
		grants, err = e.Server.ListGrants(ctx, e.User)
		ok(t, err)
		check(t, len(grants) == 0, "still listed: %+v", grants)
		check(t, errors.Is(e.Server.RevokeGrant(ctx, g.ID), oauth.ErrGrantNotFound), "revoking twice")
	})

	run("a client can revoke its refresh token", func(t *testing.T) {
		e := start(t)
		access, refresh := e.connect(users, e.User)
		a := e.read(e.client.PostForm(e.URL+oauth.PathPrefix+"/revoke", url.Values{"client_id": {clientID}, "token": {refresh}}))
		check(t, a.status == http.StatusOK, "revoke: %d %s", a.status, a.body)
		check(t, !e.valid(access), "the access token still works")
	})

	run("client documents", func(t *testing.T) {
		e := start(t)
		for name, changes := range map[string]map[string]any{
			"other client_id": {"client_id": clientID},
			"has a secret":    {"client_secret": "secret"},
			"needs a secret":  {"token_endpoint_auth_method": "client_secret_basic"},
			"http redirect":   {"redirect_uris": []string{"http://evil.example.com/callback"}},
			"script redirect": {"redirect_uris": []string{"javascript:alert(1)"}},
		} {
			id := "https://bad.example.com/" + url.PathEscape(name)
			e.fetched.docs[id] = document(id, changes)
			redirect := callback
			if uris, found := changes["redirect_uris"].([]string); found {
				redirect = uris[0]
			}
			a := e.authorize(users, map[string]string{"client_id": id, "redirect_uri": redirect})
			check(t, a.status >= 400 && a.location.String() == "", "%s: %+v", name, a)
		}
		a := e.authorize(users, map[string]string{"client_id": "http://app.example.com/client.json"})
		check(t, a.status >= 400, "an http client ID was accepted: %+v", a)

		before := len(e.fetched.requests())
		e.authorize(users, nil)
		e.authorize(users, nil)
		check(t, len(e.fetched.requests()) == before+1, "the document was not cached")
	})

	run("internal addresses are not contacted", func(t *testing.T) {
		contacted := false
		internal := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { contacted = true }))
		defer internal.Close()
		e := NewEnv(t, create, func(c *oauth.Config) { c.HTTPClient = nil })
		a := e.authorize(users, map[string]string{"client_id": internal.URL + "/client.json"})
		check(t, a.status >= 400 && !contacted, "contacted=%v %+v", contacted, a)
	})

	run("no secret is stored in plain text", func(t *testing.T) {
		e := start(t)
		open := e.code(users, e.User)
		access1, refresh1 := e.connect(users, e.User)
		access2, refresh2 := e.tokens(e.refresh(refresh1))
		e.authorize(users, nil) // leaves an open consent page
		session := e.ui.last.Action[strings.LastIndex(e.ui.last.Action, "/")+1:]

		collections, err := e.App.FindAllCollections()
		ok(t, err)
		rows := 0
		for _, c := range collections {
			if !strings.HasPrefix(c.Name, "_mcp") {
				continue
			}
			records, err := e.App.FindAllRecords(c)
			ok(t, err)
			for _, r := range records {
				rows++
				raw := fmt.Sprint(r.FieldsData())
				for name, secret := range map[string]string{
					"code": open, "session": session, "token key": e.User.TokenKey(),
					"access token": access1, "refresh token": refresh1, "second access token": access2, "second refresh token": refresh2,
				} {
					check(t, !strings.Contains(raw, secret), "%s contains the %s", c.Name, name)
				}
			}
		}
		check(t, rows > 0, "nothing was stored")
	})

	run("the stored rows are not public", func(t *testing.T) {
		e := start(t)
		e.connect(users, e.User)
		collections, err := e.App.FindAllCollections()
		ok(t, err)
		for _, c := range collections {
			if strings.HasPrefix(c.Name, "_mcp") {
				a := e.read(e.client.Get(e.URL + "/api/collections/" + c.Name + "/records"))
				check(t, a.status == http.StatusForbidden, "%s gives %d", c.Name, a.status)
			}
		}
	})
}
