package apikeys

import (
	"errors"
	"net/http"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"

	"github.com/xprees/pocketbase-mcp/internal/auth"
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
		if !auth.FromSignIn(bearer(e.Request)) {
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

// bearer returns the token of a request like PocketBase reads it.
func bearer(r *http.Request) string {
	token := r.Header.Get("Authorization")
	if len(token) > 7 && strings.EqualFold(token[:7], "Bearer ") {
		return token[7:]
	}
	return token
}
