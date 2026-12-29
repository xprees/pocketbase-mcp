package apikeys

import (
	"errors"
	"net/http"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"

	"github.com/xprees/pocketbase-mcp/internal/config"
)

type createBody struct {
	Name    string   `json:"name"`
	Days    int      `json:"days"`
	Scopes  []string `json:"scopes"`
	Profile string   `json:"profile"` // superusers only
	Account string   `json:"account"` // superusers only: ID or email address
}

// Mount adds the endpoints that create keys. They accept only PocketBase
// sign-ins: PocketBase does not know our keys and tokens.
func (k *Keys) Mount(r *router.Router[*core.RequestEvent]) {
	r.POST("/api/mcp/keys", func(e *core.RequestEvent) error {
		// A token made for limited use must not turn into a longer-lived key.
		if !refreshable(e.Request) {
			return e.ForbiddenError("Sign in again to create an API key.", nil)
		}
		var body createBody
		if err := e.BindBody(&body); err != nil {
			return e.BadRequestError("Invalid request body.", err)
		}
		if body.Profile != "" || body.Account != "" {
			return e.BadRequestError("Keys for other accounts are created at /api/mcp/admin/keys.", nil)
		}
		return k.respond(e, Request{
			Account: e.Auth, Creator: config.CreatorSelf, CreatedBy: "self",
			Name: body.Name, Days: body.Days, Scopes: body.Scopes,
		})
	}).Bind(apis.RequireAuth())

	r.POST("/api/mcp/admin/keys", func(e *core.RequestEvent) error {
		var body createBody
		if err := e.BindBody(&body); err != nil {
			return e.BadRequestError("Invalid request body.", err)
		}
		account, err := k.Account(body.Profile, body.Account)
		if err != nil {
			return apiError(e, err)
		}
		return k.respond(e, Request{
			Account: account, Creator: config.CreatorSuperuser, CreatedBy: "superuser " + e.Auth.Id,
			Name: body.Name, Days: body.Days, Scopes: body.Scopes,
		})
	}).Bind(apis.RequireSuperuserAuth())
}

func (k *Keys) respond(e *core.RequestEvent, in Request) error {
	secret, key, err := k.Create(in)
	if err != nil {
		return apiError(e, err)
	}
	e.Response.Header().Set("Cache-Control", "no-store")
	return e.JSON(http.StatusCreated, struct {
		*Key
		Secret string `json:"key"`
	}{key, secret})
}

func apiError(e *core.RequestEvent, err error) error {
	var refused Refused
	if errors.As(err, &refused) {
		return e.BadRequestError(string(refused), nil)
	}
	return e.InternalServerError("", err)
}

// refreshable reports whether the request carries a token from a real sign-in,
// and not, for example, one from PocketBase's impersonate endpoint.
// PocketBase has already checked the signature.
func refreshable(r *http.Request) bool {
	token := r.Header.Get("Authorization")
	if len(token) > 7 && strings.EqualFold(token[:7], "Bearer ") {
		token = token[7:]
	}
	claims, err := security.ParseUnverifiedJWT(token)
	ok, _ := claims[core.TokenClaimRefreshable].(bool)
	return err == nil && ok
}
