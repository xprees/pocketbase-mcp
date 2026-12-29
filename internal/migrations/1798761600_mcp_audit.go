package migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

const Audit = "_mcpAudit"

// How a call ended.
const (
	AuditOK      = "ok"
	AuditFailed  = "failed"  // refused by a rule or a check, or an error
	AuditUnknown = "unknown" // no such tool or resource for this connection
	AuditLimited = "limited" // too many calls
)

func init() {
	core.SystemMigrations.Register(func(app core.App) error {
		text := func(name string) core.Field {
			return &core.TextField{Name: name, System: true, Max: 4096}
		}
		audit := newCollection(Audit,
			text("profile"), text("collectionRef"), text("recordRef"), text("connection"), text("app"),
			&core.SelectField{Name: "kind", System: true, Values: []string{"tool", "resource"}},
			text("name"), text("collection"), text("record"),
			&core.SelectField{Name: "outcome", System: true, Values: []string{AuditOK, AuditFailed, AuditUnknown, AuditLimited}},
			// Milliseconds.
			&core.NumberField{Name: "duration", System: true, OnlyInt: true},
		)
		audit.AddIndex("idx_mcpAudit_created", false, "created", "")
		audit.AddIndex("idx_mcpAudit_account", false, "collectionRef, recordRef, created", "")
		return saveAll(app, audit)
	}, func(app core.App) error {
		c, err := app.FindCollectionByNameOrId(Audit)
		if err != nil {
			return err
		}
		c.System = false
		return app.Delete(c)
	})
}
