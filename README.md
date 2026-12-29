# PocketBase MCP

[PocketBase](https://ganigeorgiev.com) with an MCP server, as a Docker image and a Go module. One file, `mcp.yaml`, decides which collections, operations and tools an AI client may use.

**In development.** No image has been released. Record tools, sign-in, API keys and the connected-apps page work. Custom tools and resources do not exist yet. See [PLAN.md](PLAN.md) for the decisions and progress.

## Try it

[examples/minimal](examples/minimal) lets people read, create and change their own notes.

```bash
docker compose -f examples/minimal/compose.yaml up --build -d
```

Create a superuser, then add an account to `users` in the dashboard at `http://localhost:8080/_/`:

```bash
docker compose -f examples/minimal/compose.yaml exec pocketbase /pb/pocketbase superuser upsert you@example.com a-long-password
```

```bash
docker compose -f examples/minimal/compose.yaml exec pocketbase /pb/pocketbase mcp keys create --profile users --account ada@example.com --name laptop
```

Connect a client to `http://localhost:8080/mcp` with the header `Authorization: Bearer KEY`. People can see and end their connections at `http://localhost:8080/api/mcp/apps`.

### With Claude

Claude needs a public HTTPS address, and the server must reach the internet to read Claude's client document. Put a reverse proxy in front, or deploy `examples/minimal/compose.yaml` with a tool such as Coolify, and set `MCP_PUBLIC_URL=https://your-address.example.com`. Then:

1. In Claude, add a custom connector with the URL `https://your-address.example.com/mcp`.
2. Sign in with the `users` account, and ask Claude to create and list a note.
3. Disconnect Claude at `/api/mcp/apps`. Its next call must fail.

Refused requests are listed under Logs in the dashboard.

## Development

Needs the Go version in `go.mod`, and Docker for the image.

```bash
scripts/check.sh
```

```bash
docker build -t candidate:test . && scripts/smoke.sh --example minimal candidate:test
```

## Licence

[MIT](LICENSE)
