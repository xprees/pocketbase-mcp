package web

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xprees/pocketbase-mcp/internal/oauth"
)

func write(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func consent(t *testing.T, dir string, c oauth.ConsentRequest) (body, csp string) {
	t.Helper()
	u, err := New(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	if err := u.Consent(w, httptest.NewRequest("GET", "/", nil), c); err != nil {
		t.Fatal(err)
	}
	return w.Body.String(), w.Header().Get("Content-Security-Policy")
}

const custom = `<html><head>{{template "head" .}}</head><body>Acme {{.ClientName}} {{.ClientHost}} {{.RedirectHost}} {{range .Scopes}}{{.}}{{end}} {{template "signin-form" .}}</body></html>`

func TestBuiltInPagesWithoutADirectory(t *testing.T) {
	c := sample
	c.ClientName = `<script>alert(1)</script>`
	body, csp := consent(t, filepath.Join(t.TempDir(), "missing"), c)
	if strings.Contains(body, c.ClientName) {
		t.Error("the app name is not escaped")
	}
	if !strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "form-action 'self' https://sample-return.example.com") {
		t.Errorf("CSP: %s", csp)
	}
}

func TestOverrides(t *testing.T) {
	body, _ := consent(t, write(t, map[string]string{"theme.css": ":root { --mcp-accent: hotpink; }"}), sample)
	if !strings.Contains(body, "hotpink") || !strings.Contains(body, "Allow Sample App") {
		t.Error("theme.css alone must restyle the built-in page")
	}
	body, csp := consent(t, write(t, map[string]string{"consent.html": custom}), sample)
	if !strings.Contains(body, "Acme Sample App") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("custom page: %s\n%s", csp, body)
	}
}

func TestBrokenOverridesStopStartup(t *testing.T) {
	for name, tc := range map[string]struct{ file, content, want string }{
		"syntax":           {"consent.html", "{{if}}", "consent.html"},
		"unknown key":      {"consent.html", custom + "{{.Nonsense}}", "Nonsense"},
		"no app address":   {"consent.html", strings.ReplaceAll(custom, "{{.ClientHost}}", ""), "ClientHost"},
		"no return target": {"consent.html", strings.ReplaceAll(custom, "{{.RedirectHost}}", ""), "RedirectHost"},
		"no scopes":        {"consent.html", strings.ReplaceAll(custom, "{{range .Scopes}}{{.}}{{end}}", ""), "Scopes"},
		"no form":          {"consent.html", strings.ReplaceAll(custom, `{{template "signin-form" .}}`, ""), "signin-form"},
		"no connections":   {"connections.html", `{{template "head" .}}`, "connections"},
		"no styles":        {"connections.html", `{{template "connections" .}}`, "head"},
		"error page":       {"error.html", "{{.Nonsense}}", "error.html"},
		"wrong file name":  {"concent.html", custom, "concent.html"},
	} {
		_, err := New(write(t, map[string]string{tc.file: tc.content}), false)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestDevReadsFilesAgain(t *testing.T) {
	dir := write(t, nil)
	u, err := New(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "theme.css"), []byte("/* changed */"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	if err := u.Consent(w, httptest.NewRequest("GET", "/", nil), sample); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.Body.String(), "/* changed */") {
		t.Error("the change is not visible")
	}
}

func TestProjectExample(t *testing.T) {
	if _, err := New("../../examples/project/mcp_ui", false); err != nil {
		t.Fatal(err)
	}
}

func TestAddresses(t *testing.T) {
	dir := write(t, map[string]string{"consent.html": `{{template "head" .}}to={{.RedirectHost}};{{.ClientHost}}{{range .Scopes}}{{.}}{{end}}{{template "signin-form" .}}`})
	for address, want := range map[string][2]string{ // shown, and allowed in the policy
		"https://app.example.com/cb":         {"app.example.com", "https://app.example.com"},
		"http://127.0.0.1:3118/cb":           {"127.0.0.1:3118", "http://127.0.0.1:3118"},
		"http://[::1]:3118/cb":               {"[::1]:3118", "http://[::1]:3118"},
		"https://claude.ai@evil.example/cb":  {"evil.example", "https://evil.example"},
		"com.example.app:/cb":                {"com.example.app:", "com.example.app:"},
		"com.evil.app://claude.ai/cb":        {"com.evil.app:", "com.evil.app:"},
		"https://cl\u0430ude.ai/cb":          {"xn--clude-5ve.ai", "https://xn--clude-5ve.ai"},
		"https://a;script-src-elem.example/": {"&#34;a;script-src-elem.example&#34;", ""},
		"https://a,b.example/":               {"&#34;a,b.example&#34;", ""},
	} {
		body, csp := consent(t, dir, oauth.ConsentRequest{ClientID: "https://app.example.com/c.json", RedirectURI: address})
		if !strings.Contains(body, "to="+want[0]+";") {
			t.Errorf("%s is shown as %s", address, body[strings.Index(body, "to="):][:60])
		}
		if !strings.HasSuffix(csp, "form-action 'self' "+want[1]) {
			t.Errorf("%s: %s", address, csp)
		}
	}
}
