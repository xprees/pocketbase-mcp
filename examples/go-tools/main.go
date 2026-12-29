// A PocketBase MCP server with a tool, a job and a resource written in Go.
package main

import (
	"log"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	pbmcp "github.com/xprees/pocketbase-mcp"
)

func main() {
	if err := newApp(pocketbase.New()).Start(); err != nil {
		log.Fatal(err)
	}
}

func newApp(app *pocketbase.PocketBase) *pocketbase.PocketBase {
	srv := pbmcp.MustRegister(app, pbmcp.Config{})
	srv.AddTool(shout)
	srv.AddJob(countWords)
	srv.AddResource(myNoteCount)
	return app
}

var shout = pbmcp.Tool{
	Name:        "shout_note",
	Description: "Write one of your notes in capital letters. Returns the new text.",
	Scope:       "notes:write",
	Input: map[string]any{
		"type":       "object",
		"properties": map[string]any{"id": map[string]any{"type": "string", "description": "Note ID"}},
		"required":   []string{"id"},
	},
	Handler: func(c *pbmcp.Call) (any, error) {
		note, err := c.App.FindRecordById("notes", c.String("id"))
		if err != nil {
			return nil, apis.NewNotFoundError("Note not found.", nil)
		}
		// c.App skips API rules, so check access here.
		ok, err := c.App.CanAccessRecord(note, c.RequestInfo, note.Collection().UpdateRule)
		if err != nil || !ok {
			return nil, apis.NewNotFoundError("Note not found.", nil)
		}
		note.Set("text", strings.ToUpper(note.GetString("text")))
		if err := c.App.Save(note); err != nil {
			return nil, err
		}
		return map[string]any{"id": note.Id, "text": note.GetString("text")}, nil
	},
}

var countWords = pbmcp.Job{
	Name:        "count_words",
	Description: "Count the words in all of your notes.",
	Scope:       "notes:read",
	Handler: func(c *pbmcp.Call) (any, error) {
		notes, err := own(c)
		if err != nil {
			return nil, err
		}
		total := 0
		for i, note := range notes {
			if err := c.Context.Err(); err != nil {
				return nil, err // the time is up
			}
			total += len(strings.Fields(note.GetString("text")))
			c.Progress(float64(100*(i+1)/len(notes)), "Counting")
		}
		return map[string]any{"words": total}, nil
	},
}

var myNoteCount = pbmcp.Resource{
	Name:        "my_note_count",
	URI:         "pb://stats/my-notes",
	Description: "How many notes you have",
	Scope:       "notes:read",
	AsTool:      true,
	Handler: func(c *pbmcp.Call) (any, error) {
		total, err := c.App.CountRecords("notes", dbx.HashExp{"owner": c.Auth.Id})
		if err != nil {
			return nil, err
		}
		return map[string]any{"total": total}, nil
	},
}

func own(c *pbmcp.Call) ([]*core.Record, error) {
	return c.App.FindAllRecords("notes", dbx.HashExp{"owner": c.Auth.Id})
}
