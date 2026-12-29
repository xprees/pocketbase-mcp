# PocketBase MCP image: implementation handoff

Prepared 29 December 2026. **`PLAN.md` replaces this document where they differ.** It is kept for its background and for the GitHub setup in section 7.

## 1. Goal

Build a production-ready Docker image and Go module that extend PocketBase with an MCP server. Projects use the image as their base and configure it with one file, `mcp.yaml`.

It must provide:

- Record access over MCP, limited to whitelisted collections, operations and fields
- Sign-in with OAuth and CIMD, or with an API key
- Several profiles, for example users and admins, each with its own URL and whitelist
- A list of connected apps and keys, with a way to revoke them
- Custom tools, jobs, cron triggers and calculated values, written in JS hooks or Go
- A nightly GitHub Action that finds new PocketBase versions, tests them, and pushes a new image to ghcr.io

## 2. What is in this package

| Path | What it is | State |
|---|---|---|
| `HANDOFF.md` | This plan | |
| `repo/` | Starting files for the new repository | See section 9 |
| `repo/.github/workflows/` | CI, Nightly, Release, Publish | Ready, needs the Go code |
| `repo/scripts/` | The logic behind the workflows, and the smoke test | Ready |
| `repo/Dockerfile` | Multi-stage image build | Ready, needs the Go code |
| `repo/mcp.schema.json` | The config format as JSON Schema | Ready |
| `repo/examples/basic/` | Config, migration and hooks used by the smoke test | Written, not yet run |
| `repo/examples/project/` | What a project using the image looks like | Written, not yet run |
| `skills/pocketbase-mcp-image` | For the agent that builds the image | |
| `skills/pocketbase-mcp-project` | For anyone who uses the image | |
| `skills/pocketbase-mcp-resources` | Views and calculated values, for both | |

**The Go code does not exist yet. Writing it is the main task.**

## 3. Decisions

Approved by the owner:

1. Expose nothing by default, and refuse to start on an invalid config.
2. Never expose `_superusers` or another system collection as data.
3. Projects pin exact image versions, never `latest`.
4. No self-update command in the binary.
5. Each project has its own `pb_data`, with one running container per volume.
6. PocketBase is used as a Go framework, and ships as a base image.
7. The YAML supports several profiles.
8. A workflow checks for new versions every midnight and publishes to GitHub's registry.

Assumed, because the owner did not choose. Confirm these early:

| Topic | Assumption |
|---|---|
| Admin access | A separate `mcp_admins` collection. `_superusers` works with API keys only |
| OAuth plugin | `velastack/pocketbase-oauth`, with a small fork if needed |
| Image tags | `0.43.3-1`: the PocketBase version, then our revision |
| Automatic release | Every new stable PocketBase version, including 0.x minor versions, if all tests pass. Pinned projects are not affected |
| Moving tag | `edge` only, for staging. There is no `latest` tag |
| CPU types | amd64 and arm64 |

## 4. Facts to rely on, and to re-check

- PocketBase moved to `ganigeorgiev.com/pocketbase/pocketbase` in October 2026. That is also the Go module path since v0.41.0. The GitHub repository is archived at v0.40.6.
- The newest version seen was v0.43.3. It is pre-1.0, so minor versions can break things.
- PocketBase has no MCP support and no OAuth server. No plan for either was found, but the newest discussions on the new site could not be read.
- Since v0.42.0 a middleware named `pbRejectUnknownToken` answers 401 to every token PocketBase did not issue. Unbind it on the MCP paths, or our handler never runs.
- `velastack/pocketbase-oauth` v0.1.0 is MIT licensed, new and small. From reading its code: it supports CIMD, refuses consent from superusers, lists and revokes a user's grants, and checks tokens only through a superuser HTTP endpoint.
- MCP revision 2026-07-28 prefers CIMD, deprecates dynamic client registration, removes protocol sessions, and requires cache hints on list and resource results.
- **A `replace` line in our `go.mod` does not apply to projects that import our Go module.** If the OAuth plugin is forked, give the fork its own module path.

## 5. Architecture

```
MCP client ── https://api.example.com/mcp or /mcp/admin
   │
   ▼
one container: /pb/pocketbase
   ├─ MCP endpoint per profile
   │    authenticate → match profile → scope → whitelist → validate input
   │        ├─ record tools ──▶ PocketBase record API, as the caller
   │        ├─ custom tools ──▶ JS or Go handler, as the caller
   │        └─ audit log
   ├─ OAuth server, consent page, connected apps
   ├─ PocketBase API, dashboard, hooks, cron
   └─ /pb/pb_data (SQLite)
```

Suggested layout:

```
cmd/pocketbase/main.go   the binary; prints main.imageVersion in --version
pbmcp.go                 public API: Register, MustRegister, AddTool, AddJob, AddResource
internal/config          load and validate mcp.yaml
internal/auth            tokens, API keys, profiles
internal/records         record tools
internal/custom          tool registry, JS bindings, jobs, cron
internal/connections     list and revoke
internal/web             consent page and connected-apps page
```

### Why record calls go through PocketBase's own API

`app.Save()` in Go skips API rules and request hooks. Record tools must therefore use the record API as the caller, with a short-lived token that never leaves the server. Prefer calling the router inside the process over a real network request: it avoids needing the port, and keeps the internal calls away from PocketBase's per-IP rate limits. Prove that rules, hooks and the caller's identity all work this way before building on it.

## 6. Work plan

Finish each phase with passing tests before the next one.

**Phase 0: prove the risky parts.** Write throwaway code and report the results before going on.

- [ ] An MCP endpoint answers a real client after the middleware is unbound
- [ ] A record update as the caller obeys an API rule and fires a hook
- [ ] `mcpTool()` can be added through the `jsvm` plugin and built on `routerAdd`. If not, ship route tools and tell the owner
- [ ] A token from the OAuth plugin can be checked inside the process

**Phase 1: core**

- [ ] Go module, binary without the self-update command, `jsvm` and `migratecmd` plugins
- [ ] Config loader that follows `mcp.schema.json`, plus the checks a schema cannot do
- [ ] Profiles, record tools and field rules
- [ ] API keys

**Phase 2: sign-in**

- [ ] CIMD, consent page, and protected-resource metadata per profile
- [ ] Connection endpoints and page
- [ ] Sign-in tested from start to finish with Claude and one other client

At this point `scripts/smoke.sh` must pass.

**Phase 3: custom logic**

- [ ] Route tools, `mcpTool`, cron triggers, jobs
- [ ] SQL view resources, `mcpResource`
- [ ] Go API, tested from a separate example module

**Phase 4: production**

- [ ] Audit log, rate limits, timeouts and size limits
- [ ] First release, then one full Nightly run
- [ ] Load test: MCP calls must not noticeably slow the normal API
- [ ] Backup restored into a fresh container
- [ ] README, security policy and licence
- [ ] Security review of authentication and custom tools by someone who did not write them

The detailed requirements and test list are in `skills/pocketbase-mcp-image/SKILL.md`. The format users see is in the other two skills. When the code has to differ, change the skill, the schema and the examples in the same pull request.

## 7. GitHub Actions

Based on [Coolify's PocketBase image](https://github.com/coollabsio/pocketbase), which also checks every midnight. Its query for finding releases on the new host is reused.

| Workflow | When | What it does |
|---|---|---|
| `ci.yml` | Pull requests and `main` | Format, vet, tests, Go vulnerability check, image build, smoke test |
| `nightly.yml` | 00:00 UTC, or by hand | Finds a new PocketBase, tests against it, commits, tags and publishes |
| `release.yml` | By hand | Publishes our own changes as the next revision |
| `publish.yml` | Called by the two above | Builds, tests, scans and pushes both CPU types |

What a night looks like:

1. Ask PocketBase's release API for the newest stable version.
2. If it is newer than `go.mod`, update it and run every test, including the smoke test.
3. Commit the new version to `main` and tag it, such as `v0.43.4-1`.
4. Build and test on real amd64 and arm64 machines, then scan.
5. Publish the version, sign its origin, move `edge` and create a GitHub release.
6. If there was nothing new, scan the current image for new vulnerabilities.
7. On any failure, open one issue. Close it when a later run succeeds.

Differences from Coolify's workflow:

- Ours compiles our own code against PocketBase, so it tests before it publishes.
- A registry error stops the run. In Coolify's version any error counts as "image missing" and starts a build.
- Published versions are never overwritten.
- A release that stopped halfway is finished the next night.
- New third-party code runs only in jobs that cannot write to the repository. The job that commits runs none of it.
- Actions are pinned to exact commits. Dependabot updates them.

### Set up the repository

1. Create the repository and copy in the contents of `repo/`, including `.github` and `.dockerignore`.
2. Copy `skills/` into `.claude/skills/`, or wherever your agent reads skills.
3. Replace `xprees/pocketbase-mcp` in `examples/project/`. The workflows work out the name themselves.
4. Name the default branch `main`. The workflows depend on it.
5. In Settings → Actions → General, allow GitHub Actions. No extra secrets are needed.
6. If `main` is protected, let the Nightly workflow push to it. The built-in token usually cannot bypass protection; use a GitHub App token for the checkout in `commit-update`, limited to this repository's contents.
7. Protect tags that match `v*` from being changed or deleted.
8. When the code is ready, run **Release** with `first_publish` turned on. Nightly publishes nothing before that.
9. Open the new package's settings. Check that it is linked to this repository, and choose public or private.
10. Run **Nightly** by hand once and check the result.

Good to know:

- GitHub can start scheduled runs late, especially on the hour. If the exact time does not matter, minute 17 is more reliable than minute 0.
- GitHub turns off schedules in public repositories after 60 days without activity. Watch for its email.
- Confirm that `ubuntu-24.04-arm` machines are available for your plan if the repository is private.

## 8. Running it in production

- **HTTPS:** put a reverse proxy in front. `publicUrl` must equal the public address exactly, or tokens are refused.
- **Client IP:** set the trusted proxy header in PocketBase's settings, or rate limits treat everyone as one client. Trust it only if the proxy overwrites the header.
- **Deploys:** stop the old container before the new one starts. In Coolify, make sure a rolling update cannot run two containers on the same volume.
- **Upgrades:** back up `pb_data`, test on staging, then change the pinned version.
- **Rollback:** a new version may have migrated the database. To go back, use the old image *and* the backup made before the upgrade.
- **Backups:** store them outside the server, and test a restore. Keep `PB_ENCRYPTION_KEY` separately.
- **Dashboard:** limit `/_/` to a VPN or known addresses, and turn on MFA for superusers.
- **Check an image's origin:** `gh attestation verify oci://ghcr.io/xprees/pocketbase-mcp:0.43.3-1 --repo xprees/pocketbase-mcp`

## 9. What was tested

Tested here:

- The workflows pass `actionlint`, and the scripts pass `shellcheck`.
- The nightly decisions: up to date, new version, unfinished release, older upstream version, registry failure, and no release yet.
- Picking the newest version skips release candidates and sorts 0.43.10 above 0.43.9.
- The smoke test passes against a fake healthy server and fails for eight kinds of broken server.
- The schema accepts the example config and rejects twelve invalid ones.
- The example JavaScript parses.

Not tested:

- No workflow has run on GitHub.
- No image has been built, and nothing was compiled. This workspace could not reach the Go module server or PocketBase's site.
- The example migration and hooks have not run in PocketBase.
- The release API was not called from here. Its query comes from Coolify's current workflow.
- `mcpTool`, `mcpJob`, `mcpResource` and the Go API are proposed designs.

## 10. Main risks

| Risk | What to do |
|---|---|
| The OAuth plugin is new and has one small team | Review its code, pin it, and be ready to maintain a fork |
| `mcpTool()` turns out not to be possible | Route tools cover the same needs with more configuration |
| A PocketBase update breaks us | Nightly publishes nothing and opens an issue. Older images keep working, but security fixes wait for us, so react quickly |
| An update passes the tests but behaves differently | Run `edge` on staging. Never auto-merge version updates in projects |
| Text in records tries to give the model instructions | Keep whitelists small, keep `delete` off, and mark destructive tools |

## 11. Questions for the owner

1. The name of the repository and image, and whether they are public
2. The licence
3. `mcp_admins`, real superusers, or both
4. Whether 0.x minor versions of PocketBase may be published automatically
5. Whether a Docker Hub copy is wanted as well
