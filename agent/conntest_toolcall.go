package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/transcript"
	"github.com/mkornfeld/tenor/llmrec"
)

// toolProbeName is the single tool offered by TestToolCalling.
const toolProbeName = "report_ready"

// TestToolCalling asks the model to call one trivial tool and reports whether a
// tool call came back. Every agent role works through tool calls, so a model
// that answers the plain connection test but cannot call tools is unusable here.
// That is common with self-hosted servers: the model may lack a tool-call chat
// template, or the server may need a flag to parse tool calls (vLLM's
// --enable-auto-tool-choice and --tool-call-parser, llama.cpp's --jinja).
//
// ok is false with a reason when the request succeeded but no tool call was
// returned, or when the endpoint rejected the request because it carried tools.
// err is reserved for a probe that could not be built.
func TestToolCalling(ctx context.Context, c Config) (ok bool, reason string, err error) {
	prov, err := c.NewProvider()
	if err != nil {
		return false, "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	ctx, capt := llmrec.NewCapture(ctx)
	defer logTestConnection(c, capt)
	ctx = transcript.WithSessionID(ctx, "tooltest-"+transcript.NewSessionID())

	req := llm.CompletionRequest{
		System: []string{"You are a tool-calling test. Call the " + toolProbeName + " tool exactly once with status set to \"ready\". Do not answer in text."},
		Messages: []llm.Message{
			llm.UserText("Call the " + toolProbeName + " tool now."),
		},
		Tools: []llm.ToolSchema{{
			Name:        toolProbeName,
			Description: "Report that tool calling works.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"status": map[string]any{"type": "string", "description": "Always the word ready."},
				},
				"required": []string{"status"},
			},
		}},
		MaxTokens: 8192,
	}

	called := false
	var text strings.Builder
	if c.Stream {
		for ev, serr := range prov.Stream(ctx, req) {
			if serr != nil {
				return false, toolProbeFailure(serr), nil
			}
			if ev.Type == llm.SEToolUseStart && ev.ToolName == toolProbeName {
				called = true
			}
			if ev.Type == llm.SETextDelta {
				text.WriteString(ev.Text)
			}
		}
	} else {
		msg, _, _, cerr := prov.Complete(ctx, req)
		if cerr != nil {
			return false, toolProbeFailure(cerr), nil
		}
		for _, u := range msg.ToolUses() {
			if u.Name == toolProbeName {
				called = true
			}
		}
		text.WriteString(msg.Text())
	}
	if called {
		return true, "", nil
	}
	reply := strings.TrimSpace(text.String())
	if looksLikeTextToolCall(reply) {
		return false, "the model wrote the tool call as plain text instead of returning a structured tool call; the server is not parsing tool calls for this model (check its tool-call parser or chat-template option)", nil
	}
	if reply == "" {
		return false, "the model returned neither a tool call nor text", nil
	}
	return false, "the model answered in text and did not call the tool", nil
}

func toolProbeFailure(err error) string {
	return fmt.Sprintf("the endpoint failed a request that offered a tool: %v", err)
}

// looksLikeTextToolCall recognises the common ways a model prints a tool call
// into its text when the server does not parse it into the structured field.
func looksLikeTextToolCall(reply string) bool {
	if !strings.Contains(reply, toolProbeName) {
		return false
	}
	lower := strings.ToLower(reply)
	for _, marker := range []string{"<tool_call", "<function", "<|tool", "\"name\"", "\"arguments\"", "function_call"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}
