package migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

const (
	OAuthSessions = "_mcpOAuthSessions"
	OAuthClients  = "_mcpOAuthClients"
	OAuthGrants   = "_mcpOAuthGrants"
	OAuthTokens   = "_mcpOAuthTokens"
)

func init() {
	core.SystemMigrations.Register(func(app core.App) error {
		hash := func(name string) core.Field {
			return &core.TextField{Name: name, System: true, Hidden: true, Max: 64}
		}
		text := func(name string) core.Field {
			return &core.TextField{Name: name, System: true, Max: 4096}
		}
		doc := &core.JSONField{Name: "doc", System: true, Hidden: true, MaxSize: 200_000}
		// Unix seconds, so that cleanup can compare it in SQL.
		expires := &core.NumberField{Name: "expires", System: true, OnlyInt: true}

		sessions := newCollection(OAuthSessions, hash("hash"), expires, doc)
		sessions.AddIndex("idx_mcpOAuthSessions_hash", true, "hash", "")

		clients := newCollection(OAuthClients, hash("hash"), text("clientId"), expires, doc)
		clients.AddIndex("idx_mcpOAuthClients_hash", true, "hash", "")

		grants := newCollection(OAuthGrants,
			text("collectionRef"), text("recordRef"), text("profile"),
			text("clientId"), text("clientName"), text("scopes"),
			hash("codeHash"), hash("refreshHash"), hash("tokenKeyHash"),
			&core.BoolField{Name: "redeemed", System: true},
			&core.NumberField{Name: "version", System: true, OnlyInt: true},
			expires, doc,
		)
		grants.AddIndex("idx_mcpOAuthGrants_code", true, "codeHash", "codeHash != ''")
		grants.AddIndex("idx_mcpOAuthGrants_refresh", true, "refreshHash", "refreshHash != ''")
		grants.AddIndex("idx_mcpOAuthGrants_account", false, "collectionRef, recordRef", "")

		if err := saveAll(app, sessions, clients, grants); err != nil {
			return err
		}

		tokens := newCollection(OAuthTokens,
			hash("hash"),
			// "access" is an access token. "usedRefresh" is a refresh token that
			// was already exchanged, kept to notice when it is used again.
			&core.SelectField{Name: "kind", System: true, Required: true, Values: []string{"access", "usedRefresh"}},
			&core.RelationField{Name: "grant", System: true, Required: true, CollectionId: grants.Id, CascadeDelete: true, MaxSelect: 1},
			expires, doc,
		)
		tokens.AddIndex("idx_mcpOAuthTokens_hash", true, "hash", "")
		tokens.AddIndex("idx_mcpOAuthTokens_grant", false, "`grant`", "")
		return saveAll(app, tokens)
	}, func(app core.App) error {
		for _, name := range []string{OAuthTokens, OAuthGrants, OAuthClients, OAuthSessions} {
			c, err := app.FindCollectionByNameOrId(name)
			if err != nil {
				return err
			}
			c.System = false
			if err := app.Delete(c); err != nil {
				return err
			}
		}
		return nil
	})
}

// newCollection returns a system collection without API rules, so only
// superusers can read it.
func newCollection(name string, fields ...core.Field) *core.Collection {
	c := core.NewBaseCollection(name)
	c.System = true
	c.Fields.Add(fields...)
	c.Fields.Add(
		&core.AutodateField{Name: "created", System: true, OnCreate: true},
		&core.AutodateField{Name: "updated", System: true, OnCreate: true, OnUpdate: true},
	)
	return c
}

func saveAll(app core.App, collections ...*core.Collection) error {
	for _, c := range collections {
		if err := app.Save(c); err != nil {
			return err
		}
	}
	return nil
}
