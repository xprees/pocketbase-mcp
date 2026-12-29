# PocketBase MCP

[PocketBase](https://ganigeorgiev.com) with an MCP server, as a Docker image and a Go module. One file, `mcp.yaml`, decides which collections, operations and tools an AI client may use.

**In development.** No image has been released, and the server does not read `mcp.yaml` yet. See [PLAN.md](PLAN.md) for the decisions and progress.

## Development

Needs the Go version in `go.mod`, and Docker for the image.

```bash
scripts/check.sh
```

```bash
docker build -t candidate:test . && scripts/smoke.sh --base-only candidate:test
```

To test sign-in with a real MCP client, see [cmd/signintest](cmd/signintest/README.md).

## Licence

[MIT](LICENSE)
