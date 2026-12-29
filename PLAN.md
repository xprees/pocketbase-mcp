# Implementation plan

Builds on `HANDOFF.md` and its skills. Where they differ, this plan wins, and the handoff files are corrected in the same pull request as the code.

## 1. Decisions

| Topic | Decision |
|---|---|
| Repository and image | `github.com/xprees/pocketbase-mcp`, `ghcr.io/xprees/pocketbase-mcp`, public, MIT |
| OAuth server | `luikyv/go-oidc`, pinned, behind our own interface |
| Admin access | The admin example uses `_superusers`. `authCollection` accepts any auth collection, so a project can use its own, such as `staff`, for limited admins |
| API keys | Account owners and superusers can create them. `mcp.yaml` sets who may, per profile |
| New PocketBase versions | Nightly publishes every stable version, minor ones included, once all tests pass |
| Database upgrades | Normal PocketBase migrations, which `serve` applies at startup. We add no upgrade mechanism of our own and make no local copy first; the README tells people to back up |

Assumed. Say so if any is wrong:

- The consent page supports every built-in sign-in method: password, email codes, MFA and social providers.
- Changing a password stops that account's OAuth connections **and** its API keys.
- Access tokens last 15 minutes, refresh tokens 30 days from last use.
- Record tools return file names but cannot upload files in the first version.
- No Docker Hub copy.
- One pull request per phase.

## 2. What the prototypes showed

Throwaway code on PocketBase v0.43.3, MCP Go SDK v1.9.1 and go-oidc v0.27.0. All of this worked:

- An MCP client connected with revision 2026-07-28. Bad tokens reached our handler once `pbRejectUnknownToken` was unbound.
- Record updates made through the in-process router obeyed API rules and fired request hooks as the caller.
- `mcpTool`, and a basic `mcpJob` handler, can be built on `routerAdd` through the `jsvm` `OnInit` hook.
- go-oidc ran on PocketBase collections: CIMD, consent, PKCE, code redemption, refresh rotation, reuse detection, per-profile resources and password-change revocation.
- In 20 rounds of 8 concurrent redemptions, no code succeeded more than once.

Not tested yet: a real Claude sign-in, social sign-in, and the Nightly, Release and Publish workflows. Those three were added in Phase 4.

## 3. Corrections to the handoff

1. **Default branch.** The repository is empty and set to `master`; the workflows need `main`.
2. **Smoke test timing.** The example config lists custom tools, and unknown tools stop startup, so `smoke.sh` cannot pass before custom tools exist. Phases 1 and 2 use `examples/minimal`; the full example joins in Phase 3.
3. **Rate limits.** In-process calls still pass through PocketBase's rate limiter. We forward the real client address so its limits stay correct, and add our own limit per connection.
4. **Internal routes.** Guard them with a private Go context value instead of a secret header. Outside requests cannot set it, and there is no secret to leak.
5. **Cache hints.** When `cacheScope` is unset, the MCP SDK fills in the protocol default, `public`. We always set it, `private` by default.
6. **Superusers.** The handoff allows them with API keys only, because its OAuth plugin refuses them. go-oidc has no such limit, so remove that rule from the schema and skills and allow OAuth too. See section 6.
   Also remove `mcp_admins` from the example config, migration, API rules, hooks, tests and skills. The example admin profile has no `delete` operation.
7. **OAuth.** Replace the `velastack/pocketbase-oauth` instructions with section 5.
8. **Go versions.** Tags such as `v0.43.3-1` count as pre-releases in Go. The docs tell importers to pin the exact version.

## 4. Structure

```
cmd/pocketbase/       binary, --version, "mcp keys" command
pbmcp.go              public API: Register, MustRegister, AddTool, AddJob, AddResource
internal/config       load, schema check, checks against the database
internal/oauth        AuthServer interface and shared contract tests
internal/oauth/oidc   the only package that imports go-oidc
internal/auth         bearer token -> caller, profile, scopes
internal/apikeys      create, verify, revoke
internal/dispatch     in-process calls to the PocketBase router as the caller
internal/records      record tools
internal/custom       registry, JS bindings, routes, jobs, cron, resources
internal/audit        audit log
internal/limit        rate limits
internal/connections  list and revoke apps and keys
internal/web          consent and connected-apps pages, embedded in the binary
internal/migrations   our system collections, registered as PocketBase system migrations
```

A request goes: token -> profile -> scope -> whitelist -> input validation -> PocketBase router or custom handler -> audit log.

## 5. OAuth behind an interface

```go
type AuthServer interface {
    Mount(r *router.Router[*core.RequestEvent]) error
    VerifyToken(ctx context.Context, token string) (*Identity, error)
    ListGrants(ctx context.Context, account *core.Record) ([]Grant, error)
    RevokeGrant(ctx context.Context, id string) error
}
```

`Identity` and `Grant` are our own types. A shared test suite runs against any implementation, so the library can be replaced. Replacing it would sign connected apps out.

The pages can be redesigned per project, from a `mcp_ui` directory next to `pb_data`:

- `theme.css` changes colours, font and corners of the built-in pages.
- `consent.html` and `error.html` replace a page. The sign-in form stays a shared part, so custom pages also get new sign-in methods.
- `assets/` holds logos and fonts.
- The server does not start if a page is broken, or hides the app's address, the return address or the scopes.
- With `--dev`, pages reload on each request and have a preview with sample data.

Rules for the go-oidc adapter:

- Store only hashes of codes and tokens, in system collections.
- Save grants with a version check, so two simultaneous redemptions or refreshes cannot both succeed.
- Reusing an old refresh token revokes the grant, however old it is. For 30 seconds after a rotation it is only refused, because some clients refresh twice at once.
- Never accept a refresh token as an access token. The library's own check does.
- Pass our protected HTTP client for every outgoing request. The library protects only the client document, not addresses inside it.
- Store a hash of the account's token key in the grant and compare it on every check.
- Accept `http://localhost:PORT` only when the client's document lists that path without a port.
- Serve our own trimmed metadata, and do not mount the OpenID endpoints.
- Require one known resource, and check that the account belongs to that profile's collection.

## 6. Superuser profiles

```yaml
authCollection: _superusers
```

- Used only when a profile names it. The server logs a warning at startup that API rules do not apply to this profile.
- The whitelist, field rules and scopes are the only limits, so every one of them is tested against a superuser caller. These tests are required for every release.
- Superuser records and other system collections are still never exposed as data.
- MCP tokens and keys never work on the dashboard or the normal PocketBase API.
- The docs explain in one short paragraph how to use a separate collection when admins should stay limited by API rules.
- Superuser OAuth sign-in works in the automated tests and in a browser. A real Claude sign-in is still to be done in Phase 0.

## 7. API keys

```yaml
auth:
  cimd: true
  apiKeys: true
  apiKeyMaxDays: 30
  apiKeyCreators: [self, superuser]   # default: both
```

- `self`: a signed-in account creates keys for itself, on the connected-apps page or with `POST /api/mcp/keys`.
- `superuser`: creates keys for an account in the profile's collection, with `POST /api/mcp/admin/keys` or `pocketbase mcp keys create`.
- The list must not be empty when `apiKeys` is on. Setting it while `apiKeys` is off is a config error.
- Removing a creator blocks new keys only. Existing keys work until they expire or are revoked.
- Owners can always revoke their own keys, and superusers can revoke any.
- Each key records who created it. It is shown once, stored as a hash, and limited to the profile's scopes.
- MCP tokens and API keys cannot create keys. Neither can a token from PocketBase's impersonate endpoint, at `/api/mcp/keys`.
- Every MCP call checks the auth collection's `authRule` again, so an account that may no longer sign in loses its apps and keys.

## 8. Phases

Each phase ends with its tests passing and a pull request.

### Phase 0: foundation

- [x] Create `main`; add the handoff files, licence, and skills in `.claude/skills`; replace `OWNER/REPO`
- [x] Go module and binary with `jsvm` and `migratecmd`, without self-update
- [x] `AuthServer` interface, go-oidc adapter and contract tests, rebuilt properly from the prototype
- [x] Sign-in pages that a project can redesign
- [ ] Sign in with real Claude against a public server, as a normal account and as a superuser. The README has the steps

**Done when:** CI is green on the foundation, and Claude completes sign-in. If go-oidc fails here, only the adapter changes.

### Phase 1: records and keys

- [x] Config loader, with errors that name the bad key
- [x] Profiles, one MCP endpoint each, and protected-resource metadata
- [x] Record tools with operation, field, filter, sort and expand checks
- [x] API keys and `apiKeyCreators`

**Done when:** a client with an API key can use exactly what `mcp.yaml` lists, and `examples/minimal` starts in the image.

### Phase 2: sign-in and connections

- [x] Consent page with all enabled sign-in methods
- [x] Connection endpoints, connected-apps page and key management. The page can be overridden through `mcp_ui` too
- [x] Sign-in from start to finish with the OAuth client of the MCP Go SDK, in the Go tests
- [ ] The same with real Claude, as in Phase 0

**Done when:** revoking an app or key stops its next call, and every profile isolation test passes.

### Phase 3: custom logic

- [x] Route tools, `mcpTool`, cron triggers and jobs. Routes of PocketBase itself and under `/api/mcp` are refused, so that a tool cannot create keys or bypass the whitelist
- [x] View resources and `mcpResource`
- [x] Go API, tested from a separate module, `examples/go-tools`
- [x] Skills for users of the image can be installed with `npx skills add xprees/pocketbase-mcp`

**Done when:** `scripts/smoke.sh` passes with the full example.

### Phase 4: production

- [x] Audit log and rate limits. Timeouts and size limits exist since Phase 3
- [x] Upgrade test, in CI, Nightly and Release: the new image starts on the data of the previous one, and on a saved database from before the first release
- [x] Failed-migration test: nothing is applied and the server does not start
- [x] Browser tests of the sign-in page (password, email code, MFA, social) in CI and Nightly. `scripts/e2e.sh`
- [x] Load test, and a backup restored into a fresh container
- [x] README, security policy and upgrade guide
- [x] Security review by a separate AI agent that did not write the code. Its three medium findings and all low ones are fixed, each with a test where one is possible
- [ ] Security review by a person, or a decision to release without one
- [x] Nightly, Release and Publish workflows from the handoff package
- [ ] First release, then one full Nightly run

**Done when:** the test list in the image skill passes and the first image is published.

## 9. Main risks

| Risk | Response |
|---|---|
| go-oidc marks CIMD as experimental and is pre-1.0 | Pin it, run the contract tests on every update, keep it behind the interface |
| A PocketBase minor version passes tests but behaves differently | Run `edge` on staging. Projects stay pinned |
| An upgrade must be undone without a backup | Not recoverable by us. Release notes and README say to back up first |
| Social sign-in on the consent page is complex | Build password, codes and MFA first, then social providers |
| A superuser profile has no API rules behind it | Explicit opt-in, a startup warning, and whitelist tests with a superuser caller |
| Hidden values leak through filters or expands | Allow only listed fields, and test each route to them |

## 10. Needed from the owner

1. Permission to create `main` with a first commit, then make it the default branch in the GitHub settings.
2. A public HTTPS staging address for the Claude sign-in test in Phase 0.
3. A reviewer for the security review in Phase 4.
4. Before the first release: the repository settings from section 7 of the handoff.
