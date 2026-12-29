// Command pocketbase is the binary in the Docker image.
package main

import (
	"log"

	"ganigeorgiev.com/pocketbase/pocketbase"

	pbmcp "github.com/xprees/pocketbase-mcp"
)

// imageVersion is set by the Docker build.
var imageVersion = "dev"

func main() {
	app := pocketbase.New()
	pbmcp.MustRegister(app, pbmcp.Config{Version: "image " + imageVersion})
	if err := app.Start(); err != nil {
		log.Fatal(err)
	}
}
