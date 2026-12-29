/// <reference path="../pb_data/types.d.ts" />
// Proposed API. mcpTool, mcpJob and mcpResource are provided by this image, not by PocketBase.
// Each handler runs in isolation and cannot see variables from the top of this file.

mcpTool({
  name: "publish_post",
  description: "Publish a draft post by its ID. Fails if the post is not a draft.",
  scope: "posts:write",
  input: {
    type: "object",
    properties: { id: { type: "string", description: "Post record ID" } },
    required: ["id"],
    additionalProperties: false,
  },
}, (e) => {
  const info = e.requestInfo()
  const post = $app.findRecordById("posts", info.body.id)

  // $app skips API rules, so check access here.
  if (!$app.canAccessRecord(post, info, post.collection().updateRule)) {
    throw new NotFoundError("Post not found.")
  }
  if (post.getString("status") !== "draft") {
    throw new BadRequestError("Only a draft can be published.")
  }

  post.set("status", "published")
  $app.save(post)
  return e.json(200, { id: post.id, status: "published" })
})

mcpJob({
  name: "import_posts",
  description: "Create draft posts from a list of titles for one author. Returns a job ID.",
  scope: "posts:write",
  input: {
    type: "object",
    properties: {
      author: { type: "string", description: "User record ID" },
      titles: { type: "array", items: { type: "string", maxLength: 200 }, minItems: 1, maxItems: 100 },
    },
    required: ["author", "titles"],
    additionalProperties: false,
  },
}, (job) => {
  // Only the admins profile lists this job, so there is no per-record check.
  let imported = 0
  $app.runInTransaction((tx) => {
    const posts = tx.findCollectionByNameOrId("posts")
    for (const title of job.input.titles) {
      tx.save(new Record(posts, { title, author: job.input.author, status: "draft" }))
      imported++
    }
  })
  job.progress(100, "Done")
  return { imported }
})

mcpResource({
  name: "my_post_count",
  uri: "pb://stats/my-posts",
  description: "How many posts you have written, in any state",
  scope: "posts:read",
  mimeType: "application/json",
  cacheSeconds: 0,
  cacheScope: "private",
  asTool: true,
}, (e) => {
  const total = $app.countRecords("posts", $dbx.exp("author = {:user}", { user: e.auth.id }))
  return e.json(200, { total })
})

cronAdd("archiveOldPosts", "0 3 * * *", () => {
  const limit = new Date(Date.now() - 365 * 86400000).toISOString().replace("T", " ")
  const posts = $app.findRecordsByFilter(
    "posts", "status = 'draft' && created < {:limit}", "created", 500, 0, { limit }
  )
  for (const post of posts) {
    post.set("status", "archived")
    $app.save(post)
  }
})
