// Package auth says who is calling an MCP endpoint.
package auth

import (
	"slices"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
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
