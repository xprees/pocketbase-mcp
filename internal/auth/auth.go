// Package auth says who is calling an MCP endpoint.
package auth

import (
	"slices"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
)

// Caller is an account that connected with an app or an API key.
type Caller struct {
	Account    *core.Record
	Profile    string
	Scopes     []string
	Connection string // ID of the app's grant or the API key
	App        string // name of the app or the API key
	ExpiresAt  time.Time
}

// Has reports whether the connection was given the scope.
func (c *Caller) Has(scope string) bool { return slices.Contains(c.Scopes, scope) }

// FromSignIn reports whether a PocketBase token comes from a real sign-in, and
// not, for example, from PocketBase's impersonate endpoint. A token made for
// limited use must not turn into a longer-lived connection or key.
//
// It does not check the signature: PocketBase must have accepted the token.
func FromSignIn(token string) bool {
	claims, err := security.ParseUnverifiedJWT(token)
	ok, _ := claims[core.TokenClaimRefreshable].(bool)
	return err == nil && ok
}
