/// <reference path="../pb_data/types.d.ts" />
migrate((app) => {
  const own = "owner = @request.auth.id"
  app.save(new Collection({
    type: "base",
    name: "notes",
    listRule: own,
    viewRule: own,
    createRule: "@request.auth.id != ''",
    updateRule: own,
    deleteRule: own,
    fields: [
      { type: "text", name: "text", required: true, max: 5000 },
      { type: "relation", name: "owner", maxSelect: 1, collectionId: app.findCollectionByNameOrId("users").id, cascadeDelete: true },
      { type: "autodate", name: "created", onCreate: true },
    ],
  }))
}, (app) => {
  app.delete(app.findCollectionByNameOrId("notes"))
})
