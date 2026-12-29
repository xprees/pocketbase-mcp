# Custom tools in JS hooks and Go

## Choose the method

| Need | Use |
|---|---|
| New action, quick result | JS tool (`mcpTool`) |
| An endpoint that already exists | `route` in `mcp.yaml` |
| Start an existing scheduled job | `cron` in `mcp.yaml` |
| Slow work, or work with input and a result | Job (`mcpJob`) |
| Read-only value or view | The `pocketbase-mcp-resources` skill |
| React whenever a record changes | A normal PocketBase hook. It also runs for MCP edits |
| Go libraries, heavy CPU work or shared Go code | Go tool, with a custom build |

Start with JavaScript. Move to Go only for a reason in the last row.

## JavaScript tools

Put them in a file ending in `.pb.js` in `pb_hooks`.

```js
mcpTool({
  name: "publish_post",
  description: "Publish a draft post by its ID. Fails if the post is not a draft.",
  scope: "posts:write",
  destructive: false,
  input: {
    type: "object",
    properties: { id: { type: "string", description: "Post record ID" } },
    required: ["id"],
    additionalProperties: false,
  },
}, (e) => {
  const info = e.requestInfo()
  const post = $app.findRecordById("posts", info.body.id)

  // $app skips API rules, so check access here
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
```

Then add `publish_post` under `tools` of each profile that should have it.

| Option | Meaning |
|---|---|
| `name` | `a-z`, `0-9` and `_`. Unique across tools, jobs and resources |
| `description`, `scope` | Required. A scope looks like `posts:write` |
| `input` | JSON Schema of type `object`. Unknown properties are refused unless it sets `additionalProperties` |
| `readOnly`, `destructive` | Hints for the client. Both default to false |
| `timeoutSeconds` | Default 30, at most 120. The handler is then stopped, except inside a call such as `$http.send` or a query, which ends first |

Return JSON with `e.json`, or text with `e.string`, up to 1 MB. The client sees the message of `BadRequestError`, `NotFoundError` and similar. For any other error it sees only that something went wrong; the details are in the dashboard's logs.

A tool may change a field that is read-only in `mcp.yaml`, as this one does with `status`. That is useful: the client can change it only through your checks.

Limits of PocketBase's JS runtime:

- Each handler runs in isolation and cannot see variables or functions from the top of the file. Load shared code inside the handler: ``const utils = require(`${__hooks}/utils.js`)``.
- It is not Node.js. There is no `fs`, `setTimeout`, async event loop or npm packages that need Node APIs. Use `$http.send` for requests and `$os.getenv` for secrets.

## Jobs

```js
mcpJob({
  name: "import_products",
  description: "Import products from a supplier. Returns a job ID.",
  scope: "products:import",
  input: {
    type: "object",
    properties: { supplier: { type: "string", enum: ["acme", "globex"] } },
    required: ["supplier"],
    additionalProperties: false,
  },
}, (job) => {
  job.progress(10, "Downloading")
  // do the work with job.input and job.auth
  return { imported: 42 }
})
```

List `import_products` under `tools`. The tool returns a job ID at once. The built-in `get_job_status` tool reports progress, result or error, and only to the account that started the job, in the same profile. You do not list it.

- The same job does not run twice at once, whoever starts it.
- A job may run for one hour. `timeoutSeconds` changes that, up to 86400.
- A restart ends running jobs, and marks them as failed. Write jobs so that a second run is safe.
- Finished jobs are kept for 7 days, in the superuser-only collection `_mcpJobs`.
- `job.progress` also works inside a transaction.

## Cron jobs

Use the ID given to `cronAdd`. A cron job takes no input, does not know the caller, and returns no result; the client learns only that it started. If any of that matters, use a job. Move shared work into a `require`d file so the schedule and the job can both use it. While a run that a client started is still going, a second start is refused. Built-in jobs, whose IDs start with `__`, cannot be exposed.

## Existing routes

A route tool calls the endpoint as the signed-in caller. The endpoint stays reachable outside MCP too, so it needs its own checks: require auth and verify access inside it. Give the tool an `input` schema in `mcp.yaml` if the route takes input:

```yaml
- name: refund_order
  description: Refund an order. Fails if it is older than 30 days.
  route: POST /api/shop/orders/{id}/refund
  scope: orders:refund
  destructive: true
  input:
    type: object
    properties:
      id: { type: string, description: Order ID }
      reason: { type: string, maxLength: 200 }
    required: [id, reason]
```

- Write the path exactly as in `routerAdd`. The server does not start if the route is missing.
- A value that would select a more specific route is refused. With `/orders/{id}` and `/orders/export`, the ID `export` gives "not found".
- `Authorization` is empty in the handler. Use `e.auth` for the caller.
- Each `{parameter}` must be a required input. The other inputs become the JSON body, or the query of a `GET` or `DELETE` request.
- PocketBase's own endpoints, such as `/api/collections`, and those of the MCP server are refused. Whitelist the collection instead.

## Go tools

A project image cannot add Go code to the finished binary. Import the image's Go module, build a new binary, and put it into the same base image.

```go
package main

import (
	"log"

	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	pbmcp "github.com/xprees/pocketbase-mcp"
)

func main() {
	app := pocketbase.New()
	srv := pbmcp.MustRegister(app, pbmcp.Config{})

	srv.AddTool(pbmcp.Tool{
		Name:        "publish_post",
		Description: "Publish a draft post by its ID.",
		Scope:       "posts:write",
		Input: map[string]any{
			"type":       "object",
			"properties": map[string]any{"id": map[string]any{"type": "string"}},
			"required":   []string{"id"},
		},
		Handler: func(c *pbmcp.Call) (any, error) {
			post, err := c.App.FindRecordById("posts", c.String("id"))
			if err != nil {
				return nil, apis.NewNotFoundError("Post not found.", nil)
			}
			// c.App skips API rules, so check access here
			ok, err := c.App.CanAccessRecord(post, c.RequestInfo, post.Collection().UpdateRule)
			if err != nil || !ok {
				return nil, apis.NewNotFoundError("Post not found.", nil)
			}
			if post.GetString("status") != "draft" {
				return nil, apis.NewBadRequestError("Only a draft can be published.", nil)
			}
			post.Set("status", "published")
			if err := c.App.Save(post); err != nil {
				return nil, err
			}
			return map[string]any{"id": post.Id, "status": "published"}, nil
		},
	})

	if err := app.Start(); err != nil {
		log.Fatal(err)
	}
}
```

```dockerfile
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /pocketbase .

FROM ghcr.io/xprees/pocketbase-mcp:0.43.3-1
COPY --from=build /pocketbase /pb/pocketbase
COPY mcp.yaml /pb/mcp.yaml
COPY pb_migrations /pb/pb_migrations
COPY pb_hooks /pb/pb_hooks
```

- Use the same module version as the image tag: image `0.43.3-1` is module `v0.43.3-1`.
- `MustRegister` also sets up JS hooks and migrations, so JS and Go tools work together. Do not register `jsvm` or `migratecmd` again.
- Call the `Add` methods before `app.Start()`. They panic on a mistake, such as a name that is already used.
- Use `srv.AddJob` for slow work. Report progress with `c.Progress(40, "Downloading")`, and stop when `c.Context` ends: Go code cannot be stopped from outside.
- Return errors from PocketBase's `apis` package for messages that the client may read.
- `examples/go-tools` in the image's repository is a complete project with a test.
- Go tools need the same entry under `tools` in `mcp.yaml`. A name can be defined only once across JS and Go.
- Normal Go hooks, such as `app.OnRecordAfterUpdateSuccess()`, also run for MCP edits.

## Write good tools

- Give each tool one clear action. Say in the description what it does, when it fails and what it returns.
- Declare every input, with `enum` where possible and `additionalProperties: false`. Never accept raw SQL, filter strings, URLs or file paths from the client.
- Check access to every record the tool reads or writes. Say "not found" for records the caller may not see.
- Return only the fields the client needs. `hiddenFields` does not filter what a custom tool returns.
- Mark `readOnly: true` or `destructive: true` correctly, so clients can ask before running it. This is a hint, not protection.
- Use a transaction when one tool changes several records, and use the transaction's app inside it.
- Give short error messages that help the client fix the call, without internal details.

## Checks

- [ ] Each tool works for an allowed account and is refused for one without access to that record
- [ ] A token without the tool's scope is refused
- [ ] Invalid or extra input is refused
- [ ] A job reports progress and a result, and another account cannot read it

## Troubleshooting

| Symptom | Likely cause |
|---|---|
| `mcpTool is not defined` | Stock PocketBase, or an image version without it |
| "use it at the top level of a .pb.js file" | `mcpTool` is called inside a handler or a migration |
| A route tool stops startup | The path differs from the one in `routerAdd`, including parameter names |
| A variable or function is undefined in a handler | Defined outside the handler. Use `require` inside it |
| Hook file ignored | Its name does not end in `.pb.js`, or it is not in `/pb/pb_hooks` |
| Startup fails with an unknown tool | `mcp.yaml` lists a name that no hook or Go code defines |
| Go build fails with mismatched types | Something imports `github.com/pocketbase/pocketbase` instead of `ganigeorgiev.com/pocketbase/pocketbase` |
