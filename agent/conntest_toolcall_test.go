package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestToolCallingProbe(t *testing.T) {
	const usage = `"usage":{"prompt_tokens":5,"completion_tokens":5,"total_tokens":10}`
	cases := []struct {
		name       string
		status     int
		body       string
		wantOK     bool
		wantReason string
	}{
		{
			name:   "structured tool call",
			status: 200,
			body:   `{"id":"x","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"report_ready","arguments":"{\"status\":\"ready\"}"}}]},"finish_reason":"tool_calls"}],` + usage + `}`,
			wantOK: true,
		},
		{
			name:       "plain text answer",
			status:     200,
			body:       `{"id":"x","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"Sure, I am ready."},"finish_reason":"stop"}],` + usage + `}`,
			wantReason: "did not call the tool",
		},
		{
			name:       "tool call printed as text",
			status:     200,
			body:       `{"id":"x","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"<tool_call>{\"name\": \"report_ready\", \"arguments\": {\"status\": \"ready\"}}</tool_call>"},"finish_reason":"stop"}],` + usage + `}`,
			wantReason: "not parsing tool calls",
		},
		{
			name:       "a different tool is called",
			status:     200,
			body:       `{"id":"x","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"something_else","arguments":"{}"}}]},"finish_reason":"tool_calls"}],` + usage + `}`,
			wantReason: "neither a tool call nor text",
		},
		{
			name:       "endpoint rejects tools",
			status:     400,
			body:       `{"error":{"message":"this model does not support tools","type":"invalid_request_error"}}`,
			wantReason: "offered a tool",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var sent []byte
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sent, _ = io.ReadAll(r.Body)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			cfg := ConfigFrom("ollama", "m", server.URL+"/v1", "", "")
			cfg.Stream = false
			ok, reason, err := TestToolCalling(context.Background(), cfg)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (reason %q)", ok, tc.wantOK, reason)
			}
			if !strings.Contains(reason, tc.wantReason) {
				t.Fatalf("reason = %q, want it to contain %q", reason, tc.wantReason)
			}
			var req struct {
				Tools []struct {
					Function struct {
						Name string `json:"name"`
					} `json:"function"`
				} `json:"tools"`
			}
			if err := json.Unmarshal(sent, &req); err != nil {
				t.Fatalf("request body: %v\n%s", err, sent)
			}
			if len(req.Tools) != 1 || req.Tools[0].Function.Name != toolProbeName {
				t.Fatalf("probe sent tools %+v, want exactly %s", req.Tools, toolProbeName)
			}
		})
	}
}

func TestToolCallingProbeStreaming(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, chunk := range []string{
			`{"id":"x","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"report_ready","arguments":""}}]}}]}`,
			`{"id":"x","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"status\":\"ready\"}"}}]}}]}`,
			`{"id":"x","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		} {
			_, _ = w.Write([]byte("data: " + chunk + "\n\n"))
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	cfg := ConfigFrom("ollama", "m", server.URL+"/v1", "", "")
	cfg.Stream = true
	ok, reason, err := TestToolCalling(context.Background(), cfg)
	if err != nil || !ok {
		t.Fatalf("streaming probe = %v, %q, %v; want ok", ok, reason, err)
	}
}
