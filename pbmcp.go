// Package pbmcp adds an MCP server to PocketBase. One file, mcp.yaml, decides
// what it exposes.
//
// The Docker image needs no Go code. Import this package to add tools, jobs or
// resources written in Go, in a binary of your own:
//
//	app := pocketbase.New()
//	srv := pbmcp.MustRegister(app, pbmcp.Config{})
//	srv.AddTool(pbmcp.Tool{...})
//	if err := app.Start(); err != nil {
//		log.Fatal(err)
//	}
package pbmcp

import (
	_ "embed"

	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	setup "github.com/xprees/pocketbase-mcp/internal/app"
	"github.com/xprees/pocketbase-mcp/internal/config"
	"github.com/xprees/pocketbase-mcp/internal/custom"
	"github.com/xprees/pocketbase-mcp/internal/server"
)

//go:embed mcp.schema.json
var schema []byte

// Config has the options of Register. All are optional.
type Config struct {
	// File is the MCP config file. The --mcpConfig flag replaces it. The default
	// is mcp.yaml next to pb_data.
	File string
	// Version is shown by --version, next to the version of PocketBase.
	Version string
}

// Server adds Go code to the MCP server.
type Server struct {
	registry *custom.Registry
}

// MustRegister is Register, but it panics if something fails.
func MustRegister(app *pocketbase.PocketBase, cfg Config) *Server {
	s, err := Register(app, cfg)
	if err != nil {
		panic(err)
	}
	return s
}

// Register adds the MCP server, the --mcpConfig flag and the "mcp" command.
// PocketBase then does not start without a valid config.
//
// It also sets up JS hooks, JS migrations, the "migrate" command and the static
// files of pb_public, as in the Docker image. Do not register PocketBase's jsvm
// or migratecmd plugins again.
func Register(app *pocketbase.PocketBase, cfg Config) (*Server, error) {
	s := &Server{registry: custom.NewRegistry()}
	if cfg.Version == "" {
		cfg.Version = "pocketbase-mcp " + server.Version()
	}
	app.RootCmd.PersistentFlags().StringVar(&cfg.File, "mcpConfig", cfg.File, "the MCP config file (default: mcp.yaml next to pb_data)")
	if err := setup.Setup(app, cfg.Version, s.registry.BindJS); err != nil {
		return nil, err
	}
	load := func() (*config.Config, error) {
		if cfg.File == "" {
			return server.Load(server.ConfigPath(app), schema, s.registry)
		}
		return server.Load(cfg.File, schema, s.registry)
	}
	app.RootCmd.AddCommand(server.Command(app, load))
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		mcp, err := load()
		if err != nil {
			return err
		}
		return server.Serve(e, mcp, s.registry)
	})
	return s, nil
}
