package agent

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	acperm "github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"

	"github.com/mkornfeld/tenor/db"
	"github.com/mkornfeld/tenor/mcpserve"
)

// useCLIHost starts a real MCP server for the test and installs it.
func useCLIHost(t *testing.T) *mcpserve.Server {
	t.Helper()
	srv := mcpserve.New()
	if err := srv.Listen("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	SetCLIHost(srv, nil)
	t.Cleanup(func() { SetCLIHost(nil, nil); _ = srv.Close() })
	return srv
}

// fakeCLI puts a shell script named name first on PATH.
func fakeCLI(t *testing.T, name, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func collect(acts *[]db.Activity) func(db.Activity) {
	return func(a db.Activity) { *acts = append(*acts, a) }
}

func kinds(acts []db.Activity) string {
	var k []string
	for _, a := range acts {
		k = append(k, a.Kind)
	}
	return strings.Join(k, ",")
}

const claudeStream = `cat > "$TENOR_TEST_OUT/stdin"
printf '%s\n' "$@" > "$TENOR_TEST_OUT/args"
cat <<'EOT'
{"type":"system","subtype":"init","session_id":"s1","tools":["Bash"]}
{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"plan the proof"},{"type":"text","text":"I will write the file."}]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"lean-mathlib P.lean"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu1","content":"ok","is_error":false}]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tu2","name":"mcp__tenor__record_fact","input":{"summary":"proved"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu2","content":[{"type":"text","text":"fact 7"}]}]}}
{"type":"assistant","message":{"content":[{"type":"text","text":"Done: recorded fact 7."}]}}
{"type":"result","subtype":"success","is_error":false,"result":"Done: recorded fact 7.","usage":{"input_tokens":120,"output_tokens":30,"cache_read_input_tokens":900,"cache_creation_input_tokens":40}}
EOT
`

func TestRunClaudeCLIStream(t *testing.T) {
	useCLIHost(t)
	out := t.TempDir()
	t.Setenv("TENOR_TEST_OUT", out)
	fakeCLI(t, "claude", claudeStream)

	var acts []db.Activity
	text, reason, err := runCLIAgent(context.Background(), CLISpec{Format: FormatClaudeCLI, Model: "opus"}, cliRunInput{
		System: "ROLE PROMPT", Prompt: "THE SITUATION", WorkDir: t.TempDir(), Role: cliRoleNoExec,
		Tools: []actool.CoreTool{noteTool(nil)},
	}, collect(&acts))
	if err != nil || reason != harness.ReasonCompleted || text != "Done: recorded fact 7." {
		t.Fatalf("text %q reason %q err %v", text, reason, err)
	}
	if got := kinds(acts); got != "thinking,text,tool_use,tool_result,tool_use,tool_result,result" {
		t.Fatalf("activity kinds = %s", got)
	}
	if acts[4].Tool != "record_fact" || acts[5].Tool != "record_fact" || acts[5].Detail != "fact 7" {
		t.Fatalf("harness tool call recorded as %q / %q %q", acts[4].Tool, acts[5].Tool, acts[5].Detail)
	}
	last := acts[len(acts)-1]
	if last.IsError || *last.InputTokens != 120 || *last.OutputTokens != 30 || *last.CacheReadTokens != 900 || *last.CacheWriteTokens != 40 {
		t.Fatalf("result activity = %+v", last)
	}
	stdin, _ := os.ReadFile(filepath.Join(out, "stdin"))
	args, _ := os.ReadFile(filepath.Join(out, "args"))
	if string(stdin) != "THE SITUATION" {
		t.Fatalf("prompt on stdin = %q", stdin)
	}
	a := string(args)
	for _, want := range []string{"-p\n", "stream-json", "--strict-mcp-config", "--append-system-prompt-file", "--model\nopus", "--disallowedTools\nBash"} {
		if !strings.Contains(a, want) {
			t.Errorf("claude arguments lack %q:\n%s", want, a)
		}
	}
}

func TestRunClaudeCLIPassesSystemPromptAndMCPConfig(t *testing.T) {
	srv := useCLIHost(t)
	out := t.TempDir()
	t.Setenv("TENOR_TEST_OUT", out)
	// Copy the two private files out before the runner removes them.
	fakeCLI(t, "claude", `prev=""; for a in "$@"; do
  [ "$prev" = "--append-system-prompt-file" ] && cp "$a" "$TENOR_TEST_OUT/system"
  [ "$prev" = "--mcp-config" ] && cp "$a" "$TENOR_TEST_OUT/mcp"
  prev="$a"; done
echo '{"type":"result","subtype":"success","result":"ok","usage":{}}'
`)
	_, _, err := runCLIAgent(context.Background(), CLISpec{Format: FormatClaudeCLI}, cliRunInput{
		System: "ROLE PROMPT", Prompt: "p", WorkDir: t.TempDir(), Tools: []actool.CoreTool{noteTool(nil)},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	system, _ := os.ReadFile(filepath.Join(out, "system"))
	if !strings.HasPrefix(string(system), "ROLE PROMPT") || !strings.Contains(string(system), "mcp__tenor__X") || !strings.Contains(string(system), "record_note") {
		t.Fatalf("system prompt file = %q", system)
	}
	var cfg struct {
		MCPServers map[string]struct {
			Type    string            `json:"type"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	raw, _ := os.ReadFile(filepath.Join(out, "mcp"))
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("mcp config: %v\n%s", err, raw)
	}
	entry := cfg.MCPServers["tenor"]
	if entry.Type != "http" || entry.URL != srv.URL() || !strings.HasPrefix(entry.Headers["Authorization"], "Bearer ") {
		t.Fatalf("mcp config entry = %+v", entry)
	}
}

const codexStream = `cat > "$TENOR_TEST_OUT/stdin"
printf '%s\n' "$@" > "$TENOR_TEST_OUT/args"
echo "$TENOR_MCP_TOKEN" > "$TENOR_TEST_OUT/token"
cat <<'EOT'
{"type":"thread.started","thread_id":"t1"}
{"type":"item.completed","item":{"id":"item_0","type":"error","message":"Codex is ignoring 2 unrecognized configuration settings."}}
{"type":"turn.started"}
{"type":"item.completed","item":{"id":"item_1","type":"reasoning","text":"think"}}
{"type":"item.completed","item":{"id":"item_2","type":"agent_message","text":"I will run it."}}
{"type":"item.started","item":{"id":"item_3","type":"command_execution","command":"/bin/sh -lc 'false'","aggregated_output":"","exit_code":null,"status":"in_progress"}}
{"type":"item.completed","item":{"id":"item_3","type":"command_execution","command":"/bin/sh -lc 'false'","aggregated_output":"nope\n","exit_code":1,"status":"failed"}}
{"type":"item.started","item":{"id":"item_4","type":"mcp_tool_call","server":"tenor","tool":"record_fact","arguments":{"summary":"s"},"status":"in_progress"}}
{"type":"item.completed","item":{"id":"item_4","type":"mcp_tool_call","server":"tenor","tool":"record_fact","arguments":{"summary":"s"},"result":{"content":[{"type":"text","text":"fact 9"}],"is_error":false},"status":"completed"}}
{"type":"item.completed","item":{"id":"item_5","type":"agent_message","text":"done"}}
{"type":"turn.completed","usage":{"input_tokens":1000,"cached_input_tokens":800,"output_tokens":44}}
EOT
`

func TestRunCodexCLIStream(t *testing.T) {
	useCLIHost(t)
	out := t.TempDir()
	t.Setenv("TENOR_TEST_OUT", out)
	fakeCLI(t, "codex", codexStream)
	work := t.TempDir()

	var acts []db.Activity
	text, reason, err := runCLIAgent(context.Background(), CLISpec{Format: FormatCodexCLI, Model: "gpt-5", ReasoningEffort: "high", APIKey: "sk-test"}, cliRunInput{
		System: "ROLE PROMPT", Prompt: "THE SITUATION", WorkDir: work, Tools: []actool.CoreTool{noteTool(nil)},
	}, collect(&acts))
	if err != nil || reason != harness.ReasonCompleted || text != "done" {
		t.Fatalf("text %q reason %q err %v", text, reason, err)
	}
	if got := kinds(acts); got != "text,thinking,text,tool_use,tool_result,tool_use,tool_result,result" {
		t.Fatalf("activity kinds = %s", got)
	}
	if acts[3].Tool != "Bash" || !acts[4].IsError || !strings.Contains(acts[4].Detail, "exit code 1") {
		t.Fatalf("command activities = %+v / %+v", acts[3], acts[4])
	}
	if acts[5].Tool != "record_fact" || acts[6].Detail != "fact 9" || acts[6].IsError {
		t.Fatalf("mcp activities = %+v / %+v", acts[5], acts[6])
	}
	last := acts[len(acts)-1]
	if *last.InputTokens != 200 || *last.CacheReadTokens != 800 || *last.OutputTokens != 44 {
		t.Fatalf("usage = in %d cache %d out %d", *last.InputTokens, *last.CacheReadTokens, *last.OutputTokens)
	}
	stdin, _ := os.ReadFile(filepath.Join(out, "stdin"))
	if !strings.Contains(string(stdin), "<role_instructions>\nROLE PROMPT") || !strings.HasSuffix(strings.TrimSpace(string(stdin)), "THE SITUATION") {
		t.Fatalf("codex prompt = %q", stdin)
	}
	args, _ := os.ReadFile(filepath.Join(out, "args"))
	a := string(args)
	for _, want := range []string{"exec\n--json", "--ignore-user-config", "-C\n" + work, "mcp_servers.tenor.url=\"http://127.0.0.1:", "bearer_token_env_var=\"TENOR_MCP_TOKEN\"", "-m\ngpt-5", "model_reasoning_effort=\"high\""} {
		if !strings.Contains(a, want) {
			t.Errorf("codex arguments lack %q:\n%s", want, a)
		}
	}
	if tok, _ := os.ReadFile(filepath.Join(out, "token")); len(strings.TrimSpace(string(tok))) != 64 {
		t.Fatalf("run token in the environment = %q", tok)
	}
}

func TestRunCLIFailures(t *testing.T) {
	useCLIHost(t)
	cases := []struct {
		name, bin, script string
		format            llm.Format
		wantErr           string
	}{
		{"claude reports an error", "claude", `echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"Credit balance is too low","usage":{}}'`, FormatClaudeCLI, "Credit balance is too low"},
		{"claude exits without a result", "claude", `echo "Invalid API key" >&2; exit 1`, FormatClaudeCLI, "Invalid API key"},
		{"codex turn failed", "codex", `echo '{"type":"turn.failed","error":{"message":"usage limit reached"}}'; exit 1`, FormatCodexCLI, "usage limit reached"},
		{"codex prints nothing", "codex", `exit 0`, FormatCodexCLI, "without reporting a result"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakeCLI(t, tc.bin, tc.script)
			var acts []db.Activity
			_, reason, err := runCLIAgent(context.Background(), CLISpec{Format: tc.format}, cliRunInput{System: "s", Prompt: "p", WorkDir: t.TempDir()}, collect(&acts))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || reason != harness.ReasonModelError {
				t.Fatalf("err = %v, reason = %q; want error containing %q", err, reason, tc.wantErr)
			}
			if last := acts[len(acts)-1]; last.Kind != "result" || !last.IsError {
				t.Fatalf("last activity = %+v", last)
			}
		})
	}
}

func TestRunCLIStopsOnCancelAndOnBudget(t *testing.T) {
	useCLIHost(t)
	marker := filepath.Join(t.TempDir(), "child-alive")
	// The CLI starts a child of its own; stopping the run must stop that too.
	fakeCLI(t, "claude", `(sleep 30; touch `+marker+`) &
sleep 30`)

	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(300 * time.Millisecond); cancel() }()
	start := time.Now()
	_, _, err := runCLIAgent(ctx, CLISpec{Format: FormatClaudeCLI}, cliRunInput{System: "s", Prompt: "p", WorkDir: t.TempDir()}, nil)
	if err == nil || time.Since(start) > 15*time.Second {
		t.Fatalf("cancel: err %v after %s", err, time.Since(start))
	}

	start = time.Now()
	var acts []db.Activity
	_, reason, err := runCLIAgent(context.Background(), CLISpec{Format: FormatClaudeCLI}, cliRunInput{System: "s", Prompt: "p", WorkDir: t.TempDir(), MaxDuration: 300 * time.Millisecond}, collect(&acts))
	if err != nil || reason != harness.ReasonTimeout || time.Since(start) > 15*time.Second {
		t.Fatalf("budget: err %v reason %q after %s", err, reason, time.Since(start))
	}
	if out, _ := exec.Command("pgrep", "-f", marker).Output(); strings.TrimSpace(string(out)) != "" {
		t.Fatalf("the CLI's child process survived the run: %s", out)
	}
}

func TestRunCLIWithoutHostOrBinary(t *testing.T) {
	SetCLIHost(nil, nil)
	if _, _, err := runCLIAgent(context.Background(), CLISpec{Format: FormatCodexCLI}, cliRunInput{WorkDir: t.TempDir()}, nil); err == nil || !strings.Contains(err.Error(), "MCP server") {
		t.Fatalf("no host: %v", err)
	}
	useCLIHost(t)
	t.Setenv("PATH", t.TempDir())
	if _, _, err := runCLIAgent(context.Background(), CLISpec{Format: FormatCodexCLI}, cliRunInput{WorkDir: t.TempDir()}, nil); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("no binary: %v", err)
	}
}

// noteTool is a harness tool that appends each call's input to calls.
func noteTool(calls *[]string) actool.CoreTool {
	return actool.Build(actool.Spec{
		Name: "record_note", Description: "Record a note in the harness.",
		Schema:      obj(map[string]any{"note": str("the note")}, "note"),
		Permissions: func(context.Context, json.RawMessage, acperm.Context) acperm.Decision { return acperm.Allowed() },
		Run: func(_ context.Context, in json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
			if calls != nil {
				*calls = append(*calls, string(in)+" @"+tc.WorkingDir)
			}
			return actool.Text("noted"), nil
		},
	})
}

type testHooks struct {
	block   string
	rewrite string
	post    []string
}

func (h *testHooks) PreToolUse(_ context.Context, name string, in []byte) (bool, string, []byte) {
	if h.block != "" && strings.Contains(string(in), h.block) {
		return true, "refused by rule", nil
	}
	if h.rewrite != "" {
		return false, "", []byte(h.rewrite)
	}
	return false, "", nil
}
func (h *testHooks) PostToolUse(_ context.Context, name string, in, res []byte, isErr bool) {
	h.post = append(h.post, name+":"+string(res))
}
func (h *testHooks) Stop(context.Context, []llm.Message) (bool, []string, string) {
	return false, nil, ""
}

func TestMCPToolsRunBehindTheRunsHooks(t *testing.T) {
	var calls []string
	hooks := &testHooks{block: "forbidden"}
	in := cliRunInput{WorkDir: "/work/i7", Hooks: hooks, Tools: append(defaultTools(t.TempDir()), noteTool(&calls))}
	tools, names := in.mcpTools()
	if len(tools) != 1 || names[0] != "record_note" {
		t.Fatalf("served tools = %v; the CLI's own tools (Bash, Read, ...) must not be served", names)
	}
	if text, isErr := tools[0].Call(context.Background(), json.RawMessage(`{"note":"forbidden"}`)); !isErr || text != "refused by rule" || len(calls) != 0 {
		t.Fatalf("blocked call: %q %v, tool calls %v", text, isErr, calls)
	}
	if text, isErr := tools[0].Call(context.Background(), json.RawMessage(`{"note":"fine"}`)); isErr || text != "noted" {
		t.Fatalf("allowed call: %q %v", text, isErr)
	}
	if len(calls) != 1 || calls[0] != `{"note":"fine"} @/work/i7` || len(hooks.post) != 1 || hooks.post[0] != "record_note:noted" {
		t.Fatalf("calls %v post %v", calls, hooks.post)
	}
	hooks.rewrite = `{"note":"rewritten"}`
	tools[0].Call(context.Background(), json.RawMessage(`{"note":"original"}`))
	if calls[1] != `{"note":"rewritten"} @/work/i7` {
		t.Fatalf("rewritten input not used: %v", calls)
	}
}

func TestCLIFormatsInConfig(t *testing.T) {
	for _, f := range []string{"claude-cli", "codex-cli"} {
		c := ConfigFrom(f, "", "", "", "")
		if !IsCLIFormat(c.Format) || c.NeedsAPIKey() || c.Provider() != f || c.Model != "" || c.BaseURL != "" {
			t.Fatalf("%s: %+v", f, c)
		}
		p, err := c.NewProvider()
		if err != nil {
			t.Fatal(err)
		}
		if spec, ok := cliSelection(context.Background(), p); !ok || string(spec.Format) != f {
			t.Fatalf("%s: provider is not recognised as a CLI backend", f)
		}
	}
	if c := ConfigFrom("openai", "", "", "k", ""); IsCLIFormat(c.Format) {
		t.Fatal("openai is not a CLI format")
	}
}

// TestCLIEndToEnd drives a real CLI against the real MCP server:
//
//	TENOR_CLI_E2E=codex go test ./agent -run TestCLIEndToEnd -v
//
// It uses the login of the user running the test and spends a few thousand
// tokens. Skipped unless TENOR_CLI_E2E names the CLI.
func TestCLIEndToEnd(t *testing.T) {
	format := map[string]llm.Format{"codex": FormatCodexCLI, "claude": FormatClaudeCLI}[os.Getenv("TENOR_CLI_E2E")]
	if format == "" {
		t.Skip("set TENOR_CLI_E2E=codex or TENOR_CLI_E2E=claude to run against the real CLI")
	}
	useCLIHost(t)
	var calls []string
	work := t.TempDir()
	var acts []db.Activity
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	text, reason, err := runCLIAgent(ctx, CLISpec{Format: format}, cliRunInput{
		System:  "You are a test worker of a research harness. Follow the task exactly and stop.",
		Prompt:  "1. Create a file named hello.txt in your working directory containing exactly the text tenor-e2e (use your shell).\n2. Call the harness tool record_note with note set to the number of bytes in that file, as digits.\n3. Reply with the single word finished.",
		WorkDir: work, Tools: []actool.CoreTool{noteTool(&calls)},
	}, collect(&acts))
	for _, a := range acts {
		t.Logf("%-11s %-12s err=%-5v %s", a.Kind, a.Tool, a.IsError, firstLine(a.Summary, 140))
	}
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if reason != harness.ReasonCompleted {
		t.Errorf("reason = %q", reason)
	}
	if b, _ := os.ReadFile(filepath.Join(work, "hello.txt")); !strings.Contains(string(b), "tenor-e2e") {
		t.Errorf("hello.txt = %q: the CLI did not use its own shell in the working directory", b)
	}
	if len(calls) != 1 || !strings.Contains(calls[0], "9") && !strings.Contains(calls[0], "10") {
		t.Errorf("record_note calls = %v, want one call carrying the byte count", calls)
	}
	if !strings.Contains(strings.ToLower(text), "finished") {
		t.Errorf("final text = %q", text)
	}
	if last := acts[len(acts)-1]; last.Kind != "result" || last.OutputTokens == nil || *last.OutputTokens == 0 {
		t.Errorf("no token usage on the result activity: %+v", last)
	}
}
