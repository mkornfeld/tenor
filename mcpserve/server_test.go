package mcpserve

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func startServer(t *testing.T) *Server {
	t.Helper()
	s := New()
	if err := s.Listen("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func post(t *testing.T, s *Server, token, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, s.URL(), bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func echoRun(calls *[]string) *Run {
	return &Run{Label: "test", Tools: []Tool{{
		Name: "record_fact", Description: "record a fact",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"summary": map[string]any{"type": "string"}}},
		Call: func(_ context.Context, in json.RawMessage) (string, bool) {
			*calls = append(*calls, string(in))
			if strings.Contains(string(in), "boom") {
				panic("boom")
			}
			return "recorded " + string(in), strings.Contains(string(in), "bad")
		},
	}}}
}

func TestListenRefusesNonLoopback(t *testing.T) {
	if err := New().Listen("0.0.0.0:0"); err == nil {
		t.Fatal("a non-loopback address was accepted")
	}
}

func TestProtocol(t *testing.T) {
	s := startServer(t)
	var calls []string
	token, release := s.Register(echoRun(&calls))

	code, out := post(t, s, token, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`)
	res, _ := out["result"].(map[string]any)
	if code != 200 || res["protocolVersion"] != "2025-03-26" {
		t.Fatalf("initialize: %d %v", code, out)
	}
	if _, out := post(t, s, token, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`); out["result"].(map[string]any)["protocolVersion"] != protocolVersions[0] {
		t.Fatalf("unknown version not answered with the newest: %v", out)
	}
	if code, _ := post(t, s, token, `{"jsonrpc":"2.0","method":"notifications/initialized"}`); code != http.StatusAccepted {
		t.Fatalf("notification answered %d, want 202", code)
	}
	_, out = post(t, s, token, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	tools := out["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["name"] != "record_fact" || tools[0].(map[string]any)["inputSchema"] == nil {
		t.Fatalf("tools/list: %v", out)
	}
	_, out = post(t, s, token, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"record_fact","arguments":{"summary":"x"}}}`)
	res = out["result"].(map[string]any)
	if res["isError"] != false || !strings.Contains(res["content"].([]any)[0].(map[string]any)["text"].(string), `recorded {"summary":"x"}`) {
		t.Fatalf("tools/call: %v", out)
	}
	_, out = post(t, s, token, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"record_fact","arguments":{"summary":"bad"}}}`)
	if out["result"].(map[string]any)["isError"] != true {
		t.Fatalf("tool error not reported: %v", out)
	}
	_, out = post(t, s, token, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"record_fact","arguments":{"summary":"boom"}}}`)
	if out["result"].(map[string]any)["isError"] != true {
		t.Fatalf("a panicking tool must be a tool error: %v", out)
	}
	_, out = post(t, s, token, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"delete_everything","arguments":{}}}`)
	if out["error"] == nil {
		t.Fatalf("unknown tool accepted: %v", out)
	}
	_, out = post(t, s, token, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"record_fact"}}`)
	if out["result"] == nil || calls[len(calls)-1] != "{}" {
		t.Fatalf("missing arguments must become {}: %v %v", out, calls)
	}
	if _, out := post(t, s, token, `{"jsonrpc":"2.0","id":8,"method":"no/such"}`); out["error"] == nil {
		t.Fatalf("unknown method accepted: %v", out)
	}

	// Authentication: no token, a wrong token, and a revoked token are refused.
	if code, _ := post(t, s, "", `{"jsonrpc":"2.0","id":9,"method":"tools/list"}`); code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", code)
	}
	if code, _ := post(t, s, "deadbeef", `{"jsonrpc":"2.0","id":9,"method":"tools/list"}`); code != http.StatusUnauthorized {
		t.Fatalf("wrong token: %d", code)
	}
	before := len(calls)
	release()
	if code, _ := post(t, s, token, `{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"record_fact","arguments":{}}}`); code != http.StatusUnauthorized || len(calls) != before {
		t.Fatalf("revoked token: %d, calls %d -> %d", code, before, len(calls))
	}
}

func TestRunsAreIsolated(t *testing.T) {
	s := startServer(t)
	var a, b []string
	ta, ra := s.Register(echoRun(&a))
	defer ra()
	rb := &Run{Tools: []Tool{{Name: "prove_goal", Call: func(context.Context, json.RawMessage) (string, bool) { b = append(b, "x"); return "ok", false }}}}
	tb, releaseB := s.Register(rb)
	defer releaseB()
	if _, out := post(t, s, ta, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"prove_goal","arguments":{}}}`); out["error"] == nil || len(b) != 0 {
		t.Fatalf("run A reached run B's tool: %v", out)
	}
	if _, out := post(t, s, tb, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"prove_goal","arguments":{}}}`); out["result"] == nil || len(b) != 1 || len(a) != 0 {
		t.Fatalf("run B could not reach its own tool: %v", out)
	}
}

func TestToolCallEndsWithTheRun(t *testing.T) {
	s := startServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var sawCancelled bool
	token, release := s.Register(&Run{Ctx: ctx, Tools: []Tool{{Name: "slow", Call: func(c context.Context, _ json.RawMessage) (string, bool) {
		sawCancelled = c.Err() != nil
		return "", false
	}}}})
	defer release()
	post(t, s, token, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"slow","arguments":{}}}`)
	if !sawCancelled {
		t.Fatal("a tool call of an ended run got a live context")
	}
}

func TestBatchAndOtherMethods(t *testing.T) {
	s := startServer(t)
	var calls []string
	token, release := s.Register(echoRun(&calls))
	defer release()
	req, _ := http.NewRequest(http.MethodPost, s.URL(), strings.NewReader(`[{"jsonrpc":"2.0","id":1,"method":"ping"},{"jsonrpc":"2.0","method":"notifications/initialized"},{"jsonrpc":"2.0","id":2,"method":"tools/list"}]`))
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var batch []map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&batch)
	resp.Body.Close()
	if len(batch) != 2 {
		t.Fatalf("batch answered %d responses, want 2: %v", len(batch), batch)
	}
	get, _ := http.NewRequest(http.MethodGet, s.URL(), nil)
	get.Header.Set("Authorization", "Bearer "+token)
	if resp, _ := http.DefaultClient.Do(get); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET answered %d, want 405", resp.StatusCode)
	}
}
