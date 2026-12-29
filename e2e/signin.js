// Every way to sign in, and the connected-apps page, in a real browser.
// usage: node signin.js POCKETBASE_BINARY
const { spawn } = require("node:child_process")
const crypto = require("node:crypto")
const fs = require("node:fs")
const http = require("node:http")
const os = require("node:os")
const path = require("node:path")
const { chromium } = require("playwright")

const SERVER = "http://localhost:8099"
const CLIENT = "https://app.example.com/client.json"
const CALLBACK = "http://localhost:3999/callback"
const PASSWORD = "1234567890"

const binary = path.resolve(process.argv[2] ?? "pocketbase")
const root = path.join(__dirname, "..")
const work = fs.mkdtempSync(path.join(os.tmpdir(), "pbmcp-e2e-"))
const cleanups = [() => fs.rmSync(work, { recursive: true, force: true })]
const pageErrors = []

function check(ok, what) {
  console.log(ok ? "ok   " : "FAIL ", what)
  if (!ok) process.exitCode = 1
}

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms))

async function startServer() {
  fs.cpSync(path.join(__dirname, "project"), work, { recursive: true })
  for (const dir of ["pb_hooks", "pb_migrations"]) {
    fs.cpSync(path.join(root, "examples/minimal", dir), path.join(work, dir), { recursive: true })
  }
  const log = fs.openSync(path.join(work, "log"), "w")
  const server = spawn(binary, [
    "serve", "--dev=false", "--http=localhost:8099", `--dir=${work}/pb_data`, `--hooksDir=${work}/pb_hooks`,
    `--migrationsDir=${work}/pb_migrations`, `--mcpConfig=${work}/mcp.yaml`,
  ], { stdio: ["ignore", log, log] })
  cleanups.unshift(() => server.kill("SIGKILL"))
  for (let i = 0; i < 150; i++) {
    if (server.exitCode !== null) break
    const ready = await fetch(SERVER + "/api/health").then((r) => r.ok, () => false)
    if (ready) return
    await sleep(100)
  }
  throw new Error("The server did not start:\n" + fs.readFileSync(path.join(work, "log"), "utf8"))
}

// The provider cuts the link between its window and ours, as Google does.
const provider = { email: "user@example.com", refuse: false }
function startProvider() {
  const server = http.createServer((req, res) => {
    const url = new URL(req.url, "http://localhost:3998")
    if (url.pathname === "/auth") {
      const back = new URL(url.searchParams.get("redirect_uri"))
      back.searchParams.set("state", url.searchParams.get("state"))
      back.searchParams.set(...(provider.refuse ? ["error", "access_denied"] : ["code", "abc"]))
      res.setHeader("Content-Type", "text/html")
      res.setHeader("Cross-Origin-Opener-Policy", "same-origin")
      return res.end(`<a id="go" href="${back.href.replaceAll("&", "&amp;")}">Continue</a>`)
    }
    res.setHeader("Content-Type", "application/json")
    res.end(JSON.stringify(url.pathname === "/token"
      ? { access_token: "x", token_type: "Bearer" }
      : { sub: provider.email, email: provider.email, email_verified: true, name: "n" }))
  }).listen(3998)
  const app = http.createServer((_, res) => res.end("done")).listen(3999)
  cleanups.unshift(() => { server.close(); app.close() })
}

function watch(page) {
  page.on("pageerror", (e) => pageErrors.push(e.message))
  page.on("console", (m) => { if (/Content Security|Refused/.test(m.text())) pageErrors.push(m.text()) })
}

async function openConsent(context) {
  const page = await context.newPage()
  watch(page)
  const verifier = crypto.randomBytes(40).toString("hex")
  await page.goto(SERVER + "/api/mcp/oauth/authorize?" + new URLSearchParams({
    client_id: CLIENT, redirect_uri: CALLBACK, response_type: "code", scope: "notes:read", state: "s", resource: SERVER + "/mcp",
    code_challenge: crypto.createHash("sha256").update(verifier).digest("base64url"), code_challenge_method: "S256",
  }))
  await page.waitForSelector("#mcp-providers button")
  return { page, verifier }
}

// The app gets a code that it can exchange for a token.
async function finish({ page, verifier }, what) {
  await page.waitForURL((u) => u.port === "3999", { timeout: 8000 }).catch(() => {})
  const url = new URL(page.url())
  if (url.port !== "3999") {
    check(false, `${what}: ${await page.textContent("#mcp-problem")}`)
  } else {
    const res = await fetch(SERVER + "/api/mcp/oauth/token", {
      method: "POST",
      body: new URLSearchParams({
        grant_type: "authorization_code", code: url.searchParams.get("code") ?? "", redirect_uri: CALLBACK,
        code_verifier: verifier, client_id: CLIENT, resource: SERVER + "/mcp",
      }),
    })
    check(res.status === 200, what)
  }
  await page.close()
}

async function emailedCode() {
  const file = path.join(work, "otp.txt")
  for (let i = 0; i < 50 && !fs.existsSync(file); i++) await sleep(100)
  await sleep(50)
  const code = fs.readFileSync(file, "utf8")
  fs.unlinkSync(file)
  return code
}

const text = (page, selector, pattern) =>
  page.waitForFunction(([s, p]) => new RegExp(p).test(document.querySelector(s).textContent), [selector, pattern.source])
    .then(() => true, () => false)

async function password(page, email) {
  await page.fill("#mcp-identity", email)
  await page.fill("#mcp-password", PASSWORD)
  await page.click("#mcp-submit")
}

async function openSocial(context, page) {
  const [popup] = await Promise.all([context.waitForEvent("page"), page.click("#mcp-providers button")])
  await popup.waitForSelector("#go")
  return popup
}

async function social(context, page) {
  await (await openSocial(context, page)).click("#go")
}

async function signIn(context) {
  let c = await openConsent(context)
  await c.page.fill("#mcp-identity", "user@example.com")
  await c.page.press("#mcp-identity", "Enter")
  await c.page.keyboard.type("wrong-one")
  await c.page.keyboard.press("Enter")
  check(await text(c.page, "#mcp-problem", /Wrong/), "a wrong password is refused")
  await password(c.page, "user@example.com")
  await finish(c, "password")

  c = await openConsent(context)
  await c.page.click("#mcp-switch")
  await c.page.fill("#mcp-identity", "user@example.com")
  await c.page.click("#mcp-submit")
  await c.page.waitForSelector("#mcp-code:visible")
  const code = await emailedCode()
  await c.page.fill("#mcp-code", "000")
  await c.page.click("#mcp-submit")
  check(await text(c.page, "#mcp-problem", /wrong or/), "a wrong email code is refused")
  await c.page.fill("#mcp-code", code)
  await c.page.click("#mcp-submit")
  await finish(c, "email code")

  c = await openConsent(context)
  await social(context, c.page)
  await finish(c, "social")

  provider.refuse = true
  c = await openConsent(context)
  await social(context, c.page)
  check(await text(c.page, "#mcp-problem", /cancelled/), "a refusal at the provider is shown")
  provider.refuse = false
  await social(context, c.page)
  await finish(c, "social after a refusal")

  c = await openConsent(context)
  await (await openSocial(context, c.page)).close()
  await password(c.page, "user@example.com")
  await finish(c, "password after a closed social window")

  c = await openConsent(context)
  await password(c.page, "mfa@example.com")
  check(await text(c.page, "#mcp-status", /One more/), "MFA asks for a second method")
  check(!await c.page.isVisible("#mcp-password"), "MFA does not offer the password twice")
  await c.page.click("#mcp-submit")
  await c.page.waitForSelector("#mcp-code:visible")
  await c.page.fill("#mcp-code", await emailedCode())
  await c.page.click("#mcp-submit")
  await finish(c, "MFA: password, then email code")

  provider.email = "mfa@example.com"
  c = await openConsent(context)
  await social(context, c.page)
  await text(c.page, "#mcp-status", /One more/)
  check(await c.page.locator("#mcp-providers button").count() === 0, "MFA does not offer the provider twice")
  await password(c.page, "mfa@example.com")
  await finish(c, "MFA: social, then password")
}

async function connectedApps(context) {
  const page = await context.newPage()
  watch(page)
  page.on("dialog", (d) => d.accept())
  await page.goto(SERVER + "/api/mcp/apps")
  check(page.url().endsWith("/apps/users"), "the only profile opens at once")
  await page.waitForSelector("#mcp-providers button")
  await password(page, "user@example.com")
  await page.waitForSelector("#mcp-list li")
  const rows = page.locator("#mcp-list li")
  const count = (n) => page.waitForFunction((n) => document.querySelectorAll("#mcp-list li").length === n, n).then(() => true, () => false)
  const before = await rows.count()

  await page.fill("#mcp-key-name", "<b>laptop</b>")
  await page.fill("#mcp-key-days", "7")
  await page.uncheck('input[value="notes:write"]')
  await page.press("#mcp-key-name", "Enter")
  await page.waitForSelector("#mcp-key-result:visible")
  const key = await page.inputValue("#mcp-key-value")
  const list = () => fetch(SERVER + "/mcp", {
    method: "POST",
    headers: { "Content-Type": "application/json", Accept: "application/json, text/event-stream", Authorization: "Bearer " + key },
    body: '{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}',
  })
  const tools = await (await list()).text()
  check(/list_notes/.test(tools) && !/create_notes/.test(tools), "a new key works, with the chosen scope only")
  check(await count(before + 1), "the new key is listed")

  await page.click('button[aria-label="Revoke <b>laptop</b>"]')
  check(await count(before) && (await list()).status === 401, "a revoked key stops working")
  await page.click("#mcp-list button >> nth=0")
  check(await count(before - 1), "an app can be disconnected")
}

async function main() {
  await startServer()
  startProvider()
  const browser = await chromium.launch({ args: ["--no-proxy-server"] })
  cleanups.unshift(() => browser.close())
  const context = await browser.newContext({ viewport: { width: 480, height: 760 } })
  context.setDefaultTimeout(10000)
  await signIn(context)
  await connectedApps(context)
  check(pageErrors.length === 0, "no errors on the pages " + pageErrors.join("; "))
}

main()
  .catch((e) => { console.error(e); process.exitCode = 1 })
  .finally(async () => {
    for (const cleanup of cleanups) await cleanup()
    process.exit()
  })
