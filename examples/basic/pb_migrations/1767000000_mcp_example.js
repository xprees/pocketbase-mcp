/// <reference path="../pb_data/types.d.ts" />
migrate((app) => {
  const own = "author = @request.auth.id && @request.auth.collectionName = 'users'"

  // The admins profile uses superusers, who skip these rules.
  app.save(new Collection({
    type: "base",
    name: "posts",
    listRule: own,
    viewRule: own,
    createRule: null,
    updateRule: own,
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
  for (const name of ["author_totals", "posts"]) {
    app.delete(app.findCollectionByNameOrId(name))
  }
})
