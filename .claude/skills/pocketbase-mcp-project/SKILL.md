---
name: pocketbase-mcp-project
description: Use in a project based on the PocketBase MCP image. Covers writing mcp.yaml, whitelisting collections, admin access, adding custom MCP tools, jobs or cron triggers in JS hooks or Go, designing the sign-in page, connecting clients and upgrading the image.
---

# Use the PocketBase MCP image in a project

The image is PocketBase plus an MCP server. A project adds `mcp.yaml`, migrations and hooks.

- For JS and Go tools, jobs and cron, read `references/custom-tools.md`.
- To make the sign-in and consent pages match the project's design, read `references/sign-in-pages.md`.
- For views and calculated values, use the `pocketbase-mcp-resources` skill.
- To start a project, copy `assets/project` (Dockerfile, compose file, Renovate, sign-in page design). `assets/example` has a complete `mcp.yaml` with its migration and hooks, and `assets/mcp.schema.json` checks the config.
- To change the image itself, work in its repository, `github.com/xprees/pocketbase-mcp`, which has its own skill.

## Check the image first

`mcp.yaml`, `mcpTool`, `mcpJob`, `mcpResource` and the Go module are this image's own features. Stock PocketBase has none of them.

1. Find the image name and pinned version in the Dockerfile or compose file. If there is none, ask.
2. Read that version's docs and `mcp.schema.json`. Where they differ from this skill, the image wins; tell the user. `npx skills update` brings the skill up to date.
3. If the image does not exist yet, say so. The files below will not work until it is built.
4. Before using `mcpTool` or `mcpJob`, confirm that this version supports them. If not, use a route tool.

## Rules that always hold

- Nothing is exposed until `mcp.yaml` lists it, including tools defined in code.
- System collections, including `_superusers`, are never exposed as data.
- Pin the exact image version. `edge` is for staging only.
- One `pb_data` volume per project, with one running container per volume.
- Secrets go in environment variables, never in `mcp.yaml`, hooks or the image.

## Dockerfile

```dockerfile
FROM ghcr.io/xprees/pocketbase-mcp:0.43.3-1
COPY mcp.yaml /pb/mcp.yaml
COPY pb_migrations /pb/pb_migrations
COPY pb_hooks /pb/pb_hooks
COPY mcp_ui /pb/mcp_ui
```

`mcp_ui` is optional; leave that line out to use the built-in pages. Mount the volume at `/pb/pb_data`. The server listens on port 8080 and runs as user 10001, which must be able to write to the volume. It does not start without `/pb/mcp.yaml`.

## Configure mcp.yaml

```yaml
version: 1
publicUrl: https://api.example.com

profiles:
  users:
    path: /mcp
    authCollection: users
    auth: { cimd: true, apiKeys: false }
    collections:
      posts:
        operations: [list, view, update]
        readonlyFields: [author, status]
        hiddenFields: [internalNotes]
    tools:
      - publish_post

  admins:
    path: /mcp/admin
    authCollection: _superusers
    auth: { cimd: true, apiKeys: true, apiKeyMaxDays: 30, apiKeyCreators: [self] }
    collections:
      posts:
        operations: [list, view, create, update]
    tools:
      - publish_post
      - name: rebuild_stats
        description: Rebuild the statistics tables. Starts in the background.
        cron: rebuildStats
        scope: stats:run
      - name: sync_orders
        description: Fetch new orders from the shop
        route: POST /api/custom/sync
        scope: orders:sync
```

| Key | Meaning |
|---|---|
| `publicUrl` | Public HTTPS origin, without a path. Plain HTTP only for localhost. The environment variable `MCP_PUBLIC_URL` replaces it, for example on staging |
| `auditDays` | How long the audit log is kept. Default: 30 |
| `rateLimit` | Requests per minute for each app or key of the profile. Default: 120 |
| `path` | MCP path of the profile. Unique, starts with `/mcp` |
| `authCollection` | The one collection whose records may connect. Used by only one profile |
| `auth.cimd` | OAuth sign-in with Client ID Metadata Documents |
| `auth.dcr` | Deprecated and off by default. Turning it on opens registration for the whole server |
| `auth.apiKeys`, `auth.apiKeyMaxDays` | Allow API keys, and their longest lifetime |
| `auth.apiKeyCreators` | Who may create keys. `self`: an account for itself. `superuser`: a superuser for someone else. Default: both. Only allowed with `apiKeys: true` |
| `operations` | Any of `list`, `view`, `create`, `update`, `delete` |
| `readonlyFields` | Returned, but refused in writes |
| `hiddenFields` | Never returned, and refused in writes, filters, sorts and expands |
| `tools` | A name for a tool or job defined in code, or an object for a route or cron job |
| `resources` | Read-only views and calculated values. See the `pocketbase-mcp-resources` skill |

Profiles do not inherit from each other. Someone who needs two profiles adds two connectors. Scopes are `COLLECTION:read`, `COLLECTION:write`, and any scope a tool or resource declares. After a new scope is added, people have to connect again to get it. A scope never adds something the whitelist leaves out.

Record tools are named `OPERATION_COLLECTION`, such as `list_posts`. They return every field that is not hidden, in `mcp.yaml` or in PocketBase, so check the list again after adding a field. A filter may follow a relation only to a collection with `list`, and `expand` only to one with `view`. Tools never set files, IDs, passwords, email addresses or `verified`.

Steps:

1. Read the migrations or schema for real collection and field names. Do not guess.
2. Ask who connects, and what each profile may do. Start read-only if unsure. Add `delete` only on explicit request.
3. Mark sensitive fields as hidden: tokens, private notes, personal data.
4. Write the file, check it against `mcp.schema.json`, start the server, and fix any error it reports.

### Admin access

`authCollection: _superusers` is the simplest choice. Superusers skip API rules, so the whitelist and scopes are their only limits. List only the operations they need, and leave out `delete` unless someone asks for it.

For admins who must stay limited by API rules, create a normal auth collection such as `staff`. Keep its own rules superuser-only (null), and add `@request.auth.collectionName = "staff"` with `||` to the rules of each collection it may use. A rule such as `@request.auth.id != ""` already lets every signed-in account in, including staff; point that out.

## Connect and manage clients

- **OAuth:** add the profile's URL as a remote MCP server and choose OAuth with CIMD. People sign in with the methods that the auth collection allows: password, email code, social providers, and two of them with MFA. For social sign-in, register `PUBLIC_URL/api/oauth2-redirect` with the provider, as for PocketBase itself.
- **Connected apps page:** `/api/mcp/apps/PROFILE`, or `/api/mcp/apps` with only one profile. People see and end their connections there, and create API keys if `apiKeyCreators` has `self`. Link to it from the project's app.
- **API key:** send `Authorization: Bearer KEY`. Never put it in the URL. A key is shown once, when it is created:
  - A signed-in account: `POST /api/mcp/keys` with `{"name": "laptop", "days": 30, "scopes": ["posts:read"]}`. `days` and `scopes` are optional.
  - A superuser: `POST /api/mcp/admin/keys` with the same fields plus `profile` and `account` (ID or email address).
  - On the server: `/pb/pocketbase mcp keys create --profile users --account ada@example.com --name laptop`. `mcp keys list` and `mcp keys revoke ID` exist too. Add `--encryptionEnv=PB_ENCRYPTION_KEY` if the server uses it.
- A changed password ends the account's apps and keys. So does an `authRule` that no longer lets the account sign in. The rule is checked without a request body, so it should depend only on the account's own fields.
- `GET /api/mcp/connections` lists the signed-in account's apps and keys, and `DELETE /api/mcp/connections/{id}` revokes one. They need a normal PocketBase sign-in.
- To see what an app did, look at the collection `_mcpAudit` in the dashboard: account, app, tool, record, outcome and time. Inputs and results are not kept.
- Superusers use `/api/mcp/admin/connections` for all accounts, with the optional filters `profile`, `account` and `app`.

## Upgrade

1. Read the image's release notes and PocketBase's changelog for every version in between.
2. Back up `pb_data`.
3. Change the pinned version, and the Go module version if the project has its own binary.
4. Test on staging with a copy of the data, then deploy. Stop the old container before the new one starts.
5. To roll back, use the old image and the backup. The new version may have changed the database.

## Checks

Run these and report real results. Say which were not run.

- [ ] The server starts, and the tool list of each profile holds exactly what you expect
- [ ] A tool not listed for a profile cannot be called there
- [ ] A token from one profile is refused at the other
- [ ] A record blocked by an API rule stays blocked, except for `_superusers`
- [ ] No hidden field or secret appears in any result
- [ ] Record hooks run for edits made through MCP
- [ ] Data survives a new container

## Troubleshooting

| Symptom | Likely cause |
|---|---|
| Server does not start | `mcp.yaml` is missing or invalid. Read the log |
| Cannot write to `pb_data` | The volume is not writable for user 10001 |
| 403 "origin not allowed" | A web page on another domain calls the MCP endpoint. Only `publicUrl` itself may |
| "Too many requests" | The app passed `rateLimit`, or PocketBase's own limit for its address. Raise `rateLimit` only if normal use needs it |
| Tool missing from the client | Not listed in that profile, or the connection was made before its scope existed. Reconnect, or create a new key |
| Sign-in works, then calls get 401 | `publicUrl` or `path` differs from the URL the client uses |
| A superuser signs in, then tools fail | PocketBase limits superusers to certain IP addresses, and the AI app calls from its own |
| Lists are empty but data exists | The API rule does not include the profile's auth collection |
| An app vanished from the connections list | Its sign-in expired and was cleaned up |
