# PocketBase MCP

[PocketBase](https://ganigeorgiev.com) with an MCP server, as a Docker image and a Go module. One file, `mcp.yaml`, decides which collections, operations and tools an AI client may use.

**Before the first release.** The code is complete, but no image has been published yet. See [PLAN.md](PLAN.md) for the decisions and progress.

## Try it

[examples/minimal](examples/minimal) lets people read, create, change and delete their own notes.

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

## Custom tools

Define them in JS hooks, and list them in `mcp.yaml`. Go works too, in a binary of your own.

| | |
|---|---|
| [examples/basic](examples/basic) | `mcpTool`, `mcpJob`, `mcpResource`, a cron job and a SQL view |
| [examples/go-tools](examples/go-tools) | A tool, a job and a resource in Go |
| [examples/project](examples/project) | Template for a project that uses the image |

## Skills for coding agents

They teach Claude Code, Codex, Cursor and others to write `mcp.yaml`, custom tools, resources and sign-in pages. In your project:

```bash
npx skills add xprees/pocketbase-mcp
```

Later, `npx skills update` gets the newest version. They include the project template and the config schema.

## Run it in production

- **HTTPS:** put a reverse proxy in front. `publicUrl` must be exactly the public address.
- **Limits:** each app or key may send 120 requests a minute. Change it with `rateLimit` in a profile. Each address may open the sign-in page 60 times a minute. Also turn on PocketBase's own rate limits in the dashboard, which cover the sign-in pages, and set the trusted proxy header there. Without that header, all visitors count as one.
- **Audit log:** the collection `_mcpAudit` in the dashboard says which account and app called which tool or resource, on which record, and whether it worked. It never holds inputs or results. Entries stay for 30 days; change that with `auditDays`.
- **Encryption:** set `PB_ENCRYPTION_KEY` to 32 characters, and keep a copy outside the server.
- **Backups:** turn on automatic backups in the dashboard and store them elsewhere, such as in S3. To restore one, unpack it into an empty `pb_data` volume that user 10001 can write to, then start the same image version.
- **Containers:** only one may use a volume. Stop the old one before you start the new one.

[SECURITY.md](SECURITY.md) says how to report a problem, and what the server cannot protect against.

### Upgrade

An image version such as `0.43.3-1` is the PocketBase version, then our revision. New PocketBase versions are published within a day, once all tests pass. `edge` always points to the newest image, for a staging server only.

1. Read the release notes, and PocketBase's changelog for every version in between.
2. Back up `pb_data`. This is the only way back.
3. Change the pinned version, try it on staging with a copy of the data, then deploy.

The database is migrated when the server starts. If a migration fails, nothing is changed and the server does not start. To go back later, use the old image together with the backup.

## Development

Needs the Go version in `go.mod`, and Docker for the image.

```bash
scripts/check.sh
```

```bash
docker build -t candidate:test . && scripts/smoke.sh candidate:test && scripts/upgrade.sh candidate:test
```

`scripts/e2e.sh` runs the sign-in pages in a browser. It also needs Node.

## Licence

[MIT](LICENSE)
