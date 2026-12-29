// Package app sets PocketBase up the way every binary in this project needs it.
package app

import (
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"

	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/plugins/jsvm"
	"ganigeorgiev.com/pocketbase/pocketbase/plugins/migratecmd"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
	"github.com/dop251/goja"

	_ "github.com/xprees/pocketbase-mcp/internal/migrations"
)

const pocketbaseModule = "ganigeorgiev.com/pocketbase/pocketbase"

// Setup adds JS hooks, JS migrations and the migrate command. onInit can add
// functions to every JS runtime.
//
// Compared with the official binary it has no self-update command, and it does
// not watch hook files or write migration files unless a flag asks for it.
func Setup(app *pocketbase.PocketBase, version string, onInit func(vm *goja.Runtime)) error {
	pocketbase.Version = pocketbaseVersion()
	app.RootCmd.Version = pocketbase.Version + " (" + version + ")"

	var hooksDir, migrationsDir, publicDir string
	var hooksWatch, automigrate, indexFallback bool
	var hooksPool int
	flags := app.RootCmd.PersistentFlags()
	flags.StringVar(&hooksDir, "hooksDir", "", "the directory with the JS app hooks")
	flags.BoolVar(&hooksWatch, "hooksWatch", false, "auto restart the app on pb_hooks file change")
	flags.IntVar(&hooksPool, "hooksPool", 15, "the total prewarm goja.Runtime instances for the JS app hooks execution")
	flags.StringVar(&migrationsDir, "migrationsDir", "", "the directory with the user defined migrations")
	flags.BoolVar(&automigrate, "automigrate", false, "write a migration file for each collection change in the dashboard")
	flags.StringVar(&publicDir, "publicDir", filepath.Join(filepath.Dir(os.Args[0]), "pb_public"), "the directory to serve static files")
	flags.BoolVar(&indexFallback, "indexFallback", true, "fallback the request to index.html on missing static path")
	// The plugins need the values now. Mistakes are reported when the command runs.
	_ = app.RootCmd.ParseFlags(os.Args[1:])

	err := jsvm.Register(app, jsvm.Config{
		OnInit:        onInit,
		MigrationsDir: migrationsDir,
		HooksDir:      hooksDir,
		HooksWatch:    hooksWatch,
		HooksPoolSize: hooksPool,
	})
	if err != nil {
		return err
	}
	err = migratecmd.Register(app, app.RootCmd, migratecmd.Config{
		TemplateLang: migratecmd.TemplateLangJS,
		Automigrate:  automigrate,
		Dir:          migrationsDir,
	})
	if err != nil {
		return err
	}

	app.OnServe().Bind(&hook.Handler[*core.ServeEvent]{
		Func: func(e *core.ServeEvent) error {
			if !e.Router.HasRoute(http.MethodGet, "/{path...}") {
				e.Router.GET("/{path...}", apis.Static(os.DirFS(publicDir), indexFallback))
			}
			return e.Next()
		},
		Priority: 999, // last, so that projects can have their own route
	})
	return nil
}

func pocketbaseVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, dep := range info.Deps {
			if dep.Path == pocketbaseModule {
				return dep.Version
			}
		}
	}
	return "(unknown)"
}
