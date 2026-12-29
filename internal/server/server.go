// Package server puts everything together: it reads mcp.yaml when PocketBase
// starts and serves one MCP endpoint per profile.
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/google/jsonschema-go/jsonschema"
	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"github.com/xprees/pocketbase-mcp/internal/apikeys"
	"github.com/xprees/pocketbase-mcp/internal/audit"
	"github.com/xprees/pocketbase-mcp/internal/auth"
	"github.com/xprees/pocketbase-mcp/internal/config"
	"github.com/xprees/pocketbase-mcp/internal/connections"
	"github.com/xprees/pocketbase-mcp/internal/custom"
	"github.com/xprees/pocketbase-mcp/internal/dispatch"
	"github.com/xprees/pocketbase-mcp/internal/limit"
	"github.com/xprees/pocketbase-mcp/internal/oauth"
	"github.com/xprees/pocketbase-mcp/internal/oauth/oidc"
	"github.com/xprees/pocketbase-mcp/internal/records"
	"github.com/xprees/pocketbase-mcp/internal/tool"
	"github.com/xprees/pocketbase-mcp/internal/web"
)

// maxRequest is far more than any tool input needs. PocketBase allows 32 MB,
// and the MCP SDK keeps the whole request in memory.
const maxRequest = 2 << 20

const metadataPrefix = "/.well-known/oauth-protected-resource"

// ConfigPath returns where mcp.yaml is by default: next to pb_data.
func ConfigPath(app core.App) string { return filepath.Join(app.DataDir(), "..", "mcp.yaml") }

// Load reads the config. MCP_PUBLIC_URL replaces publicUrl, so that one image can
// run on staging and in production. reg has what is defined in code. Load does not
// look at the database yet.
func Load(path string, schema []byte, reg *custom.Registry) (*config.Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("the MCP server needs a config file: %w", err)
	}
	cfg, err := config.Parse(raw, schema, os.Getenv("MCP_PUBLIC_URL"))
	if err == nil {
		err = reg.Resolve(cfg)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return cfg, nil
}

type server struct {
	app        core.App
	cfg        *config.Config
	keys       *apikeys.Keys
	oauth      oauth.AuthServer // nil when no profile uses it
	dispatcher *dispatch.Dispatcher
	registry   *custom.Registry
	jobs       *custom.Jobs
	crons      *custom.Crons
	audit      *audit.Log
	sdkLogger  *slog.Logger
	limits     map[string]*limit.Limiter // by profile
}

// Serve mounts the MCP server and then lets PocketBase start. It must run in
// the OnServe hook, because by then the migrations are done.
func Serve(e *core.ServeEvent, cfg *config.Config, reg *custom.Registry) error {
	return serve(e, cfg, reg, nil)
}

// serve takes the HTTP client that fetches client documents. nil is the real one.
func serve(e *core.ServeEvent, cfg *config.Config, reg *custom.Registry, client *http.Client) error {
	if err := cfg.Check(e.App); err != nil {
		return fmt.Errorf("mcp.yaml: %w", err)
	}
	s := &server{app: e.App, cfg: cfg, keys: apikeys.New(e.App, cfg), dispatcher: dispatch.New(e.App), registry: reg, crons: custom.NewCrons(e.App), sdkLogger: slog.New(quiet{e.App.Logger().Handler()})}
	var err error
	if s.jobs, err = custom.NewJobs(e.App, s.dispatcher); err != nil {
		return err
	}
	if s.audit, err = audit.New(e.App, cfg.AuditDays); err != nil {
		return err
	}
	s.limits = map[string]*limit.Limiter{}
	for _, p := range cfg.Sorted() {
		s.limits[p.Name] = limit.New(p.RateLimit)
	}
	e.Router.Bind(s.dispatcher.Middleware())
	reg.Mount(e.Router)
	s.crons.Mount(e.Router)
	ui, err := web.New(web.DefaultDir(s.app), s.app.IsDev())
	if err != nil {
		return err
	}
	if err := ui.Mount(e.Router, s.connectionPages()); err != nil {
		return err
	}
	if err := s.mountOAuth(e, ui, client); err != nil {
		return err
	}
	s.keys.Mount(e.Router)
	connections.New(e.App, cfg, s.keys, s.oauth).Mount(e.Router)
	for _, p := range cfg.Sorted() {
		if err := s.mountProfile(e, p); err != nil {
			return err
		}
	}
	if err := e.Next(); err != nil {
		return err
	}
	// Only now have all hooks added their routes and cron jobs.
	if err := custom.CheckRoutes(e, cfg); err != nil {
		return fmt.Errorf("mcp.yaml: %w", err)
	}
	s.dispatcher.SetHandler(e.Server.Handler)
	return nil
}

func (s *server) connectionPages() []web.ConnectionsPage {
	var pages []web.ConnectionsPage
	for _, p := range s.cfg.Sorted() {
		pages = append(pages, web.ConnectionsPage{
			Profile: p.Name, AuthCollection: p.AuthCollection, Endpoint: s.cfg.Resource(p), Scopes: p.Scopes(),
			CreateKeys: p.Auth.APIKeys && slices.Contains(p.Auth.APIKeyCreators, config.CreatorSelf), MaxDays: p.Auth.APIKeyMaxDays,
		})
	}
	return pages
}

func (s *server) mountOAuth(e *core.ServeEvent, ui oauth.UI, client *http.Client) error {
	cfg := oauth.Config{App: s.app, Issuer: s.cfg.PublicURL, UI: ui, HTTPClient: client}
	for _, p := range s.cfg.Sorted() {
		if p.Auth.CIMD {
			cfg.Profiles = append(cfg.Profiles, oauth.Profile{
				Name: p.Name, Resource: s.cfg.Resource(p), AuthCollection: p.AuthCollection, Scopes: p.Scopes(),
			})
		}
	}
	if len(cfg.Profiles) == 0 {
		return nil
	}
	var err error
	if s.oauth, err = oidc.New(cfg); err != nil {
		return err
	}
	return s.oauth.Mount(e.Router)
}

func (s *server) mountProfile(e *core.ServeEvent, p *config.Profile) error {
	if p.AuthCollection == core.CollectionNameSuperusers {
		s.app.Logger().Warn("API rules do not apply to this MCP profile. Only mcp.yaml limits it", "profile", p.Name)
	}
	set, err := records.New(s.app, s.dispatcher, p)
	if err != nil {
		return err
	}

	extra, err := custom.New(s.app, s.dispatcher, s.registry, s.jobs, s.crons, p)
	if err != nil {
		return err
	}

	meta := &oauthex.ProtectedResourceMetadata{
		Resource: s.cfg.Resource(p), ScopesSupported: p.Scopes(), BearerMethodsSupported: []string{"header"},
	}
	if p.Auth.CIMD {
		meta.AuthorizationServers = []string{s.cfg.PublicURL}
	}
	e.Router.GET(metadataPrefix+p.Path, apis.WrapStdHandler(mcpauth.ProtectedResourceMetadataHandler(meta)))

	handler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server { return s.build(p, set, extra, r) }, &mcp.StreamableHTTPOptions{
		Stateless: true,
		Logger:    s.sdkLogger,
		// It would refuse a reverse proxy on the same machine. checkOrigin and
		// the bearer token already stop DNS rebinding.
		DisableLocalhostProtection: true,
	})
	protected := s.checkOrigin(mcpauth.RequireBearerToken(s.verifier(p), &mcpauth.RequireBearerTokenOptions{
		ResourceMetadataURL: s.cfg.PublicURL + metadataPrefix + p.Path,
	})(handler))
	// One route per method: Any conflicts with the static file route.
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		// PocketBase would refuse our tokens before we see them.
		e.Router.Route(method, p.Path, apis.WrapStdHandler(protected)).
			Unbind(apis.DefaultRejectUnknownTokenMiddlewareId, apis.DefaultBodyLimitMiddlewareId).
			Bind(apis.BodyLimit(maxRequest))
	}
	return nil
}

// checkOrigin refuses calls from other websites. Clients outside a browser send
// no Origin header.
func (s *server) checkOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); origin != "" && !strings.EqualFold(origin, s.cfg.PublicURL) {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

const callerKey = "caller"

// verifier accepts API keys and OAuth tokens of one profile.
func (s *server) verifier(p *config.Profile) mcpauth.TokenVerifier {
	return func(ctx context.Context, token string, _ *http.Request) (*mcpauth.TokenInfo, error) {
		caller, err := s.caller(ctx, p, token)
		if err != nil {
			if errors.Is(err, apikeys.ErrInvalid) || errors.Is(err, oauth.ErrInvalidToken) {
				return nil, mcpauth.ErrInvalidToken
			}
			// The client would see the error text.
			s.app.Logger().Error("Could not check an MCP token", "profile", p.Name, "error", err)
			return nil, errors.New("internal error")
		}
		return &mcpauth.TokenInfo{
			Scopes: caller.Scopes, Expiration: caller.ExpiresAt, UserID: caller.Account.Id,
			Extra: map[string]any{callerKey: caller},
		}, nil
	}
}

func (s *server) caller(ctx context.Context, p *config.Profile, token string) (*auth.Caller, error) {
	var caller *auth.Caller
	switch {
	case strings.HasPrefix(token, apikeys.Prefix):
		var err error
		if caller, err = s.keys.Verify(token); err != nil {
			return nil, err
		}
	case s.oauth != nil:
		id, err := s.oauth.VerifyToken(ctx, token)
		if err != nil {
			return nil, err
		}
		caller = &auth.Caller{
			Account: id.Account, Profile: id.Profile, Scopes: id.Scopes,
			Connection: id.GrantID, App: id.ClientName, ExpiresAt: id.ExpiresAt,
		}
	default:
		return nil, oauth.ErrInvalidToken
	}
	// One server issues the tokens of every profile.
	if caller.Profile != p.Name {
		return nil, oauth.ErrInvalidToken
	}
	// The rule that decides who may sign in. Checking it on every call means
	// that a blocked account loses its connections too.
	allowed, err := s.app.CanAccessRecord(caller.Account, &core.RequestInfo{Context: core.RequestInfoContextDefault}, caller.Account.Collection().AuthRule)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, oauth.ErrInvalidToken
	}
	return caller, nil
}

// build makes the MCP server for one request, with only the tools and resources
// that this caller may use.
func (s *server) build(p *config.Profile, set *records.Set, extra *custom.Set, r *http.Request) *mcp.Server {
	capabilities := &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}}
	if extra.HasResources() {
		capabilities.Resources = &mcp.ResourceCapabilities{}
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: "pocketbase-mcp", Title: p.Name, Version: Version()}, &mcp.ServerOptions{
		Logger:       s.sdkLogger,
		Capabilities: capabilities,
		// Unset would mean "public", so a shared cache could mix up accounts.
		SetCacheable: func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) {
			if c.CacheScope == "" {
				c.CacheScope = "private"
			}
		},
	})
	info := mcpauth.TokenInfoFromContext(r.Context())
	if info == nil {
		return srv
	}
	caller, ok := info.Extra[callerKey].(*auth.Caller)
	if !ok {
		return srv
	}
	tools := slices.DeleteFunc(set.Tools(), func(t tool.Tool) bool { return !caller.Has(t.Scope) })
	tools = append(tools, extra.Tools(caller)...)
	resources := extra.Resources(caller)
	srv.AddReceivingMiddleware(s.watch(caller, tools, resources))
	for _, t := range tools {
		srv.AddTool(&mcp.Tool{Name: t.Name, Description: t.Description, InputSchema: t.Input, Annotations: t.Annotations}, s.handler(t, caller, r))
	}
	for _, res := range resources {
		read := s.reader(res, caller, r)
		if res.Template {
			srv.AddResourceTemplate(&mcp.ResourceTemplate{Name: res.Name, Description: res.Description, URITemplate: res.URI, MIMEType: res.MIMEType}, read)
		} else {
			srv.AddResource(&mcp.Resource{Name: res.Name, Description: res.Description, URI: res.URI, MIMEType: res.MIMEType}, read)
		}
	}
	return srv
}

func (s *server) handler(t tool.Tool, caller *auth.Caller, r *http.Request) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (_ *mcp.CallToolResult, err error) {
		fail := func(err error) (*mcp.CallToolResult, error) {
			message := "Internal error."
			var known tool.Error
			if errors.As(err, &known) {
				message = string(known)
			} else {
				s.app.Logger().Error("An MCP tool failed", "tool", t.Name, "profile", caller.Profile, "error", err)
			}
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: message}}}, nil
		}
		// The SDK runs this in its own goroutine, where a panic stops the process.
		defer func() {
			if v := recover(); v != nil {
				s.app.Logger().Error("An MCP tool panicked", "tool", t.Name, "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
				err = errors.New("internal error")
			}
		}()

		input, err := parseInput(t.Input, req.Params.Arguments)
		if err != nil {
			return fail(err)
		}
		result, err := t.Call(ctx, tool.Call{Caller: caller, HTTP: r, Input: input})
		if err != nil {
			return fail(err)
		}
		text, isJSON, err := encode(result)
		if err != nil {
			return fail(err)
		}
		out := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
		if isJSON && strings.HasPrefix(text, "{") { // only objects are allowed there
			out.StructuredContent = json.RawMessage(text)
		}
		return out, nil
	}
}

func encode(result any) (text string, isJSON bool, err error) {
	if text, ok := result.(string); ok {
		return text, false, nil
	}
	raw, err := json.Marshal(result)
	return string(raw), true, err
}

// reader is the same as handler, for a resource.
func (s *server) reader(res tool.Resource, caller *auth.Caller, r *http.Request) mcp.ResourceHandler {
	return func(ctx context.Context, req *mcp.ReadResourceRequest) (_ *mcp.ReadResourceResult, err error) {
		defer func() {
			if v := recover(); v != nil {
				s.app.Logger().Error("An MCP resource panicked", "resource", res.Name, "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
				err = errors.New("internal error")
			}
		}()
		fail := func(err error) (*mcp.ReadResourceResult, error) {
			var known tool.Error
			if errors.As(err, &known) {
				return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: string(known)}
			}
			s.app.Logger().Error("An MCP resource failed", "resource", res.Name, "profile", caller.Profile, "error", err)
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "Internal error."}
		}
		params, ok := res.Params(req.Params.URI)
		if !ok {
			return nil, mcp.ResourceNotFoundError(req.Params.URI)
		}
		if err := validateInput(res.Input, params); err != nil {
			return fail(err)
		}
		result, err := res.Read(ctx, tool.Call{Caller: caller, HTTP: r, Input: params})
		if err != nil {
			return fail(err)
		}
		text, _, err := encode(result)
		if err != nil {
			return fail(err)
		}
		return &mcp.ReadResourceResult{
			Cacheable: mcp.Cacheable{TTLMs: res.CacheSeconds * 1000, CacheScope: res.CacheScope},
			Contents:  []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: res.MIMEType, Text: text}},
		}, nil
	}
}

func parseInput(schema map[string]any, raw json.RawMessage) (map[string]any, error) {
	input := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &input); err != nil {
			return nil, tool.Error("The arguments must be an object.")
		}
		if input == nil { // some clients send null for no arguments
			input = map[string]any{}
		}
	}
	return input, validateInput(schema, input)
}

func validateInput(schema, input map[string]any) error {
	asJSON, err := json.Marshal(schema)
	if err != nil {
		return err
	}
	s := &jsonschema.Schema{}
	if err := json.Unmarshal(asJSON, s); err != nil {
		return err
	}
	resolved, err := s.Resolve(nil)
	if err != nil {
		return err
	}
	if err := resolved.Validate(input); err != nil {
		return tool.Error("Invalid arguments: " + err.Error())
	}
	return nil
}

// Version returns the version of this module, also when a project imports it.
func Version() string {
	const module = "github.com/xprees/pocketbase-mcp"
	if info, ok := debug.ReadBuildInfo(); ok {
		if info.Main.Path == module && info.Main.Version != "" {
			return info.Main.Version
		}
		if i := slices.IndexFunc(info.Deps, func(m *debug.Module) bool { return m.Path == module }); i >= 0 {
			return info.Deps[i].Version
		}
	}
	return "(unknown)"
}
