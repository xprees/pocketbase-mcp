# PocketBase MCP

[PocketBase](https://ganigeorgiev.com) with an MCP server, as a Docker image and a Go module. One file, `mcp.yaml`, decides which collections, operations and tools an AI client may use.

**In development.** No image has been released. Record tools and API keys work; custom tools, resources and the page for managing connections do not exist yet. See [PLAN.md](PLAN.md) for the decisions and progress.

## Try it

[examples/minimal](examples/minimal) lets people read, create and change their own notes.

```bash
docker build -t pocketbase-mcp:dev .
```

```bash
docker run -d --name pbmcp -p 127.0.0.1:8080:8080 -v pbmcp_data:/pb/pb_data \
  -v "$PWD/examples/minimal/mcp.yaml:/pb/mcp.yaml:ro" \
  -v "$PWD/examples/minimal/pb_migrations:/pb/pb_migrations:ro" \
  -v "$PWD/examples/minimal/pb_hooks:/pb/pb_hooks:ro" \
  pocketbase-mcp:dev
```

Create a superuser, then add an account to `users` in the dashboard at `http://localhost:8080/_/`:

```bash
docker exec pbmcp /pb/pocketbase superuser upsert you@example.com a-long-password
```

```bash
docker exec pbmcp /pb/pocketbase mcp keys create --profile users --account ada@example.com --name laptop
```

Connect a client to `http://localhost:8080/mcp` with the header `Authorization: Bearer KEY`.

## Development

Needs the Go version in `go.mod`, and Docker for the image.

```bash
scripts/check.sh
```

```bash
docker build -t candidate:test . && scripts/smoke.sh --example minimal candidate:test
```

To test sign-in with a real MCP client, see [cmd/signintest](cmd/signintest/README.md).

## Licence

[MIT](LICENSE)
