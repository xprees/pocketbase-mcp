package migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

const Jobs = "_mcpJobs"

// The states of a job.
const (
	JobRunning   = "running"
	JobSucceeded = "succeeded"
	JobFailed    = "failed"
)

func init() {
	core.SystemMigrations.Register(func(app core.App) error {
		text := func(name string) core.Field {
			return &core.TextField{Name: name, System: true, Max: 4096}
		}
		jobs := newCollection(Jobs,
			text("name"), text("profile"), text("collectionRef"), text("recordRef"),
			&core.SelectField{Name: "state", System: true, Required: true, Values: []string{JobRunning, JobSucceeded, JobFailed}},
			&core.NumberField{Name: "progress", System: true, OnlyInt: true},
			text("message"), text("error"),
			// Larger than any answer that the server accepts from a handler.
			&core.JSONField{Name: "result", System: true, MaxSize: 2 << 20},
			&core.DateField{Name: "finished", System: true},
		)
		jobs.AddIndex("idx_mcpJobs_state", false, "state", "")
		jobs.AddIndex("idx_mcpJobs_finished", false, "finished", "")
		return saveAll(app, jobs)
	}, func(app core.App) error {
		c, err := app.FindCollectionByNameOrId(Jobs)
		if err != nil {
			return err
		}
		c.System = false
		return app.Delete(c)
	})
}
