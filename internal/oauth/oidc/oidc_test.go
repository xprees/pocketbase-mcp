package oidc

import (
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/xprees/pocketbase-mcp/internal/migrations"
	"github.com/xprees/pocketbase-mcp/internal/oauth"
	"github.com/xprees/pocketbase-mcp/internal/oauth/oauthtest"
)

func TestContract(t *testing.T) { oauthtest.Run(t, New) }

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The library fetches addresses inside a client document with another client
// than the document itself. Both must be the protected one.
func TestInnerAddressesUseOurHTTPClient(t *testing.T) {
	const id, inner = "https://app.example.com/client.json", "https://inner.example.com/sector"
	var fetched []string
	e := oauthtest.NewEnv(t, New, func(c *oauth.Config) {
		c.HTTPClient = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			fetched = append(fetched, r.URL.String())
			body := `{"client_id":"` + id + `","redirect_uris":["https://app.example.com/cb"],"sector_identifier_uri":"` + inner + `","token_endpoint_auth_method":"none"}`
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		})}
	})
	res, err := http.Get(e.URL + oauth.PathPrefix + "/authorize?client_id=" + url.QueryEscape(id))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if !slices.Equal(fetched, []string{id, inner}) {
		t.Fatalf("fetched with our client: %v", fetched)
	}
}

func TestCheckAddress(t *testing.T) {
	for address, allowed := range map[string]bool{
		"93.184.215.14:443":           true,
		"[2606:4700::1111]:443":       true,
		"93.184.215.14:80":            false,
		"127.0.0.1:443":               false,
		"10.0.0.1:443":                false,
		"172.16.0.1:443":              false,
		"192.168.1.1:443":             false,
		"169.254.169.254:443":         false,
		"100.100.100.200:443":         false,
		"0.0.0.0:443":                 false,
		"[::1]:443":                   false,
		"[fe80::1]:443":               false,
		"[fd00:ec2::254]:443":         false,
		"[::ffff:127.0.0.1]:443":      false,
		"[64:ff9b::7f00:1]:443":       false,
		"[2002:7f00:1::]:443":         false,
		"[2001:0:7f00:1:0:0:0:1]:443": false,
		"[64:ff9b:1::a00:1]:443":      false,
		"internal.example.com:443":    false,
	} {
		if err := checkAddress(address); (err == nil) != allowed {
			t.Errorf("%s: %v", address, err)
		}
	}
}

func TestCleanup(t *testing.T) {
	app := core.NewBaseApp(core.BaseAppConfig{DataDir: t.TempDir()})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = app.ResetBootstrapState() }()
	if err := app.RunAllMigrations(); err != nil {
		t.Fatal(err)
	}
	s := store{app: app}
	now := time.Now().Unix()
	for name, expires := range map[string]int64{"old": now - 10, "new": now + 1000} {
		if err := s.upsert(migrations.OAuthClients, hash(name), map[string]any{"clientId": name, "expires": expires, "doc": map[string]any{}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.cleanup(); err != nil {
		t.Fatal(err)
	}
	rows, err := app.FindAllRecords(migrations.OAuthClients)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].GetString("clientId") != "new" {
		t.Fatalf("left: %v", rows)
	}
}
