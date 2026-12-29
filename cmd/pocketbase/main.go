// Command pocketbase is the binary in the Docker image.
package main

import (
	"log"

	"github.com/xprees/pocketbase-mcp/internal/app"
)

// imageVersion is set by the Docker build.
var imageVersion = "dev"

func main() {
	if err := app.New(imageVersion).Start(); err != nil {
		log.Fatal(err)
	}
}
