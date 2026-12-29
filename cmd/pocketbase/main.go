// Command pocketbase is the binary in the Docker image.
package main

import (
	"log"

	pbmcp "github.com/xprees/pocketbase-mcp"
	"github.com/xprees/pocketbase-mcp/internal/app"
)

// imageVersion is set by the Docker build.
var imageVersion = "dev"

func main() {
	pb := app.New(imageVersion)
	pbmcp.Register(pb)
	if err := pb.Start(); err != nil {
		log.Fatal(err)
	}
}
