// Package web renders the pages that people see during sign-in. A project can
// restyle or replace them with files in its mcp_ui directory.
//
// The sign-in form supports only passwords for now. Email codes, MFA and
// social sign-in follow in Phase 2 of PLAN.md.
package web

import (
	"bytes"
	"crypto/rand"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"

	"github.com/xprees/pocketbase-mcp/internal/oauth"
)

const (
	// DirName is the directory next to pb_data that holds a project's files.
	DirName = "mcp_ui"
	// AssetsPath serves the files in mcp_ui/assets.
	AssetsPath = "/api/mcp/ui/"
	// PreviewPath shows the pages with sample data, only with --dev.
	PreviewPath = "/api/mcp/ui-preview/"
)

//go:embed builtin
var builtin embed.FS

// UI implements oauth.UI.
type UI struct {
	dir string
	dev bool // read the files again for each page
	set *pageSet
}

var _ oauth.UI = (*UI)(nil)

type pageSet struct {
	templates *template.Template
	baseCSS   template.CSS
	themeCSS  template.CSS
}

// DefaultDir returns the mcp_ui directory of an app.
func DefaultDir(app core.App) string { return filepath.Join(app.DataDir(), "..", DirName) }

// New loads the pages. Files in dir replace the built-in ones, and dir may be
// missing. It fails when a page is broken or leaves out something that people
// need for a safe decision.
func New(dir string, dev bool) (*UI, error) {
	u := &UI{dir: dir, dev: dev}
	set, err := u.load()
	if err != nil {
		return nil, err
	}
	u.set = set
	return u, nil
}

func (u *UI) load() (*pageSet, error) {
	base, err := builtin.ReadFile("builtin/base.css")
	if err != nil {
		return nil, err
	}
	set := &pageSet{baseCSS: template.CSS(base)}
	set.templates, err = template.New("mcp").Option("missingkey=error").ParseFS(builtin, "builtin/*.html")
	if err != nil {
		return nil, err
	}

	entries, err := os.ReadDir(u.dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == "assets" || strings.HasPrefix(name, ".") || strings.EqualFold(name, "README.md") {
			continue
		}
		// A wrong name would otherwise be ignored without a word.
		if name != "theme.css" && name != "consent.html" && name != "error.html" {
			return nil, fmt.Errorf("%s: unknown file %q, expected theme.css, consent.html, error.html or assets/", DirName, name)
		}
		raw, err := os.ReadFile(filepath.Join(u.dir, name))
		if err != nil {
			return nil, err
		}
		if name == "theme.css" {
			set.themeCSS = template.CSS(raw)
			continue
		}
		if _, err := set.templates.New(name).Parse(string(raw)); err != nil {
			return nil, fmt.Errorf("%s/%s: %w", DirName, name, err)
		}
	}
	return set, set.check()
}

var sample = oauth.ConsentRequest{
	Action:      "/sample-action",
	Profile:     oauth.Profile{Name: "users", AuthCollection: "users"},
	Scopes:      []string{"posts:read", "posts:write"},
	ClientID:    "https://sample-app.example.com/client.json",
	ClientName:  "Sample App",
	RedirectURI: "https://sample-return.example.com/callback",
	Problem:     "A sample problem.",
}

// check renders each page with sample data.
func (s *pageSet) check() error {
	page, err := s.execute("consent.html", consentData(sample))
	if err != nil {
		return fmt.Errorf("%s/consent.html: %w", DirName, err)
	}
	for what, want := range map[string]string{
		"{{.ClientHost}}":              "sample-app.example.com",
		"{{.RedirectHost}}":            "sample-return.example.com",
		"the scopes in {{.Scopes}}":    "posts:write",
		`{{template "head" .}}`:        "--mcp-accent",
		`{{template "signin-form" .}}`: `id="mcp-signin"`,
	} {
		if !bytes.Contains(page, []byte(want)) {
			return fmt.Errorf("%s/consent.html must show %s", DirName, what)
		}
	}
	if _, err := s.execute("error.html", map[string]any{"Message": "sample"}); err != nil {
		return fmt.Errorf("%s/error.html: %w", DirName, err)
	}
	return nil
}

func (s *pageSet) execute(page string, data map[string]any) ([]byte, error) {
	data["BaseCSS"], data["ThemeCSS"] = s.baseCSS, s.themeCSS
	if data["Nonce"] == nil {
		data["Nonce"] = "sample"
	}
	var body bytes.Buffer
	err := s.templates.ExecuteTemplate(&body, page, data)
	return body.Bytes(), err
}

// consentData is the public contract with custom pages. Add keys, but do not
// rename or remove one. It is documented in the pocketbase-mcp-project skill.
func consentData(c oauth.ConsentRequest) map[string]any {
	name := c.ClientName
	if name == "" {
		name = host(c.ClientID)
	}
	return map[string]any{
		"ClientName":     name,
		"ClientHost":     host(c.ClientID),
		"RedirectHost":   host(c.RedirectURI),
		"Profile":        c.Profile.Name,
		"AuthCollection": c.Profile.AuthCollection,
		"Scopes":         c.Scopes,
		"Problem":        c.Problem,
		"Action":         c.Action,
	}
}

func (u *UI) Consent(w http.ResponseWriter, _ *http.Request, c oauth.ConsentRequest) error {
	return u.render(w, http.StatusOK, "consent.html", formTarget(c.RedirectURI), consentData(c))
}

func (u *UI) Error(w http.ResponseWriter, _ *http.Request, status int, message string) error {
	return u.render(w, status, "error.html", "", map[string]any{"Message": message})
}

// Mount serves the project's assets, and the preview when dev is on.
func (u *UI) Mount(r *router.Router[*core.RequestEvent]) error {
	root, err := os.OpenRoot(filepath.Join(u.dir, "assets"))
	if err == nil {
		r.GET(AssetsPath+"{path...}", apis.Static(root.FS(), false))
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if u.dev {
		r.GET(PreviewPath+"consent", func(e *core.RequestEvent) error { return u.Consent(e.Response, e.Request, sample) })
		r.GET(PreviewPath+"error", func(e *core.RequestEvent) error {
			return u.Error(e.Response, e.Request, http.StatusOK, "invalid redirect_uri")
		})
	}
	return nil
}

func (u *UI) render(w http.ResponseWriter, status int, page, formTarget string, data map[string]any) error {
	set := u.set
	if u.dev {
		var err error
		if set, err = u.load(); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return nil
		}
	}
	nonce := rand.Text()
	data["Nonce"] = nonce
	body, err := set.execute(page, data)
	if err != nil {
		return err
	}
	// Custom pages cannot change these headers.
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", "default-src 'none'; base-uri 'none'; frame-ancestors 'none'; connect-src 'self'; "+
		"img-src 'self' data:; font-src 'self'; script-src 'nonce-"+nonce+"'; style-src 'nonce-"+nonce+"'; form-action 'self' "+formTarget)
	w.WriteHeader(status)
	_, err = w.Write(body)
	return err
}

// host returns what a person should check in an address.
func host(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return address
	}
	if u.Host == "" {
		return u.Scheme + ":" // an app's own scheme, such as com.example.app:
	}
	return u.Host
}

// formTarget returns the CSP source for a redirect address. Browsers apply
// form-action to the redirect after a form is sent, so it has to be listed.
func formTarget(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	if u.Scheme == "http" || u.Scheme == "https" {
		return u.Scheme + "://" + u.Host
	}
	return u.Scheme + ":"
}
