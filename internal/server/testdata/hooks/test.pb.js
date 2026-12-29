mcpTool({
  name: "rename_post",
  description: "Rename a post.",
  scope: "posts:rename",
  input: {
    type: "object",
    properties: { id: { type: "string" }, title: { type: "string", maxLength: 20 } },
    required: ["id", "title"],
  },
}, (e) => {
  const info = e.requestInfo()
  const post = $app.findRecordById("posts", info.body.id)
  if (!$app.canAccessRecord(post, info, post.collection().updateRule)) {
    throw new NotFoundError("Post not found.")
  }
  post.set("title", info.body.title)
  $app.save(post)
  return e.json(200, { id: post.id, by: e.auth.id })
})

mcpTool({
  name: "misbehave",
  description: "Fails in different ways.",
  scope: "test:run",
  timeoutSeconds: 1,
  input: { type: "object", properties: { how: { type: "string" } } },
}, function (e) {
  switch (e.requestInfo().body.how) {
    case "refuse": throw new BadRequestError("Not today.", { title: new ValidationError("bad", "Too odd") })
    case "crash": throw new Error("secret-detail")
    case "server": throw new InternalServerError("secret-detail")
    case "missing": return $app.findRecordById("posts", "nope")
    case "loop": while (true) {}
    case "text": return e.string(200, "plain text")
    case "list": return e.json(200, [1, 2])
    case "headers": return e.json(200, { all: e.requestInfo().headers, one: e.request.header.get("Authorization") })
    case "nothing": return e.noContent(204)
    case "large": return e.string(200, "x".repeat(2 << 20))
  }
  return e.json(200, { fine: true })
})

mcpTool({ name: "unlisted", description: "In no profile.", scope: "test:run" }, (e) => e.json(200, {}))

mcpJob({
  name: "count_posts",
  description: "Counts posts.",
  scope: "test:job",
  input: { type: "object", properties: { until: { type: "string" }, words: { type: "array", items: { type: "string" } } } },
}, (job) => {
  let total = 0
  $app.runInTransaction((tx) => {
    job.progress(40, "Counting") // must not wait for the transaction
    total = tx.countRecords("posts")
  })
  for (const word of job.input.words || []) total += word.length
  if (job.input.until === "fail") throw new BadRequestError("Could not count.")
  if (job.input.until === "crash") throw new Error("secret-detail")
  if (job.input.until) {
    while ($app.countRecords("logs", $dbx.hashExp({ line: job.input.until })) === 0) sleep(5)
  }
  return { total, by: job.auth.id }
})

mcpJob({ name: "other_job", description: "Does nothing.", scope: "test:other" }, () => {})

mcpResource({
  name: "my_posts",
  uri: "pb://stats/posts/{status}",
  description: "Counts your posts.",
  scope: "posts:stats",
  cacheSeconds: 60,
  params: { status: { type: "string", enum: ["draft", "a b/c"] } },
}, (e) => {
  const total = $app.countRecords("posts", $dbx.hashExp({ author: e.auth.id, status: e.requestInfo().body.status }))
  return e.json(200, { total, status: e.requestInfo().body.status })
})

mcpResource({
  name: "motto",
  uri: "pb://motto",
  description: "The same for everyone.",
  scope: "posts:stats",
  mimeType: "text/plain",
  cacheScope: "public",
  asTool: false,
}, (e) => e.string(200, "Ship it"))

routerAdd("POST", "/api/shop/{id}/order", (e) => e.json(200, { id: e.request.pathValue("id"), body: e.requestInfo().body, by: e.auth.id }), $apis.requireAuth())
routerAdd("POST", "/api/shop/everything/order", (e) => e.json(200, { id: "a different route" }))
routerAdd("GET", "/api/shop/search", (e) => e.json(200, { query: e.requestInfo().query, headers: e.requestInfo().headers }))

cronAdd("writeLog", "0 0 1 1 *", () => {
  const log = new Record($app.findCollectionByNameOrId("logs"))
  log.set("line", "from cron")
  $app.save(log)
  sleep(300)
})
