---
name: pocketbase-mcp-resources
description: Use when adding read-only MCP resources, custom views, statistics or calculated values to a PocketBase MCP image project, in JS hooks, SQL views or Go, or when implementing resource support in the image.
---

# PocketBase MCP resources and calculated values

Read-only data for MCP clients: SQL views and values calculated in code. Each profile in `mcp.yaml` lists the ones it offers under `resources`.

## Check first

`mcpResource` and the `resources` key are this image's own features, not PocketBase's. Confirm that the pinned image version supports them. If it does not, whitelist a SQL view under `collections` with `[list, view]`, or write a read-only tool. Where the image differs from this skill, the image wins; tell the user.

## Resource or tool

A tool is called by the model. A resource is read through its address (URI), and the client app decides when; some clients show resources only to the user, or not at all. `asTool: true` offers the same value as a read-only tool too. Use it unless the user wants a resource only.

A resource never changes data. Anything that writes, sends or starts something must be a tool or job.

## Choose the method

| Need | Use |
|---|---|
| Join, group, count or sum that SQL can express | SQL view |
| Calculation with logic, parameters or several sources | JS resource |
| Slow calculation | Cron job that stores the result, then a resource that reads it |
| Go libraries or heavy CPU work | Go resource, with a custom build |

Start with a SQL view when it is enough. It keeps PocketBase's API rules.

## mcp.yaml

```yaml
profiles:
  users:
    # path, authCollection, auth and collections as usual
    resources:
      - my_post_stats              # defined in JS or Go
      - name: author_totals        # a SQL view collection
        description: Number of posts per author
        view: author_totals
        scope: posts:read
        maxRows: 200
        asTool: true
```

Names are unique across tools, jobs and resources.

## SQL view

Create a PocketBase view collection in a migration. The query needs a unique `id` column.

```sql
SELECT p.author AS id, p.author AS author, COUNT(p.id) AS total
FROM posts p
GROUP BY p.author
```

Set its list and view rules, because the rules of the source collection do not carry over. To show each person only their own row:

```
author = @request.auth.id
```

Keep an owner column in the view so that a rule can use it. Leave out private columns, because a view can reveal fields that are hidden in the source collection. The resource is served at `pb://views/author_totals`.

## Calculated value in JavaScript

Put it in a `.pb.js` file in `pb_hooks`.

```js
mcpResource({
  name: "my_post_stats",
  uri: "pb://stats/posts/{period}",
  description: "How many posts you wrote in the period, and the average per day",
  scope: "posts:read",
  mimeType: "application/json",
  cacheSeconds: 60,
  cacheScope: "private",
  asTool: true,
  params: {
    period: { type: "string", enum: ["7d", "30d"], description: "Time period" },
  },
}, (e) => {
  const days = { "7d": 7, "30d": 30 }[e.requestInfo().body.period]
  const since = new Date(Date.now() - days * 86400000)
    .toISOString().replace("T", " ")

  // $app skips API rules, so limit the data to the caller
  const total = $app.countRecords("posts",
    $dbx.exp("author = {:user} AND created >= {:since}", {
      user: e.auth.id,
      since: since,
    })
  )

  return e.json(200, {
    total: total,
    perDay: Math.round((total / days) * 100) / 100,
    since: since,
  })
})
```

The example needs a `created` field on `posts`; check the real schema first.

For a sum or a join, use a bound query:

```js
const row = new DynamicModel({ total: -0 }) // -0 reads a decimal number, 0 a whole number
$app.db()
  .newQuery("SELECT COALESCE(SUM(amount), 0) AS total FROM orders WHERE user = {:user}")
  .bind({ user: e.auth.id })
  .one(row)
```

Each handler runs in isolation: load shared code inside it with ``require(`${__hooks}/utils.js`)``.

## Slow values

1. Calculate the value in a `cronAdd` job and save it in a normal collection, with the calculation time.
2. Serve that record through a resource, and return the time so the client knows how old the value is.
3. If people need a fresh value on request, also expose the cron job or a background job as a tool.

## Calculated value in Go

This needs a custom build, as for Go tools. The proposed form is:

```go
srv.AddResource(pbmcp.Resource{
	Name:        "my_post_count",
	URI:         "pb://stats/my-posts",
	Description: "How many posts you have written",
	Scope:       "posts:read",
	AsTool:      true,
	Handler: func(c *pbmcp.Call) (any, error) {
		total, err := c.App.CountRecords("posts", dbx.HashExp{"author": c.Auth.Id})
		if err != nil {
			return nil, err
		}
		return map[string]any{"total": total}, nil
	},
})
```

Import `ganigeorgiev.com/pocketbase/dbx`.

## Safety

- Totals can leak data. Filter by the caller, unless the user has agreed that everyone in the profile may see the overall figure. Beware of groups so small that a total reveals one person.
- Bind every parameter. Never build SQL from input, and never accept SQL or filter text from a client.
- Use `cacheScope: "private"` for anything that depends on the caller. Use `"public"` only when every caller gets the same answer. If unsure, use private.
- Limit rows and result size. Add indexes for the columns you filter on.
- Say in the description what the value means, its unit, its time zone and how fresh it is.

## Implement it in the image

These facts are from MCP revision 2026-07-28; re-check them.

- List and read results for resources must carry `ttlMs` and `cacheScope`. Take them from `cacheSeconds` and `cacheScope`. Default to 0 and private.
- Report an unknown resource with error `-32602`.
- `subscriptions/listen` replaced the older subscribe calls. Leave live updates out of the first version, and do not advertise them.

Build it like this:

1. Serve view resources first, through PocketBase's record API as the caller, so the view's rules apply. Accept only collections of type `view`, never system collections.
2. List fixed addresses as resources, and addresses with parameters as resource templates.
3. Build `mcpResource` on the same internal route mechanism as `mcpTool`, with the same registry, startup checks and refusal of direct calls. Prototype `mcpTool` first.
4. Validate parameters against `params`. Refuse a mismatch between them and the address template at startup.
5. For `asTool`, register a tool with the same name, input, scope and handler, marked read-only.
6. Check profile and scope on every read. Apply the timeout, rate limit, size limit and audit entry used for tools.
7. Do not cache results on the server across callers.

Nothing technically stops a handler from writing data, so document the read-only rule and check it in review.

## Checks

Run these and report real results. Say which were not run.

- [ ] The resource is listed only in the profiles that name it
- [ ] Two accounts get their own values, and neither sees the other's
- [ ] A calculated value matches one worked out by hand from test data
- [ ] Zero records gives a sensible result, not an error
- [ ] An invalid parameter and a missing scope are refused
- [ ] The view's API rule still applies
- [ ] Caller-specific results are marked private
- [ ] The `asTool` version returns the same value
