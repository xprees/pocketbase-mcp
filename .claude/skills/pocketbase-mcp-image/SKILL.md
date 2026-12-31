---
name: pocketbase-mcp-image
description: Use when building, upgrading, testing, releasing or reviewing the PocketBase MCP base image, its Go module or its GitHub Actions. Covers OAuth with CIMD, API keys, profiles, connections, mcpTool and mcpJob. Not for projects that only use the image.
metadata:
  internal: true
---

# Build and maintain the PocketBase MCP image

One custom Go binary holds PocketBase, an OAuth server and an MCP server. The same code is published as a Go module. Read `PLAN.md` first. It has the decisions, the phases and the corrections to `HANDOFF.md`.

The contract with users is `mcp.schema.json` plus the `pocketbase-mcp-project` and `pocketbase-mcp-resources` skills. When the code must differ, change the schema, skills and examples in the same pull request, and tell the user.

## Agreed design rules

The owner approved these. Do not relax one without asking.

1. Expose nothing by default, and refuse to start if the config is invalid or missing.
2. Never expose `_superusers` or another system collection as data. A profile may use `_superusers` to sign callers in, with OAuth or API keys. The server then logs a warning at startup.
3. Projects pin exact image versions, never `latest`.
4. Leave out PocketBase's self-update command.
5. One `pb_data` volume and one running container per project.

## Facts to re-check (last checked December 2026)

- Since v0.41.0 the Go module is `ganigeorgiev.com/pocketbase/pocketbase`. The archived GitHub repository stops at v0.40.6.
- The newest version seen was v0.43.3. It is pre-1.0: read the changelog before each upgrade.
- Since v0.42.0 the `pbRejectUnknownToken` middleware returns 401 for tokens PocketBase did not issue. Unbind it on the MCP paths only, with `apis.DefaultRejectUnknownTokenMiddlewareId`, and authenticate every request in the handler.
- `github.com/luikyv/go-oidc` (MIT, v0.27.0) is the OAuth server. Its CIMD support is marked experimental. Only `internal/oauth/oidc` may import it; everything else uses `oauth.AuthServer`. Run `oauthtest` on every update.
- Its `Introspect` also accepts refresh tokens, and it fetches `sector_identifier_uri` from a client document without its own address check. The adapter covers both, and tests guard them.
- It refuses a client document that lists a grant type we do not offer, and claude.ai lists `jwt-bearer`. `internal/oauth/oidc/clientdoc.go` removes such grant types first.
- The MCP SDK logs a session for every request at the info level. `internal/server/log.go` drops those.
- A binary in the temp directory starts in dev mode, which prints every SQL query. Use `--dev=false` in tests and measurements.
- The MCP SDK runs tool handlers in their own goroutine. A panic there stops the whole server, so `internal/server` recovers from it.
- Go's regular expressions have no lookahead, so `mcp.schema.json` must not use it.
- `Any("/mcp")` conflicts with the static file route and stops startup. Register each method separately.
- `replace` in our `go.mod` does not reach projects that import our module. A fork would need its own module path.
- The other two skills are installed with `npx skills add`, which skips this one because of `metadata.internal`. Their `assets` are links to `examples` and `mcp.schema.json`, so there is one copy of each.
- `examples/go-tools` is a separate module. After a change in the root `go.mod`, run `go mod tidy` there too. `check.sh` tests it.
- MCP revision 2026-07-28 prefers CIMD, deprecates DCR, removes protocol sessions, and requires `ttlMs` and `cacheScope` on list and resource results.

## Build order

Test each stage before the next.

1. Prove the risky parts: the unbound endpoint, record calls as the caller, `mcpTool` on `routerAdd`, and in-process token checks.
2. PocketBase as a Go framework with `jsvm` and `migratecmd`. Turn off hook-file watching and automatic migration files in the image.
3. Config loader, run after migrations. Follow the schema, and also reject unknown collections, fields, cron IDs, tools and resources, and duplicate paths, auth collections or names. Name the bad key in the error.
4. One MCP endpoint per profile with the official MCP Go SDK, and record tools generated from the whitelist.
5. API keys in a superuser-only collection: hash, prefix, owner, profile, scopes, expiry, last use, revoked. Generate at least 32 random bytes, and show a key once.
6. Consent page, and protected-resource metadata (RFC 9728) per profile path.
7. Connection endpoints and page.
8. Custom tools: routes first, then `mcpTool`, cron, jobs and resources.
9. Audit log, limits and the published Go module.

## Authentication

- OAuth token: active, audience equals this profile's URL, the profile's auth collection, then scope. One OAuth server serves every profile, so a valid token alone is not enough: compare `Identity.Profile`.
- API key: hash, not revoked, not expired, profile, owner still exists, then scope.
- Consent page: match `resource` to a profile and refuse unknown ones. Accept sign-in only from that profile's collection. Show the redirect host and send `Content-Security-Policy: frame-ancestors 'none'`.
- Pages come from `internal/web`. Projects override them with `mcp_ui`, so the keys in `consentData` and `ConnectionsPage.data`, the `--mcp-*` variables, the `mcp-*` class names and the `head`, `signin-form` and `connections` partials are a public contract: add to them, but do not rename or remove. Put new sign-in methods inside `signin-fields` and `signin-script`, which both forms use, so custom pages get them without changes. Security headers and the startup check stay in Go.
- Accept only tokens from a real sign-in (`auth.FromSignIn`) when a connection or key is created. A token from the impersonate endpoint must not become a longer-lived one.
- Strangers can call `/authorize`, which stores rows and fetches their document. Keep its limits: query length, requests per address, requests at once, document size and rows per table.
- Nothing before the approval may redirect to the app. The library does that for errors, so `noRedirect` shows them on our page instead. Otherwise anyone can use the server as an open redirect.
- Show only the scheme of an app address such as `com.example.app://claude.ai`, and write other hosts in ASCII. Put nothing from an address into the security policy without checking its characters.
- Social sign-in uses PocketBase's realtime connection, not the link between the two windows, because providers may cut it.
- Every 401 carries `WWW-Authenticate` with the `resource_metadata` URL of that path.
- Check the `Origin` header on the MCP paths.
- Never give a client a real PocketBase user or superuser token.
- A changed password ends the account's connections and API keys.

## Record tools

- `app.Save()` skips API rules and request hooks. Use PocketBase's record API as the caller, preferably inside the process, with a short-lived token. Never return or log that token. `dispatch.Middleware` removes it from the request before any hook or handler of the project runs; keep it bound to the whole router.
- Enforce operations, fields and scopes in the MCP layer on every call. For `_superusers` this is the only barrier.
- Refuse hidden fields in filters, sorts and expands, not only in results. Their values can be worked out from which records match.
- An `expand` must not reach a collection outside the profile's whitelist. Filters that follow relations need the same check.
- Limit the page size and result size.

## Custom tools

### mcpTool in JS

`internal/custom/js.go` has it. PocketBase runs a handler from its source text in a pooled runtime, so the text is wrapped to call `__mcpCall`. That stops a handler whose time is up, and clears the stop signal before the runtime goes back to the pool.

- Inject the function through the `jsvm` plugin's runtime init hook. Check that the hook exists in the pinned version.
- Build it on `routerAdd`: register the metadata in Go and the handler as an internal route. PocketBase then handles isolation and runtime pooling.
- The init hook runs once per runtime, but only the loading runtime has `routerAdd`. Anywhere else a definition is an error.
- Refuse direct calls to these internal routes. Guard them with a private Go context value that only the MCP layer sets.
- Validate input before calling the handler, and call it as the signed-in caller so `e.auth` is set.
- A defined tool stays unreachable until a profile lists it.

### Go tools

`custom.go` in the root has `AddTool`, `AddJob` and `AddResource`. They use the same internal routes. Give handlers the app, caller, request info and validated input. Use the same registry and checks as JS.

### Cron

Trigger only listed jobs, from inside the server. Do not give the caller superuser rights. Refuse IDs that start with `__`. Refuse a second start while one started through MCP is running. Report only that the job started.

### Jobs

Store jobs in a superuser-only collection: name, owner, profile, state, progress, result, error, times. The input is not stored, because it may hold private data. Progress stays in memory while the job runs, because a write inside the job's own transaction would wait forever. Return the ID at once. `get_job_status` returns only the caller's own jobs from the same profile. Allow one running copy of each job. On startup, mark jobs that were running as failed; do not restart them. Remove old jobs on a schedule.

### Routes

A route tool may not reach PocketBase's own endpoints or ours. The list is `builtIn` in `internal/custom/route.go`: compare it with PocketBase's `apis/base.go` on every upgrade.

### Resources

- Views are read through the record API as the caller, so the view's rules apply. Only collections of type `view`.
- List fixed addresses as resources, and those with parameters as templates. An unknown resource is error `-32602`.
- `subscriptions/listen` is left out, and not advertised.
- Take `ttlMs` and `cacheScope` from the definition. Never cache on the server across callers.

### All custom tools

Apply a timeout, a rate limit per connection, a result size limit and an audit entry. Pass `readOnly` and `destructive` to clients as MCP annotations.

## Connection endpoints

| Endpoint | Who |
|---|---|
| `/api/mcp/apps/PROFILE` | A page for the accounts of that profile |
| `GET /api/mcp/connections` | Signed-in account, own apps and keys |
| `DELETE /api/mcp/connections/{id}` | Signed-in account |
| `GET /api/mcp/admin/connections` | Superusers, filtered with `profile`, `account` (ID or email) or `app` (client ID, or part of a name) |
| `DELETE /api/mcp/admin/connections/{id}` | Superusers |

Return id, type, profile, app or key name, scopes, created, last used, and for keys the expiry and prefix. Never return secrets or hashes. Accept only normal PocketBase sign-ins, not MCP tokens or keys. Return 404 for another account's connection. Revoking an app also removes its tokens.

## Audit log

`internal/audit` logs profile, caller, app or key, tool or resource, collection, record ID, outcome and time in `_mcpAudit`. `internal/server/watch.go` sees every message, so calls of unknown tools are logged too. Do not log tokens, secrets, hidden values, inputs or error texts.

- Entries are written in groups every two seconds, so calls do not wait. A crash can lose the last ones.
- Only the first refusal per minute by the rate limit is logged, or a client could fill the disk.
- The rate limit lives in memory. A restart resets it, which is fine with one container.

## Releases

- Tags are `vPOCKETBASE-REVISION` in git and `POCKETBASE-REVISION` for the image, such as `0.43.3-1`. Never reuse or move one.
- **Nightly** moves to new PocketBase versions. **Release** publishes our own changes. Do not push images by hand.
- `scripts/check.sh`, `e2e.sh`, `smoke.sh` and `upgrade.sh` decide whether an image may be published. Extend them with new features. Never skip or weaken one to get a release out.
- When Nightly opens an issue: read the failed job, read PocketBase's changelog, fix the code on a branch with the new version in `go.mod`, merge, then run Release.
- If only the publish job failed, the next night finishes it, or re-run the failed job.
- When the scan finds a vulnerability, update the base image or Go version, then run Release.
- List breaking changes for image users in the release notes.
- Keep actions pinned to full commit hashes.

## Tests

Automate these. Report real results and say which were not run.

- [ ] No token, a random token, an expired key and a revoked key get 401 with the right metadata URL
- [ ] A token or key from one profile is refused at every other path
- [ ] An account from another auth collection is refused
- [ ] Collections, operations, tools and resources outside the whitelist are neither listed nor callable
- [ ] Hidden and read-only fields are enforced, including in filter, sort and expand
- [ ] API rules still apply, except in a `_superusers` profile
- [ ] A CIMD sign-in works from start to finish with a real client
- [ ] MCP tokens and keys cannot call the connection endpoints or the normal record API
- [ ] Revoking stops the next call
- [ ] Internal tool routes refuse direct calls
- [ ] JS and Go tools get the right caller, and invalid input never reaches them
- [ ] Built-in cron jobs are refused, and a job cannot run twice at once
- [ ] One account cannot read another's job
- [ ] Invalid configs stop startup with a clear message
- [ ] An upgrade from the previous image works on its existing `pb_data`, and so does one from `testdata/saved`
- [ ] `scripts/smoke.sh` passes on both CPU types
