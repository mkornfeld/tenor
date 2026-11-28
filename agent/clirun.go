package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	actool "github.com/Autumn-27/norma/tool"

	"github.com/mkornfeld/tenor/db"
	"github.com/mkornfeld/tenor/mcpserve"
)

// CLI agents: Claude Code and Codex as the engine behind a role.
//
// A native agent is a loop Tenor runs itself against a model endpoint. A CLI
// agent is a subprocess that runs its own loop: `claude -p` or `codex exec`,
// started in the run's working directory. It uses its own shell and file tools
// there, and reaches the tools Tenor owns (the research graph, goals, the proof
// check) through the harness MCP server (package mcpserve), which serves this
// run's tool values behind this run's hooks.
//
// A run is one CLI session from start to finish. Tenor does not resume CLI
// sessions: every planner round and every worker run starts fresh from the
// prompt, which already carries the situation.

// Profile formats that select a CLI agent.
const (
	FormatClaudeCLI llm.Format = "claude-cli"
	FormatCodexCLI  llm.Format = "codex-cli"
)

// IsCLIFormat reports whether a profile format selects a CLI agent.
func IsCLIFormat(f llm.Format) bool { return f == FormatClaudeCLI || f == FormatCodexCLI }

// CLISpec says which CLI to run and how.
type CLISpec struct {
	Format llm.Format
	// Model is passed to the CLI when set; empty lets the CLI use its default.
	Model string
	// ReasoningEffort is passed to Codex when set (low, medium, high, ...).
	ReasoningEffort string
	// APIKey, when set, is given to the CLI in its environment and the CLI bills
	// that key. Empty means the CLI uses the login mounted into the container.
	APIKey string
	// BaseURL overrides the API endpoint (API-key mode only).
	BaseURL string
}

// CLIBackend is implemented by a provider that can tell, per call, that the
// profile behind it is a CLI agent. The task runtime implements it; a plain
// provider does not, and its runs stay native.
type CLIBackend interface {
	CLISelection(ctx context.Context) (CLISpec, bool)
}

func cliSelection(ctx context.Context, p llm.Provider) (CLISpec, bool) {
	if b, ok := p.(CLIBackend); ok && b != nil {
		return b.CLISelection(ctx)
	}
	return CLISpec{}, false
}

// MCPHost is the harness MCP server as the runner needs it.
type MCPHost interface {
	Register(run *mcpserve.Run) (token string, release func())
	URL() string
}

// CLILauncher prepares a CLI subprocess before it starts: the identity it runs
// under and its base environment (c.Env). The runner then appends the variables
// of the run itself. Without a launcher the process inherits the server's
// identity and environment, which is right for a developer machine and wrong for
// the container.
type CLILauncher func(c *exec.Cmd, spec CLISpec) error

var (
	cliHostMu   sync.RWMutex
	cliMCPHost  MCPHost
	cliLauncher CLILauncher
)

// SetCLIHost installs the MCP server and process launcher CLI runs use.
func SetCLIHost(h MCPHost, l CLILauncher) {
	cliHostMu.Lock()
	cliMCPHost, cliLauncher = h, l
	cliHostMu.Unlock()
}

func cliHost() (MCPHost, CLILauncher) {
	cliHostMu.RLock()
	defer cliHostMu.RUnlock()
	return cliMCPHost, cliLauncher
}

// cliOwnTools are the tools a CLI agent brings itself. Tenor's versions of them
// are left out of the MCP tool list: the CLI's own are what it is trained on.
var cliOwnTools = map[string]bool{
	"Read": true, "Write": true, "Edit": true, "MultiEdit": true, "LS": true, "Glob": true, "Grep": true,
	"Bash": true, "Sleep": true, "sleep": true, "WebFetch": true, "web_search": true, "WebSearch": true,
	"TodoWrite": true, "TaskOutput": true, "TaskStop": true, "TaskList": true,
	// Tenor's interactive shell sessions need the native loop's task manager.
	"shell_open": true, "shell_send": true, "shell_read": true, "shell_close": true, "shell_list": true,
}

// cliRole restricts what the CLI's own tools may do in a run.
type cliRole int

const (
	cliRoleFull   cliRole = iota // shell and file tools: worker, planner
	cliRoleNoExec                // no shell, no file writes: goal decomposer
)

// cliRunInput is one CLI run.
type cliRunInput struct {
	System  string
	Prompt  string
	WorkDir string
	Tools   []actool.CoreTool
	Hooks   harness.HookRunner
	// ToolOutputDir is where oversized harness tool output spills.
	ToolOutputDir string
	MaxDuration   time.Duration
	Role          cliRole
	// Label names the run in logs.
	Label string
}

// cliInputFromOptions maps the options a native run was about to use.
func cliInputFromOptions(opts agentcore.Options, prompt string, role cliRole) cliRunInput {
	return cliRunInput{
		System:        strings.Join(opts.SystemPrompt, "\n\n"),
		Prompt:        prompt,
		WorkDir:       opts.WorkingDir,
		Tools:         opts.Tools,
		Hooks:         opts.Hooks,
		ToolOutputDir: opts.ToolOutputDir,
		MaxDuration:   opts.MaxDuration,
		Role:          role,
		Label:         opts.SessionID,
	}
}

// cliToolNote tells the CLI agent how the tool names in the role prompt map to
// what it actually has.
func cliToolNote(format llm.Format, role cliRole, names []string) string {
	var b strings.Builder
	b.WriteString("\n\n**Your tools in this run**\n")
	if role == cliRoleNoExec {
		// Worded as a property of this role: said as a bare prohibition, a goal
		// decomposer records it as a constraint of the task and blocks the workers.
		b.WriteString("- Your role in this run needs no shell and no files: do not run commands and do not create or change files. This describes your own role only. It says nothing about the task or about how other agents may work on it, so never record it as a constraint.\n")
	} else {
		b.WriteString("- The file and shell tools these instructions mention (Bash, Read, Write, Edit, LS) are your own built-in tools. Use them in the working directory named above.\n")
	}
	if len(names) == 0 {
		return b.String()
	}
	if format == FormatClaudeCLI {
		b.WriteString("- The harness tools are served by the MCP server `" + mcpserve.ServerName + "`. A tool these instructions call `X` is the tool `mcp__" + mcpserve.ServerName + "__X`. They are: ")
	} else {
		b.WriteString("- The harness tools are served by the MCP server `" + mcpserve.ServerName + "`. A tool these instructions call `X` is that server's tool `X`. They are: ")
	}
	b.WriteString(strings.Join(names, ", "))
	b.WriteString(".\n- Only what you write through those harness tools reaches the rest of the team. Your final message is a summary, not a record.\n")
	return b.String()
}

// mcpTools wraps the run's harness tools for the MCP server: each call passes
// the run's PreToolUse hook (which can refuse it or rewrite its input), then the
// tool, then PostToolUse.
func (in cliRunInput) mcpTools() ([]mcpserve.Tool, []string) {
	var out []mcpserve.Tool
	var names []string
	// One harness tool call at a time per run: the tools share the run's state
	// and a native loop never runs two writing tools at once either.
	var serial sync.Mutex
	for _, t := range in.Tools {
		if t == nil || cliOwnTools[t.Name()] {
			continue
		}
		tool := t
		names = append(names, tool.Name())
		out = append(out, mcpserve.Tool{
			Name: tool.Name(), Description: tool.Description(), InputSchema: tool.InputSchema(),
			Call: func(ctx context.Context, input json.RawMessage) (string, bool) {
				serial.Lock()
				defer serial.Unlock()
				name := tool.Name()
				if in.Hooks != nil {
					block, msg, updated := in.Hooks.PreToolUse(ctx, name, input)
					if block {
						if msg == "" {
							msg = "this call was refused by the harness"
						}
						return msg, true
					}
					if len(updated) > 0 {
						input = updated
					}
				}
				res, err := tool.Call(ctx, input, &actool.ToolContext{WorkingDir: in.WorkDir, OutputDir: in.ToolOutputDir})
				if err != nil {
					return "tool error: " + err.Error(), true
				}
				text := blocksText(res.Content)
				for _, m := range res.Extra {
					if extra := blocksText(m.Content); extra != "" {
						text += "\n\n" + extra
					}
				}
				if in.Hooks != nil {
					in.Hooks.PostToolUse(ctx, name, input, []byte(text), res.IsError)
				}
				return text, res.IsError
			},
		})
	}
	return out, names
}

// cliUsage accumulates token counts reported by the CLI.
type cliUsage struct{ in, out, cacheRead, cacheWrite int }

func (u cliUsage) activity(a db.Activity) db.Activity {
	a.InputTokens, a.OutputTokens = &u.in, &u.out
	a.CacheReadTokens, a.CacheWriteTokens = &u.cacheRead, &u.cacheWrite
	return a
}

// runCLIAgent runs one CLI session to completion and reports it through emit in
// the same activity shapes a native run produces. It returns the final message.
func runCLIAgent(ctx context.Context, spec CLISpec, in cliRunInput, emit func(db.Activity)) (string, harness.TerminalReason, error) {
	rec := func(a db.Activity) {
		if emit != nil {
			emit(a)
		}
	}
	fail := func(err error) (string, harness.TerminalReason, error) {
		rec(db.Activity{Kind: "result", IsError: true, Summary: firstLine("execution error: "+err.Error(), 400), Detail: err.Error()})
		return "", harness.ReasonModelError, err
	}
	host, launcher := cliHost()
	if host == nil || host.URL() == "" {
		return fail(errors.New("CLI agents are not available: the harness MCP server is not running"))
	}
	bin := "claude"
	if spec.Format == FormatCodexCLI {
		bin = "codex"
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		return fail(fmt.Errorf("%s is not installed in this environment, so a %s profile cannot run", bin, spec.Format))
	}
	if strings.TrimSpace(in.WorkDir) == "" {
		return fail(errors.New("a CLI run needs a working directory"))
	}

	tools, names := in.mcpTools()
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	token, release := host.Register(&mcpserve.Run{Label: in.Label, Ctx: runCtx, Tools: tools})
	defer release()

	// Private files of the run (prompt, MCP configuration with the token): a
	// directory outside every working directory, removed when the run ends.
	priv, err := os.MkdirTemp("", "tenor-cli-")
	if err != nil {
		return fail(err)
	}
	defer os.RemoveAll(priv)

	system := in.System + cliToolNote(spec.Format, in.Role, names)
	var args []string
	var stdin string
	env := []string{"TENOR_MCP_TOKEN=" + token}
	switch spec.Format {
	case FormatClaudeCLI:
		sysFile := filepath.Join(priv, "system.md")
		mcpFile := filepath.Join(priv, "mcp.json")
		mcpCfg, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{
			mcpserve.ServerName: map[string]any{"type": "http", "url": host.URL(), "headers": map[string]string{"Authorization": "Bearer " + token}},
		}})
		if err := writeCLIFiles(priv, map[string][]byte{sysFile: []byte(system), mcpFile: mcpCfg}); err != nil {
			return fail(err)
		}
		args = []string{"-p", "--output-format", "stream-json", "--verbose",
			"--mcp-config", mcpFile, "--strict-mcp-config",
			"--append-system-prompt-file", sysFile,
			"--permission-mode", "bypassPermissions"}
		if in.Role == cliRoleNoExec {
			args = append(args, "--disallowedTools", "Bash", "Write", "Edit", "MultiEdit", "NotebookEdit")
		}
		if spec.Model != "" {
			args = append(args, "--model", spec.Model)
		}
		stdin = in.Prompt
		// A harness tool can run for many minutes (a proof check).
		env = append(env, "MCP_TOOL_TIMEOUT=1800000")
		switch {
		case strings.HasPrefix(spec.APIKey, "sk-ant-oat"):
			// A long-lived subscription token from `claude setup-token`.
			env = append(env, "CLAUDE_CODE_OAUTH_TOKEN="+spec.APIKey)
		case spec.APIKey != "":
			env = append(env, "ANTHROPIC_API_KEY="+spec.APIKey)
		}
		if spec.BaseURL != "" {
			env = append(env, "ANTHROPIC_BASE_URL="+spec.BaseURL)
		}
	case FormatCodexCLI:
		if err := writeCLIFiles(priv, nil); err != nil {
			return fail(err)
		}
		args = []string{"exec", "--json", "--skip-git-repo-check", "--ephemeral", "--ignore-user-config",
			"-C", in.WorkDir,
			// The container is the sandbox: Codex's own needs kernel features a
			// container does not grant.
			"--dangerously-bypass-approvals-and-sandbox",
			"-c", "mcp_servers." + mcpserve.ServerName + ".url=" + tomlString(host.URL()),
			"-c", "mcp_servers." + mcpserve.ServerName + ".bearer_token_env_var=" + tomlString("TENOR_MCP_TOKEN"),
			"-c", "mcp_servers." + mcpserve.ServerName + ".tool_timeout_sec=1800",
		}
		if spec.Model != "" {
			args = append(args, "-m", spec.Model)
		}
		if spec.ReasoningEffort != "" {
			args = append(args, "-c", "model_reasoning_effort="+tomlString(spec.ReasoningEffort))
		}
		args = append(args, "-") // prompt on standard input
		// Codex has no system-prompt option: the role instructions lead the prompt.
		stdin = "<role_instructions>\n" + system + "\n</role_instructions>\n\n" + in.Prompt
		if spec.APIKey != "" {
			env = append(env, "CODEX_API_KEY="+spec.APIKey, "OPENAI_API_KEY="+spec.APIKey)
		}
		if spec.BaseURL != "" {
			env = append(env, "OPENAI_BASE_URL="+spec.BaseURL)
		}
	default:
		return fail(fmt.Errorf("%q is not a CLI agent format", spec.Format))
	}

	if in.MaxDuration > 0 {
		var cancelT context.CancelFunc
		runCtx, cancelT = context.WithTimeout(runCtx, in.MaxDuration)
		defer cancelT()
	}
	c := exec.CommandContext(runCtx, path, args...)
	c.Dir = in.WorkDir
	c.Env = os.Environ()
	if launcher != nil {
		if err := launcher(c, spec); err != nil {
			return fail(err)
		}
	}
	c.Env = append(c.Env, env...)
	if err := shareCLIPrivateDir(c, priv); err != nil {
		return fail(err)
	}
	setCLIProcessGroup(c)
	c.WaitDelay = 10 * time.Second
	c.Stdin = strings.NewReader(stdin)
	stdout, err := c.StdoutPipe()
	if err != nil {
		return fail(err)
	}
	var stderr tailBuffer
	c.Stderr = &stderr
	if err := c.Start(); err != nil {
		return fail(fmt.Errorf("start %s: %w", bin, err))
	}

	p := &cliStream{rec: rec, format: spec.Format}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64<<10), 32<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		p.line(line)
	}
	_, _ = io.Copy(io.Discard, stdout)
	waitErr := c.Wait()
	p.flushText()

	switch {
	case ctx.Err() != nil: // paused, killed by the planner, or shutting down
		rec(p.usage.activity(db.Activity{Kind: "result", Summary: "run interrupted: " + ctx.Err().Error(), Detail: ctx.Err().Error()}))
		return p.final, harness.ReasonAbortedTools, ctx.Err()
	case runCtx.Err() == context.DeadlineExceeded:
		msg := fmt.Sprintf("the run reached its time budget (%s) and was stopped; work not yet recorded through the harness tools is lost", in.MaxDuration)
		rec(p.usage.activity(db.Activity{Kind: "result", Summary: msg, Detail: msg}))
		return p.final, harness.ReasonTimeout, nil
	}
	if p.errText == "" && waitErr != nil {
		p.errText = fmt.Sprintf("%s exited with an error (%v)", bin, waitErr)
		if tail := strings.TrimSpace(stderr.String()); tail != "" {
			p.errText += ": " + tail
		}
	}
	if p.errText == "" && !p.sawResult {
		p.errText = bin + " ended without reporting a result"
		if tail := strings.TrimSpace(stderr.String()); tail != "" {
			p.errText += ": " + tail
		}
	}
	if p.errText != "" {
		err := errors.New(p.errText)
		rec(p.usage.activity(db.Activity{Kind: "result", IsError: true, Summary: firstLine("execution error: "+p.errText, 400), Detail: p.errText}))
		return p.final, harness.ReasonModelError, err
	}
	rec(p.usage.activity(db.Activity{Kind: "result", Summary: firstLine(p.final, 400), Detail: p.final}))
	if p.maxTurns {
		return p.final, harness.ReasonMaxTurns, nil
	}
	return p.final, harness.ReasonCompleted, nil
}

// writeCLIFiles writes the run's private files, readable by the CLI process.
func writeCLIFiles(dir string, files map[string][]byte) error {
	for path, data := range files {
		if err := os.WriteFile(path, data, 0o640); err != nil {
			return err
		}
	}
	return nil
}

// tomlString renders s as a TOML basic string for a Codex -c override.
func tomlString(s string) string {
	b, _ := json.Marshal(s) // a JSON string is a valid TOML basic string for these values
	return string(b)
}

// tailBuffer keeps the last few kilobytes written to it.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > 4096 {
		t.buf = t.buf[len(t.buf)-4096:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

// cliStream turns the CLI's event lines into activity records.
type cliStream struct {
	rec    func(db.Activity)
	format llm.Format

	pendingText string // last assistant text, held back so the final answer is not recorded twice
	lastMsg     string // Codex: the most recent agent message, the final answer once the turn completes
	final       string
	errText     string
	sawResult   bool
	maxTurns    bool
	usage       cliUsage
	toolNames   map[string]string
}

func (p *cliStream) flushText() {
	if s := strings.TrimSpace(p.pendingText); s != "" && s != strings.TrimSpace(p.final) {
		p.rec(db.Activity{Kind: "text", Summary: firstLine(s, 200), Detail: s})
	}
	p.pendingText = ""
}

func (p *cliStream) text(s string) {
	p.flushText()
	p.pendingText = s
}

func (p *cliStream) thinking(s string) {
	p.flushText()
	if s = strings.TrimSpace(s); s != "" {
		p.rec(db.Activity{Kind: "thinking", Summary: firstLine(s, 200), Detail: s})
	}
}

func (p *cliStream) toolUse(id, name, input string) {
	p.flushText()
	if p.toolNames == nil {
		p.toolNames = map[string]string{}
	}
	p.toolNames[id] = name
	p.rec(db.Activity{Kind: "tool_use", Tool: name, ToolUseID: id, Summary: name + " " + firstLine(input, 200), Detail: input})
}

func (p *cliStream) toolResult(id, output string, isErr bool) {
	p.flushText()
	p.rec(db.Activity{Kind: "tool_result", Tool: p.toolNames[id], ToolUseID: id, IsError: isErr, Summary: firstLine(output, 200), Detail: output})
}

// harnessToolName strips the MCP prefix Claude Code puts on harness tools, so a
// call shows under the same name whichever agent made it.
func harnessToolName(name string) string {
	return strings.TrimPrefix(name, "mcp__"+mcpserve.ServerName+"__")
}

func (p *cliStream) line(raw []byte) {
	if p.format == FormatCodexCLI {
		p.codexLine(raw)
		return
	}
	p.claudeLine(raw)
}

// claudeLine handles one line of `claude -p --output-format stream-json`.
func (p *cliStream) claudeLine(raw []byte) {
	var ev struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
		IsError bool   `json:"is_error"`
		Result  string `json:"result"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Usage struct {
			In         int `json:"input_tokens"`
			Out        int `json:"output_tokens"`
			CacheRead  int `json:"cache_read_input_tokens"`
			CacheWrite int `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(raw, &ev) != nil {
		return
	}
	switch ev.Type {
	case "assistant", "user":
		var blocks []struct {
			Type      string          `json:"type"`
			Text      string          `json:"text"`
			Thinking  string          `json:"thinking"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Input     json.RawMessage `json:"input"`
			ToolUseID string          `json:"tool_use_id"`
			Content   json.RawMessage `json:"content"`
			IsError   bool            `json:"is_error"`
		}
		if json.Unmarshal(ev.Message.Content, &blocks) != nil {
			return // a plain-string user message: the prompt echo
		}
		for _, b := range blocks {
			switch b.Type {
			case "text":
				if ev.Type == "assistant" {
					p.text(b.Text)
				}
			case "thinking":
				p.thinking(b.Thinking)
			case "tool_use":
				p.toolUse(b.ID, harnessToolName(b.Name), string(b.Input))
			case "tool_result":
				p.toolResult(b.ToolUseID, claudeResultText(b.Content), b.IsError)
			}
		}
	case "result":
		p.sawResult = true
		p.usage = cliUsage{in: ev.Usage.In, out: ev.Usage.Out, cacheRead: ev.Usage.CacheRead, cacheWrite: ev.Usage.CacheWrite}
		p.final = ev.Result
		switch {
		case ev.Subtype == "error_max_turns":
			p.maxTurns = true
		case ev.IsError || strings.HasPrefix(ev.Subtype, "error"):
			p.errText = "Claude Code reported an error"
			if ev.Result != "" {
				p.errText += ": " + ev.Result
			} else if ev.Subtype != "" {
				p.errText += " (" + ev.Subtype + ")"
			}
		}
	}
}

// claudeResultText reads a tool_result's content: a string or a list of blocks.
func claudeResultText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return string(raw)
	}
	var b strings.Builder
	for _, blk := range blocks {
		if blk.Text != "" {
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString(blk.Text)
		}
	}
	return b.String()
}

// codexLine handles one line of `codex exec --json`.
func (p *cliStream) codexLine(raw []byte) {
	var ev struct {
		Type    string `json:"type"`
		Message string `json:"message"`
		Error   struct {
			Message string `json:"message"`
		} `json:"error"`
		Usage struct {
			In     int `json:"input_tokens"`
			Cached int `json:"cached_input_tokens"`
			Out    int `json:"output_tokens"`
		} `json:"usage"`
		Item struct {
			ID        string          `json:"id"`
			Type      string          `json:"type"`
			Text      string          `json:"text"`
			Message   string          `json:"message"`
			Command   string          `json:"command"`
			Output    string          `json:"aggregated_output"`
			ExitCode  *int            `json:"exit_code"`
			Status    string          `json:"status"`
			Server    string          `json:"server"`
			Tool      string          `json:"tool"`
			Arguments json.RawMessage `json:"arguments"`
			Result    json.RawMessage `json:"result"`
			Error     json.RawMessage `json:"error"`
			Query     string          `json:"query"`
			Changes   json.RawMessage `json:"changes"`
		} `json:"item"`
	}
	if json.Unmarshal(raw, &ev) != nil {
		return
	}
	it := ev.Item
	switch ev.Type {
	case "item.started":
		switch it.Type {
		case "command_execution":
			in, _ := json.Marshal(map[string]string{"command": it.Command})
			p.toolUse(it.ID, "Bash", string(in))
		case "mcp_tool_call":
			p.toolUse(it.ID, codexToolName(it.Server, it.Tool), rawOrEmpty(it.Arguments))
		}
	case "item.completed":
		switch it.Type {
		case "agent_message":
			p.text(it.Text)
			p.lastMsg = it.Text
		case "reasoning":
			p.thinking(it.Text)
		case "command_execution":
			if _, started := p.toolNames[it.ID]; !started {
				in, _ := json.Marshal(map[string]string{"command": it.Command})
				p.toolUse(it.ID, "Bash", string(in))
			}
			failed := it.Status == "failed" || (it.ExitCode != nil && *it.ExitCode != 0)
			out := it.Output
			if it.ExitCode != nil && *it.ExitCode != 0 {
				out += fmt.Sprintf("\n[exit code %d]", *it.ExitCode)
			}
			p.toolResult(it.ID, out, failed)
		case "mcp_tool_call":
			if _, started := p.toolNames[it.ID]; !started {
				p.toolUse(it.ID, codexToolName(it.Server, it.Tool), rawOrEmpty(it.Arguments))
			}
			text, isErr := codexMCPResult(it.Result, it.Error)
			p.toolResult(it.ID, text, isErr || it.Status == "failed")
		case "file_change":
			p.toolUse(it.ID, "Edit", rawOrEmpty(it.Changes))
			p.toolResult(it.ID, "files changed", it.Status == "failed")
		case "web_search":
			in, _ := json.Marshal(map[string]string{"query": it.Query})
			p.toolUse(it.ID, "WebSearch", string(in))
		case "error":
			// Codex reports configuration warnings as error items; they are not
			// failures of the run.
			if m := strings.TrimSpace(it.Message); m != "" {
				p.flushText()
				p.rec(db.Activity{Kind: "text", Summary: firstLine("codex: "+m, 200), Detail: "codex: " + m})
			}
		}
	case "turn.completed":
		p.sawResult = true
		p.usage.in += ev.Usage.In - ev.Usage.Cached
		p.usage.cacheRead += ev.Usage.Cached
		p.usage.out += ev.Usage.Out
		p.final = p.lastMsg
	case "turn.failed":
		p.errText = "Codex reported an error: " + firstNonEmpty(ev.Error.Message, "the turn failed")
	case "error":
		if p.errText == "" {
			p.errText = "Codex reported an error: " + firstNonEmpty(ev.Message, "unknown error")
		}
	}
}

func codexToolName(server, tool string) string {
	if server == mcpserve.ServerName || server == "" {
		return tool
	}
	return server + "." + tool
}

func rawOrEmpty(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return "{}"
	}
	return string(raw)
}

// codexMCPResult reads the result or error of a Codex mcp_tool_call item.
func codexMCPResult(result, errRaw json.RawMessage) (string, bool) {
	if len(errRaw) > 0 && string(errRaw) != "null" {
		var e struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(errRaw, &e) == nil && e.Message != "" {
			return e.Message, true
		}
		return string(errRaw), true
	}
	var r struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"is_error"`
		IsErr2  bool `json:"isError"`
	}
	if json.Unmarshal(result, &r) != nil {
		return string(result), false
	}
	var b strings.Builder
	for _, c := range r.Content {
		if c.Text != "" {
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString(c.Text)
		}
	}
	return b.String(), r.IsError || r.IsErr2
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
