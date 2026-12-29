// Package connections lets people see and end what is connected to their
// account: apps that signed in, and API keys.
package connections

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"

	"github.com/xprees/pocketbase-mcp/internal/apikeys"
	"github.com/xprees/pocketbase-mcp/internal/config"
	"github.com/xprees/pocketbase-mcp/internal/oauth"
)

const (
	path      = "/api/mcp/connections"
	adminPath = "/api/mcp/admin/connections"

	typeApp = "app"
	typeKey = "key"
)

var errNotFound = errors.New("connection not found")

// Connections joins the apps and keys.
type Connections struct {
	app   core.App
	cfg   *config.Config
	keys  *apikeys.Keys
	oauth oauth.AuthServer // nil when no profile uses it
}

func New(app core.App, cfg *config.Config, keys *apikeys.Keys, server oauth.AuthServer) *Connections {
	return &Connections{app: app, cfg: cfg, keys: keys, oauth: server}
}

// Connection is what the endpoints return. It never holds a secret or a hash.
type Connection struct {
	ID        string    `json:"id"`
	Type      string    `json:"type"`
	Profile   string    `json:"profile"`
	Name      string    `json:"name"`
	ClientID  string    `json:"clientId,omitempty"` // apps
	Prefix    string    `json:"prefix,omitempty"`   // keys
	Scopes    []string  `json:"scopes"`
	Created   time.Time `json:"created"`
	LastUsed  time.Time `json:"lastUsed,omitzero"`
	ExpiresAt time.Time `json:"expiresAt"`
	Account   *Account  `json:"account,omitempty"` // only for superusers
}

type Account struct {
	Collection string `json:"collection"`
	ID         string `json:"id"`
}

// Mount adds the endpoints. They accept any PocketBase token, also one from the
// impersonate endpoint, because they only show and end connections. PocketBase
// does not know our keys and tokens.
func (c *Connections) Mount(r *router.Router[*core.RequestEvent]) {
	r.GET(path, func(e *core.RequestEvent) error {
		all, err := c.of(e.Request.Context(), e.Auth)
		if err != nil {
			return e.InternalServerError("", err)
		}
		return respond(e, all)
	}).Bind(apis.RequireAuth())

	r.DELETE(path+"/{id}", func(e *core.RequestEvent) error {
		ctx, id := e.Request.Context(), e.Request.PathValue("id")
		all, err := c.of(ctx, e.Auth)
		if err != nil {
			return e.InternalServerError("", err)
		}
		// Do not say whether someone else has a connection with this ID.
		if !slices.ContainsFunc(all, func(x Connection) bool { return x.ID == id }) {
			return e.NotFoundError("Connection not found.", nil)
		}
		return c.end(e, id)
	}).Bind(apis.RequireAuth())

	r.GET(adminPath, func(e *core.RequestEvent) error {
		all, err := c.all(e.Request.Context())
		if err != nil {
			return e.InternalServerError("", err)
		}
		q := e.Request.URL.Query()
		if all, err = c.filter(all, q.Get("profile"), q.Get("account"), q.Get("app")); err != nil {
			return e.InternalServerError("", err)
		}
		return respond(e, all)
	}).Bind(apis.RequireSuperuserAuth())

	r.DELETE(adminPath+"/{id}", func(e *core.RequestEvent) error {
		return c.end(e, e.Request.PathValue("id"))
	}).Bind(apis.RequireSuperuserAuth())
}

func respond(e *core.RequestEvent, all []Connection) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	return e.JSON(http.StatusOK, map[string]any{"items": all})
}

func (c *Connections) end(e *core.RequestEvent, id string) error {
	err := c.Revoke(e.Request.Context(), id)
	if errors.Is(err, errNotFound) {
		return e.NotFoundError("Connection not found.", nil)
	}
	if err != nil {
		return e.InternalServerError("", err)
	}
	return e.NoContent(http.StatusNoContent)
}

// Revoke ends a connection at once. It does not check who asks.
func (c *Connections) Revoke(ctx context.Context, id string) error {
	err := c.keys.Revoke(id)
	if !errors.Is(err, apikeys.ErrNotFound) {
		return err
	}
	if c.oauth == nil {
		return errNotFound
	}
	err = c.oauth.RevokeGrant(ctx, id)
	if errors.Is(err, oauth.ErrGrantNotFound) {
		return errNotFound
	}
	return err
}

func (c *Connections) of(ctx context.Context, account *core.Record) ([]Connection, error) {
	keys, err := c.keys.List(account)
	if err != nil {
		return nil, err
	}
	var grants []oauth.Grant
	if c.oauth != nil {
		if grants, err = c.oauth.ListGrants(ctx, account); err != nil {
			return nil, err
		}
	}
	all := join(keys, grants)
	for i := range all {
		all[i].Account = nil
	}
	return all, nil
}

func (c *Connections) all(ctx context.Context) ([]Connection, error) {
	keys, err := c.keys.ListAll()
	if err != nil {
		return nil, err
	}
	var grants []oauth.Grant
	if c.oauth != nil {
		if grants, err = c.oauth.ListAllGrants(ctx); err != nil {
			return nil, err
		}
	}
	all := join(keys, grants)
	for i := range all {
		if col, err := c.app.FindCachedCollectionByNameOrId(all[i].Account.Collection); err == nil {
			all[i].Account.Collection = col.Name
		}
	}
	return all, nil
}

func join(keys []*apikeys.Key, grants []oauth.Grant) []Connection {
	all := make([]Connection, 0, len(keys)+len(grants))
	for _, g := range grants {
		all = append(all, Connection{
			ID: g.ID, Type: typeApp, Profile: g.Profile, Name: cmp.Or(g.ClientName, g.ClientID), ClientID: g.ClientID, Scopes: g.Scopes,
			Created: g.Created, LastUsed: g.LastUsed, ExpiresAt: g.ExpiresAt.UTC(), Account: &Account{g.Collection, g.Account},
		})
	}
	for _, k := range keys {
		all = append(all, Connection{
			ID: k.ID, Type: typeKey, Profile: k.Profile, Name: k.Name, Prefix: k.Prefix, Scopes: k.Scopes,
			Created: k.Created, LastUsed: k.LastUsed, ExpiresAt: k.ExpiresAt, Account: &Account{k.Collection, k.Account},
		})
	}
	slices.SortStableFunc(all, func(a, b Connection) int { return b.Created.Compare(a.Created) })
	return all
}

// filter keeps connections of a profile, of an account given by its ID or email
// address, and of an app or key given by a part of its name. Empty means any.
func (c *Connections) filter(all []Connection, profile, account, app string) ([]Connection, error) {
	accounts := map[Account]bool{}
	if strings.Contains(account, "@") {
		for _, p := range c.cfg.Profiles {
			r, err := c.app.FindAuthRecordByEmail(p.AuthCollection, account)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, err
			}
			accounts[Account{p.AuthCollection, r.Id}] = true
		}
	}
	return slices.DeleteFunc(all, func(x Connection) bool {
		return profile != "" && x.Profile != profile ||
			account != "" && x.Account.ID != account && !accounts[*x.Account] ||
			app != "" && x.ClientID != app && !strings.Contains(strings.ToLower(x.Name), strings.ToLower(app))
	}), nil
}
