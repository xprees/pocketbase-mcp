// Package oauth defines what the rest of the project needs from an OAuth
// server, without naming the library that provides it.
//
// Only an implementation package, such as oidc, may import an OAuth library.
// Every implementation must pass the tests in oauthtest.
package oauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"
)

const (
	// PathPrefix is where the OAuth endpoints are served.
	PathPrefix = "/api/mcp/oauth"
	// MetadataPath is where clients discover the endpoints (RFC 8414).
	MetadataPath = "/.well-known/oauth-authorization-server"
)

var (
	// ErrInvalidToken means that the caller has to sign in again.
	ErrInvalidToken = errors.New("invalid access token")
	// ErrGrantNotFound means that the connection does not exist any more.
	ErrGrantNotFound = errors.New("grant not found")
)

// AuthServer signs people in and keeps track of the apps they connected.
type AuthServer interface {
	// Mount adds the OAuth endpoints to the PocketBase router.
	Mount(r *router.Router[*core.RequestEvent]) error

	// VerifyToken returns the caller behind an access token. It returns
	// ErrInvalidToken for a token that is unknown, expired or revoked, and for
	// one whose account was deleted or changed its password.
	//
	// The caller must still compare Identity.Profile with the profile in use.
	VerifyToken(ctx context.Context, token string) (*Identity, error)

	// ListGrants returns the apps connected to an account, newest first.
	ListGrants(ctx context.Context, account *core.Record) ([]Grant, error)

	// ListAllGrants does the same for every account.
	ListAllGrants(ctx context.Context) ([]Grant, error)

	// RevokeGrant disconnects an app and stops its tokens at once. It does not
	// check who asks: the caller must make sure that they own the grant.
	RevokeGrant(ctx context.Context, id string) error
}

// Identity is a verified caller.
type Identity struct {
	Account    *core.Record
	Profile    string
	Scopes     []string
	GrantID    string
	ClientID   string
	ClientName string
	ExpiresAt  time.Time
}

// Grant is one app connected to one account.
type Grant struct {
	ID         string
	Collection string // ID of the account's collection
	Account    string // ID of the account
	Profile    string
	ClientID   string
	ClientName string
	Scopes     []string
	Created    time.Time
	LastUsed   time.Time // when the app last got a new token
	ExpiresAt  time.Time
}

// Profile is one MCP endpoint that people can connect an app to.
type Profile struct {
	Name           string
	Resource       string // full URL of the MCP endpoint
	AuthCollection string
	Scopes         []string
}

// Config is what an implementation needs. App, Issuer, Profiles and UI are required.
type Config struct {
	App      core.App
	Issuer   string // public URL of the server, without a path
	Profiles []Profile
	UI       UI

	AccessTokenTTL  time.Duration // default 15 minutes
	RefreshTokenTTL time.Duration // default 30 days, renewed on each use

	// RefreshReuseGrace is how long after a rotation the old refresh token is
	// refused without disconnecting the app. It covers clients that refresh
	// twice at the same moment. Default 30 seconds, a negative value means none.
	RefreshReuseGrace time.Duration

	// HTTPClient fetches client documents from addresses that strangers choose.
	// Leave it nil outside tests: the default refuses internal addresses.
	HTTPClient *http.Client
}

// Normalize checks the config and fills in the defaults.
func (c *Config) Normalize() error {
	if c.App == nil || c.UI == nil {
		return errors.New("oauth: App and UI are required")
	}
	u, err := url.Parse(c.Issuer)
	if err != nil || u.Host == "" || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return fmt.Errorf("oauth: issuer %q must be a URL without a path", c.Issuer)
	}
	local := u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1"
	if u.Scheme != "https" && (u.Scheme != "http" || !local) {
		return fmt.Errorf("oauth: issuer %q must use https", c.Issuer)
	}
	c.Issuer = u.Scheme + "://" + u.Host

	if len(c.Profiles) == 0 {
		return errors.New("oauth: at least one profile is required")
	}
	names, resources := map[string]bool{}, map[string]bool{}
	for _, p := range c.Profiles {
		if p.Name == "" || p.AuthCollection == "" || len(p.Scopes) == 0 {
			return fmt.Errorf("oauth: profile %q needs a name, an auth collection and scopes", p.Name)
		}
		if !strings.HasPrefix(p.Resource, c.Issuer+"/") {
			return fmt.Errorf("oauth: resource %q of profile %q must be on %s", p.Resource, p.Name, c.Issuer)
		}
		if names[p.Name] || resources[p.Resource] {
			return fmt.Errorf("oauth: profile %q repeats a name or resource", p.Name)
		}
		names[p.Name], resources[p.Resource] = true, true
	}

	if c.AccessTokenTTL <= 0 {
		c.AccessTokenTTL = 15 * time.Minute
	}
	if c.RefreshTokenTTL <= 0 {
		c.RefreshTokenTTL = 30 * 24 * time.Hour
	}
	if c.RefreshReuseGrace == 0 {
		c.RefreshReuseGrace = 30 * time.Second
	}
	return nil
}

// AllScopes returns the scopes of every profile, without duplicates.
func (c *Config) AllScopes() []string {
	var all []string
	for _, p := range c.Profiles {
		all = append(all, p.Scopes...)
	}
	slices.Sort(all)
	return slices.Compact(all)
}

// Names of the form fields that the consent page posts to ConsentRequest.Action.
const (
	FieldDecision   = "decision" // DecisionApprove or DecisionDeny
	FieldToken      = "token"    // PocketBase auth token of the account
	DecisionApprove = "approve"
	DecisionDeny    = "deny"
)

// ConsentRequest is what the consent page shows. The client fields come from a
// stranger's document, so escape them.
type ConsentRequest struct {
	Action      string // URL to post the decision to
	Profile     Profile
	Scopes      []string
	ClientID    string // URL of the client's document
	ClientName  string
	RedirectURI string // where the browser goes afterwards
	Problem     string // why the last attempt was refused, or empty
}

// UI renders the pages that people see during sign-in.
type UI interface {
	Consent(w http.ResponseWriter, r *http.Request, c ConsentRequest) error
	Error(w http.ResponseWriter, r *http.Request, status int, message string) error
}
