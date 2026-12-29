// Package web renders the pages that people see during sign-in.
//
// The consent page supports only passwords for now. Email codes, MFA and
// social sign-in follow in Phase 2 of PLAN.md.
package web

import (
	"bytes"
	"crypto/rand"
	"embed"
	"html/template"
	"net/http"
	"net/url"

	"github.com/xprees/pocketbase-mcp/internal/oauth"
)

//go:embed *.html
var files embed.FS

var pages = template.Must(template.ParseFS(files, "*.html"))

// UI implements oauth.UI.
type UI struct{}

var _ oauth.UI = UI{}

func (UI) Consent(w http.ResponseWriter, _ *http.Request, c oauth.ConsentRequest) error {
	return render(w, http.StatusOK, "consent.html", formTarget(c.RedirectURI), map[string]any{
		"C":            c,
		"ClientHost":   host(c.ClientID),
		"RedirectHost": host(c.RedirectURI),
	})
}

func (UI) Error(w http.ResponseWriter, _ *http.Request, status int, message string) error {
	return render(w, status, "error.html", "", map[string]any{"Message": message})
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

func render(w http.ResponseWriter, status int, page, formTarget string, data map[string]any) error {
	nonce := rand.Text()
	data["Nonce"] = nonce
	var body bytes.Buffer
	if err := pages.ExecuteTemplate(&body, page, data); err != nil {
		return err
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", "default-src 'none'; base-uri 'none'; frame-ancestors 'none'; connect-src 'self'; "+
		"script-src 'nonce-"+nonce+"'; style-src 'nonce-"+nonce+"'; form-action 'self' "+formTarget)
	w.WriteHeader(status)
	_, err := body.WriteTo(w)
	return err
}
