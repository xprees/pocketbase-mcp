/// <reference path="../pb_data/types.d.ts" />
// Hooks run for changes made through MCP too. The owner is read-only there.
onRecordCreateRequest((e) => {
  if (!e.hasSuperuserAuth()) {
    e.record.set("owner", e.auth.id)
  }
  e.next()
}, "notes")
