package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

type server struct {
	*testing.T
	url string
}

// post sends JSON and returns the JSON answer. MCP answers may be events.
func (s server) post(path, token string, body any) map[string]any {
	s.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		s.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, s.url+path, bytes.NewReader(raw))
	if err != nil {
		s.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		s.Fatal(err)
	}
	defer res.Body.Close()
	text, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode >= 300 {
		s.Fatalf("%s: %d %s %v", path, res.StatusCode, text, err)
	}
	if _, data, ok := strings.Cut(string(text), "data: "); ok {
		text = []byte(data)
	}
	out := map[string]any{}
	if err := json.Unmarshal(bytes.TrimSpace(text), &out); err != nil {
		s.Fatalf("%s: %s", path, text)
	}
	return out
}

// account returns an API key.
func (s server) account(email string) string {
	s.Helper()
	s.post("/api/collections/users/records", "", map[string]any{"email": email, "password": "1234567890", "passwordConfirm": "1234567890"})
	auth := s.post("/api/collections/users/auth-with-password", "", map[string]any{"identity": email, "password": "1234567890"})
	return s.post("/api/mcp/keys", auth["token"].(string), map[string]any{"name": "test"})["key"].(string)
}

// call returns the result of a tool, or nil if it was refused.
func (s server) call(key, name string, args map[string]any) map[string]any {
	s.Helper()
	answer := s.post("/mcp", "Bearer "+key, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args},
	})
	result, _ := answer["result"].(map[string]any)
	if result == nil || result["isError"] == true {
		return nil
	}
	out, _ := result["structuredContent"].(map[string]any)
	return out
}

func start(t *testing.T) server {
	dir := t.TempDir()
	for _, name := range []string{"pb_migrations", "pb_hooks"} {
		if err := os.CopyFS(filepath.Join(dir, name), os.DirFS(name)); err != nil {
			t.Fatal(err)
		}
	}
	config, err := os.ReadFile("mcp.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mcp.yaml"), config, 0o600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	app := newApp(pocketbase.NewWithConfig(pocketbase.Config{DefaultDataDir: filepath.Join(dir, "pb_data"), HideStartBanner: true}))
	app.OnServe().Unbind("__pbCronStart__") // the test needs no scheduled jobs
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Listener, e.InstallerFunc = listener, nil
		return e.Next()
	})
	app.RootCmd.SetArgs([]string{"serve"})
	done := make(chan error, 1)
	go func() { done <- app.Start(); close(done) }()
	t.Cleanup(func() {
		_ = app.OnTerminate().Trigger(&core.TerminateEvent{App: app})
		<-done // it also closes the database
	})

	s := server{t, "http://" + listener.Addr().String()}
	for range 200 {
		select {
		case err := <-done:
			t.Fatalf("stopped: %v", err)
		case <-time.After(50 * time.Millisecond):
		}
		client := http.Client{Timeout: time.Second}
		if res, err := client.Get(s.url + "/api/health"); err == nil {
			res.Body.Close()
			return s
		}
	}
	t.Fatal("not ready")
	return s
}

func TestGoTools(t *testing.T) {
	s := start(t)
	ada, bob := s.account("ada@example.com"), s.account("bob@example.com")
	// A JS hook sets the owner, so JS and Go work together.
	id := s.call(ada, "create_notes", map[string]any{"text": "hello big world"})["id"]

	if got := s.call(ada, "shout_note", map[string]any{"id": id}); got["text"] != "HELLO BIG WORLD" {
		t.Errorf("tool: %v", got)
	}
	for name, args := range map[string]map[string]any{"missing": {}, "wrong": {"id": 1}, "extra": {"id": id, "x": 1}} {
		if got := s.call(ada, "shout_note", args); got != nil {
			t.Errorf("%s input is accepted: %v", name, got)
		}
	}
	if got := s.call(bob, "shout_note", map[string]any{"id": id}); got != nil {
		t.Errorf("another account can change the note: %v", got)
	}

	for key, want := range map[string]float64{ada: 1, bob: 0} {
		if got := s.call(key, "my_note_count", nil); got["total"] != want {
			t.Errorf("resource: %v, want %v", got, want)
		}
	}

	job := s.call(ada, "count_words", nil)["id"]
	var status map[string]any
	for range 100 {
		status = s.call(ada, "get_job_status", map[string]any{"id": job})
		if status["state"] != "running" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	result, _ := status["result"].(map[string]any)
	if result["words"] != 3.0 || status["progress"] != 100.0 {
		t.Errorf("job: %v", status)
	}
	if got := s.call(bob, "get_job_status", map[string]any{"id": job}); got != nil {
		t.Errorf("another account can read the job: %v", got)
	}
}
