// Package oidc implements oauth.AuthServer with github.com/luikyv/go-oidc.
// It is the only package that may import that library.
package oidc

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"
	"github.com/luikyv/go-oidc/pkg/goidc"
	"github.com/luikyv/go-oidc/pkg/provider"

	"github.com/xprees/pocketbase-mcp/internal/auth"
	"github.com/xprees/pocketbase-mcp/internal/limit"
	"github.com/xprees/pocketbase-mcp/internal/migrations"
	"github.com/xprees/pocketbase-mcp/internal/oauth"
)

const (
	maxBody  = 64 << 10
	maxQuery = 8 << 10

	authorizePerMinute = 60  // for each address
	maxAuthorizing     = 100 // at the same time
)

type server struct {
	cfg   oauth.Config
	store store
	op    *provider.Provider
}

var _ oauth.AuthServer = (*server)(nil)

// New creates the OAuth server and schedules the cleanup of expired rows.
func New(cfg oauth.Config) (oauth.AuthServer, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	s := &server{cfg: cfg, store: store{app: cfg.App, reuseGrace: cfg.RefreshReuseGrace, accessTTL: cfg.AccessTokenTTL}}

	// The library wants a key for ID tokens. We never issue one, because the
	// "openid" scope is refused, so the key does not have to survive a restart.
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	jwks := goidc.JSONWebKeySet{Keys: []goidc.JSONWebKey{{KeyID: "unused", Key: key, Algorithm: string(goidc.SigAlgES256), Use: "sig"}}}

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = newHTTPClient()
	}
	getHTTPClient := func(context.Context) *http.Client { return httpClient }
	documentClient := forClientDocuments(httpClient)

	var scopes []goidc.Scope
	for _, scope := range cfg.AllScopes() {
		scopes = append(scopes, goidc.NewScope(scope))
	}
	var resources []goidc.ResourceIndicator
	for _, p := range cfg.Profiles {
		resources = append(resources, goidc.ResourceIndicator(p.Resource))
	}
	seconds := func(d time.Duration) int { return int(d / time.Second) }

	s.op, err = provider.New(
		provider.Config{
			Issuer:      cfg.Issuer,
			Manager:     s.store,
			IDTokenAlgs: []goidc.SignatureAlgorithm{goidc.SigAlgES256},
			JWKS:        func(context.Context) (goidc.JSONWebKeySet, error) { return jwks, nil },
		},
		provider.WithPathPrefix(oauth.PathPrefix),
		provider.WithHTTPClientFunc(getHTTPClient),
		provider.WithNoneAuthn(),
		// Only for clients that sign in with a JWT, which we do not support.
		provider.WithJTIConsumer(func(context.Context, string) error { return errors.New("not supported") }),
		provider.WithScopes(scopes...),
		// The grant ID is also the PocketBase record ID.
		provider.WithGrantIDFunc(func(context.Context) string { return core.GenerateDefaultRandomId() }),
		provider.WithAuthCodeGrant(
			provider.AuthCodeGrantConfig{Manager: s.store, ResponseTypes: []goidc.ResponseType{goidc.ResponseTypeCode}},
			provider.WithAuthPolicies(goidc.NewPolicy("consent",
				func(*http.Request, *goidc.AuthnSession, *goidc.Client) bool { return true }, s.consent)),
			provider.WithIssuerResponseParameter(),
			provider.WithPKCE([]goidc.CodeChallengeMethod{goidc.CodeChallengeMethodSHA256}, provider.WithPKCERequired()),
		),
		provider.WithRefreshTokenGrant(s.store,
			provider.WithRefreshTokenRotation(),
			provider.WithRefreshTokenLifetime(seconds(cfg.RefreshTokenTTL))),
		provider.WithTokenOptions(func(context.Context, *goidc.Grant, *goidc.Client) goidc.TokenOptions {
			return goidc.NewOpaqueTokenOptions(seconds(cfg.AccessTokenTTL))
		}, provider.WithOpaqueTokens(s.store)),
		provider.WithTokenRevocation(func(context.Context, *goidc.Client) bool { return true }),
		provider.WithResourceIndicators(resources, provider.WithResourceIndicatorsRequired()),
		provider.WithLocalhostRedirectURIs(),
		provider.WithClientIDMetadataDocument(s.store,
			provider.WithCIMDHTTPClient(func(context.Context) *http.Client { return documentClient }),
			provider.WithCIMDClientHandler(func(ctx context.Context, c *goidc.Client) error {
				// The consent step limits scopes to the profile.
				c.ScopeIDs = strings.Join(cfg.AllScopes(), " ")
				c.RedirectURIs = withLoopbackPort(ctx, c.RedirectURIs)
				return nil
			})),
		provider.WithErrorRenderer(s.renderError),
		provider.WithErrorHandler(func(_ context.Context, err error) {
			cfg.App.Logger().Info("OAuth request refused", "error", err.Error())
		}),
	)
	if err != nil {
		return nil, err
	}

	if err := cfg.App.Cron().Add("__mcpOAuthCleanup__", "*/30 * * * *", func() {
		if err := s.store.cleanup(); err != nil {
			cfg.App.Logger().Error("OAuth cleanup failed", "error", err)
		}
	}); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *server) Mount(r *router.Router[*core.RequestEvent]) error {
	h := apis.WrapStdHandler(s.op.Handler(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(r.Context(), redirectKey{}, r.FormValue("redirect_uri"))
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}))

	// Only these. The library also has OpenID endpoints, which we do not offer.
	g := r.Group(oauth.PathPrefix)
	g.Bind(apis.BodyLimit(maxBody))
	g.Unbind(apis.DefaultRejectUnknownTokenMiddlewareId)
	g.GET("/authorize", h).BindFunc(s.open())
	g.GET("/authorize/{session}", h)
	g.POST("/authorize/{session}", h)
	g.POST("/token", h)
	g.POST("/revoke", h)

	r.GET(oauth.MetadataPath, func(e *core.RequestEvent) error {
		base := s.cfg.Issuer + oauth.PathPrefix
		return e.JSON(http.StatusOK, map[string]any{
			"issuer":                                         s.cfg.Issuer,
			"authorization_endpoint":                         base + "/authorize",
			"token_endpoint":                                 base + "/token",
			"revocation_endpoint":                            base + "/revoke",
			"scopes_supported":                               s.cfg.AllScopes(),
			"response_types_supported":                       []string{"code"},
			"response_modes_supported":                       []string{"query"},
			"grant_types_supported":                          grantTypes,
			"code_challenge_methods_supported":               []string{"S256"},
			"token_endpoint_auth_methods_supported":          []string{"none"},
			"revocation_endpoint_auth_methods_supported":     []string{"none"},
			"authorization_response_iss_parameter_supported": true,
			"client_id_metadata_document_supported":          true,
		})
	})
	return nil
}

// open guards the only endpoint where strangers can store something and make the
// server fetch an address.
func (s *server) open() func(*core.RequestEvent) error {
	perAddress := limit.New(authorizePerMinute)
	slots := make(chan struct{}, maxAuthorizing)
	return func(e *core.RequestEvent) error {
		refuse := func(status int, message string) error {
			return s.cfg.UI.Error(e.Response, e.Request, status, message)
		}
		if len(e.Request.URL.RawQuery) > maxQuery {
			return refuse(http.StatusRequestURITooLong, "The request is too long.")
		}
		// The library would answer some modes with a page that sends a form.
		if mode := e.Request.URL.Query().Get("response_mode"); mode != "" && mode != "query" {
			return refuse(http.StatusBadRequest, "This response mode is not supported.")
		}
		if ok, _ := perAddress.Allow(network(e.RealIP()), time.Now()); !ok {
			return refuse(http.StatusTooManyRequests, "Too many requests. Wait a minute and try again.")
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			return refuse(http.StatusServiceUnavailable, "The server is busy. Try again.")
		}

		// The library reports a problem by sending the browser to the app. Nobody
		// has agreed to go there yet, so show the problem here instead.
		w := &noRedirect{ResponseWriter: e.Response}
		e.Response = w
		err := e.Next()
		e.Response = w.ResponseWriter
		if err != nil || w.location == nil {
			return err
		}
		q := w.location.Query()
		if q.Get("error") == "" {
			q, _ = url.ParseQuery(w.location.Fragment) // where some response types expect it
		}
		message := cmp.Or(q.Get("error_description"), "The app sent a wrong request.")
		return refuse(http.StatusBadRequest, message)
	}
}

// network returns what one visitor usually has: an IPv4 address, or an IPv6
// network, in which they can pick any address.
func network(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil || addr.Unmap().Is4() {
		return ip
	}
	prefix, err := addr.WithZone("").Prefix(64)
	if err != nil {
		return ip
	}
	return prefix.String()
}

// noRedirect keeps a redirect from being sent.
type noRedirect struct {
	http.ResponseWriter
	location *url.URL
}

func (w *noRedirect) WriteHeader(status int) {
	if status < 300 || status > 399 {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	w.location, _ = url.Parse(w.Header().Get("Location"))
	if w.location == nil {
		w.location = &url.URL{}
	}
	w.Header().Del("Location")
}

func (w *noRedirect) Write(p []byte) (int, error) {
	if w.location != nil {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

func (s *server) profile(resources goidc.Resources) (oauth.Profile, bool) {
	if len(resources) != 1 {
		return oauth.Profile{}, false
	}
	i := slices.IndexFunc(s.cfg.Profiles, func(p oauth.Profile) bool { return p.Resource == string(resources[0]) })
	if i < 0 {
		return oauth.Profile{}, false
	}
	return s.cfg.Profiles[i], true
}

// consent runs when the page opens and each time its form is sent.
func (s *server) consent(w http.ResponseWriter, r *http.Request, as *goidc.AuthnSession, c *goidc.Client) (goidc.Status, error) {
	p, ok := s.profile(as.Resources)
	if !ok {
		return goidc.StatusFailure, goidc.NewError(goidc.ErrorCodeInvalidTarget, "exactly one known resource is required")
	}
	// A client that asks for nothing in particular gets everything the profile
	// has, as shown on the page.
	scopes := strings.Fields(as.Scopes)
	if len(scopes) == 0 {
		scopes = p.Scopes
	}
	for _, scope := range scopes {
		if !slices.Contains(p.Scopes, scope) {
			return goidc.StatusFailure, goidc.NewError(goidc.ErrorCodeInvalidScope, "scope "+scope+" is not available here")
		}
	}

	show := func(problem string) (goidc.Status, error) {
		err := s.cfg.UI.Consent(w, r, oauth.ConsentRequest{
			Action:      s.cfg.Issuer + oauth.PathPrefix + "/authorize/" + as.ID,
			Profile:     p,
			Scopes:      scopes,
			ClientID:    c.ID,
			ClientName:  c.Name,
			RedirectURI: as.RedirectURI,
			Problem:     problem,
		})
		if err != nil {
			return goidc.StatusFailure, err
		}
		return goidc.StatusPending, nil
	}

	if r.Method != http.MethodPost {
		return show("")
	}
	switch r.PostFormValue(oauth.FieldDecision) {
	case oauth.DecisionApprove:
	case oauth.DecisionDeny:
		return goidc.StatusFailure, goidc.NewError(goidc.ErrorCodeAccessDenied, "the request was denied")
	default:
		return show("Choose whether to allow access.")
	}

	token := r.PostFormValue(oauth.FieldToken)
	account, err := s.cfg.App.FindAuthRecordByToken(token, core.TokenTypeAuth)
	if err != nil || !auth.FromSignIn(token) {
		return show("Sign in first.")
	}
	if account.Collection().Name != p.AuthCollection {
		return show("This account cannot be used here.")
	}

	as.Subject = account.Id
	as.GrantedScopes = strings.Join(scopes, " ")
	as.GrantedResources = as.Resources
	as.Store = map[string]any{
		keyCollection: account.Collection().Id,
		keyTokenKey:   hash(account.TokenKey()),
		keyProfile:    p.Name,
		keyClientName: c.Name,
	}
	return goidc.StatusSuccess, nil
}

func (s *server) renderError(w http.ResponseWriter, r *http.Request, err error) error {
	status, message := http.StatusInternalServerError, "Something went wrong."
	var known goidc.Error
	if errors.As(err, &known) {
		status, message = known.StatusCode(), known.Description
	}
	return s.cfg.UI.Error(w, r, status, message)
}

func (s *server) VerifyToken(ctx context.Context, token string) (*oauth.Identity, error) {
	// Look the token up first. The library's own check also accepts refresh
	// tokens, which must never work as access tokens.
	if _, err := s.store.Token(ctx, token); err != nil {
		return nil, tokenError(err)
	}
	info, _, err := s.op.Introspect(ctx, token)
	if err != nil {
		return nil, tokenError(err)
	}
	p, ok := s.profile(info.ResourceAudiences)
	if !info.IsActive || !ok {
		return nil, oauth.ErrInvalidToken
	}
	grant, err := s.store.find(migrations.OAuthGrants, "id", info.GrantID)
	if err != nil {
		return nil, tokenError(err)
	}
	account, err := s.store.account(grant)
	if err != nil {
		return nil, tokenError(err)
	}
	// The config may have changed since the app was connected.
	if account.Collection().Name != p.AuthCollection {
		return nil, oauth.ErrInvalidToken
	}
	scopes := slices.DeleteFunc(strings.Fields(info.Scopes), func(s string) bool { return !slices.Contains(p.Scopes, s) })
	return &oauth.Identity{
		Account:    account,
		Profile:    p.Name,
		Scopes:     scopes,
		GrantID:    grant.Id,
		ClientID:   info.ClientID,
		ClientName: grant.GetString("clientName"),
		ExpiresAt:  time.Unix(int64(info.ExpiresAt), 0),
	}, nil
}

func tokenError(err error) error {
	if errors.Is(err, goidc.ErrNotFound) {
		return oauth.ErrInvalidToken
	}
	return err
}

func (s *server) ListGrants(_ context.Context, account *core.Record) ([]oauth.Grant, error) {
	return s.list(s.store.grantsOf(account))
}

func (s *server) ListAllGrants(context.Context) ([]oauth.Grant, error) {
	return s.list(s.store.grantsOf(nil))
}

func (s *server) list(rows []*core.Record, err error) ([]oauth.Grant, error) {
	if err != nil {
		return nil, err
	}
	grants := make([]oauth.Grant, 0, len(rows))
	for _, r := range rows {
		grants = append(grants, oauth.Grant{
			ID:         r.Id,
			Collection: r.GetString("collectionRef"),
			Account:    r.GetString("recordRef"),
			Profile:    r.GetString("profile"),
			ClientID:   r.GetString("clientId"),
			ClientName: r.GetString("clientName"),
			Scopes:     strings.Fields(r.GetString("scopes")),
			Created:    r.GetDateTime("created").Time(),
			LastUsed:   r.GetDateTime("updated").Time(),
			ExpiresAt:  time.Unix(int64(r.GetInt("expires")), 0),
		})
	}
	return grants, nil
}

func (s *server) RevokeGrant(_ context.Context, id string) error {
	if _, err := s.store.find(migrations.OAuthGrants, "id", id); err != nil {
		if errors.Is(err, goidc.ErrNotFound) {
			return oauth.ErrGrantNotFound
		}
		return err
	}
	return s.store.deleteGrant(id)
}
