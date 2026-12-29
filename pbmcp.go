// Package pbmcp adds an MCP server to PocketBase. One file, mcp.yaml, decides
// what it exposes.
package pbmcp

import (
	_ "embed"

	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/xprees/pocketbase-mcp/internal/config"
	_ "github.com/xprees/pocketbase-mcp/internal/migrations"
	"github.com/xprees/pocketbase-mcp/internal/server"
)

//go:embed mcp.schema.json
var schema []byte

// Register adds the MCP server, the --mcpConfig flag and the "mcp" command.
// PocketBase then does not start without a valid config.
func Register(app *pocketbase.PocketBase) {
	var path string
	app.RootCmd.PersistentFlags().StringVar(&path, "mcpConfig", "", "the MCP config file (default: mcp.yaml next to pb_data)")
	load := func() (*config.Config, error) {
		if path == "" {
			return server.Load(server.ConfigPath(app), schema)
		}
		return server.Load(path, schema)
	}
	app.RootCmd.AddCommand(server.Command(app, load))
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		cfg, err := load()
		if err != nil {
			return err
		}
		return server.Serve(e, cfg)
	})
}
