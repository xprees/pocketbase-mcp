package migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

const APIKeys = "_mcpApiKeys"

func init() {
	core.SystemMigrations.Register(func(app core.App) error {
		text := func(name string) core.Field {
			return &core.TextField{Name: name, System: true, Max: 4096}
		}
		keys := newCollection(APIKeys,
			&core.TextField{Name: "hash", System: true, Hidden: true, Required: true, Max: 64},
			&core.TextField{Name: "tokenKeyHash", System: true, Hidden: true, Required: true, Max: 64},
			text("prefix"), text("name"), text("collectionRef"), text("recordRef"),
			text("profile"), text("scopes"), text("createdBy"),
			// Unix seconds.
			&core.NumberField{Name: "expires", System: true, OnlyInt: true},
			&core.NumberField{Name: "lastUsed", System: true, OnlyInt: true},
		)
		keys.AddIndex("idx_mcpApiKeys_hash", true, "hash", "")
		keys.AddIndex("idx_mcpApiKeys_account", false, "collectionRef, recordRef", "")
		return saveAll(app, keys)
	}, func(app core.App) error {
		c, err := app.FindCollectionByNameOrId(APIKeys)
		if err != nil {
			return err
		}
		c.System = false
		return app.Delete(c)
	})
}
