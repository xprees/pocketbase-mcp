/// <reference path="../pb_data/types.d.ts" />
migrate((app) => {
  // Only superusers can manage these accounts, because every rule is null.
  // Production: turn on MFA as well. It needs a second sign-in method and SMTP.
  app.save(new Collection({
    type: "auth",
    name: "mcp_admins",
    listRule: null,
    viewRule: null,
    createRule: null,
    updateRule: null,
    deleteRule: null,
    manageRule: null,
    passwordAuth: { enabled: true, identityFields: ["email"] },
  }))

  const own = "author = @request.auth.id && @request.auth.collectionName = 'users'"
  const admin = "@request.auth.collectionName = 'mcp_admins'"

  app.save(new Collection({
    type: "base",
    name: "posts",
    listRule: `(${own}) || ${admin}`,
    viewRule: `(${own}) || ${admin}`,
    createRule: admin,
    updateRule: `(${own}) || ${admin}`,
    deleteRule: null,
    fields: [
      { type: "text", name: "title", required: true, max: 200 },
      { type: "editor", name: "content" },
      { type: "select", name: "status", required: true, maxSelect: 1, values: ["draft", "published", "archived"] },
      { type: "text", name: "internalNotes" },
      { type: "relation", name: "author", required: true, maxSelect: 1, collectionId: app.findCollectionByNameOrId("users").id, cascadeDelete: true },
      { type: "autodate", name: "created", onCreate: true },
      { type: "autodate", name: "updated", onCreate: true, onUpdate: true },
    ],
    indexes: ["CREATE INDEX idx_posts_author ON posts (author)"],
  }))

  // A view does not inherit the rules of its source collections.
  app.save(new Collection({
    type: "view",
    name: "author_totals",
    listRule: "author = @request.auth.id",
    viewRule: "author = @request.auth.id",
    viewQuery: "SELECT p.author AS id, p.author AS author, COUNT(p.id) AS total FROM posts p GROUP BY p.author",
  }))
}, (app) => {
  for (const name of ["author_totals", "posts", "mcp_admins"]) {
    app.delete(app.findCollectionByNameOrId(name))
  }
})
