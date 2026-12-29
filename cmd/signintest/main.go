// Command signintest is a temporary server for testing sign-in with real MCP
// clients. It is never released, and Phase 2 of PLAN.md removes it.
//
// It has two MCP endpoints with one tool, whoami:
//
//	/mcp        for accounts in "users"
//	/mcp/admin  for superusers
//
// PUBLIC_URL must be the address that people and clients use.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"github.com/xprees/pocketbase-mcp/internal/app"
	"github.com/xprees/pocketbase-mcp/internal/oauth"
	"github.com/xprees/pocketbase-mcp/internal/oauth/oidc"
	"github.com/xprees/pocketbase-mcp/internal/web"
)

const scope = "profile:read"

func main() {
	pb := app.New("signintest")
	pb.OnServe().BindFunc(func(e *core.ServeEvent) error {
		if err := mount(e, strings.TrimRight(os.Getenv("PUBLIC_URL"), "/")); err != nil {
			return err
		}
		return e.Next()
	})
	if err := pb.Start(); err != nil {
		log.Fatal(err)
	}
}

func mount(e *core.ServeEvent, publicURL string) error {
	paths := map[string]string{"users": "/mcp", "admins": "/mcp/admin"}
	ui, err := web.New(web.DefaultDir(e.App), e.App.IsDev())
	if err != nil {
		return err
	}
	if err := ui.Mount(e.Router); err != nil {
		return err
	}
	cfg := oauth.Config{App: e.App, Issuer: publicURL, UI: ui, Profiles: []oauth.Profile{
		{Name: "users", Resource: publicURL + paths["users"], AuthCollection: "users", Scopes: []string{scope}},
		{Name: "admins", Resource: publicURL + paths["admins"], AuthCollection: core.CollectionNameSuperusers, Scopes: []string{scope}},
	}}
	server, err := oidc.New(cfg)
	if err != nil {
		return err
	}
	if err := server.Mount(e.Router); err != nil {
		return err
	}

	for _, p := range cfg.Profiles {
		path := paths[p.Name]
		metadataPath := "/.well-known/oauth-protected-resource" + path
		e.Router.GET(metadataPath, apis.WrapStdHandler(auth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
			Resource:               p.Resource,
			AuthorizationServers:   []string{publicURL},
			ScopesSupported:        p.Scopes,
			BearerMethodsSupported: []string{"header"},
		})))

		verify := func(ctx context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
			id, err := server.VerifyToken(ctx, token)
			if errors.Is(err, oauth.ErrInvalidToken) || err == nil && id.Profile != p.Name {
				return nil, auth.ErrInvalidToken
			}
			if err != nil {
				return nil, err
			}
			return &auth.TokenInfo{Scopes: id.Scopes, Expiration: id.ExpiresAt, UserID: id.Account.Id, Extra: map[string]any{"identity": id}}, nil
		}
		handler := auth.RequireBearerToken(verify, &auth.RequireBearerTokenOptions{
			ResourceMetadataURL: publicURL + metadataPath,
			Scopes:              p.Scopes,
		})(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return whoami() }, &mcp.StreamableHTTPOptions{Stateless: true}))
		// One route per method: Any conflicts with the static file route.
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
			e.Router.Route(method, path, apis.WrapStdHandler(handler)).Unbind(apis.DefaultRejectUnknownTokenMiddlewareId)
		}
	}
	return nil
}

type whoamiResult struct {
	Email      string   `json:"email"`
	Collection string   `json:"collection"`
	Profile    string   `json:"profile"`
	Scopes     []string `json:"scopes"`
	App        string   `json:"app"`
}

func whoami() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "pocketbase-mcp-signintest", Version: "0"}, &mcp.ServerOptions{
		// Unset would mean "public", so a shared cache could mix up accounts.
		SetCacheable: func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) { c.CacheScope = "private" },
	})
	mcp.AddTool(s, &mcp.Tool{Name: "whoami", Description: "Shows which account is signed in.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, whoamiResult, error) {
			id, ok := req.Extra.TokenInfo.Extra["identity"].(*oauth.Identity)
			if !ok {
				return nil, whoamiResult{}, errors.New("not signed in")
			}
			return nil, whoamiResult{
				Email: id.Account.Email(), Collection: id.Account.Collection().Name,
				Profile: id.Profile, Scopes: id.Scopes, App: id.ClientName,
			}, nil
		})
	return s
}
