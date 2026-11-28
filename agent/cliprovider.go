package agent

import (
	"context"
	"iter"
	"os"
	"strings"
	"time"

	"github.com/Autumn-27/norma/llm"

	"github.com/mkornfeld/tenor/db"
)

// CLIDefaultModel is the model name of a CLI profile that leaves the choice of
// model to the CLI. Profiles require a model name; this is the one that means
// "pass none".
const CLIDefaultModel = "default"

// CLISpec returns the CLI run parameters of a CLI-format config.
func (c Config) CLISpec() CLISpec {
	model := strings.TrimSpace(c.Model)
	if strings.EqualFold(model, CLIDefaultModel) {
		model = "" // the CLI's own default
	}
	return CLISpec{
		Format: c.Format, Model: model,
		ReasoningEffort: strings.TrimSpace(c.ReasoningEffort),
		APIKey:          strings.TrimSpace(c.APIKey), BaseURL: strings.TrimSpace(c.BaseURL),
	}
}

// cliProvider makes a CLI-agent profile usable where the harness needs a plain
// completion: the connection test, summaries, side questions. It answers with
// one CLI session that has no tools, and it never produces a tool call, so it is
// not a way to run an agent role. Roles on a CLI profile go through runCLIAgent,
// which the planner, worker and goal decomposer select before they reach here.
type cliProvider struct{ spec CLISpec }

// CLISelection lets a bare cliProvider be recognised as a CLI backend too.
func (p *cliProvider) CLISelection(context.Context) (CLISpec, bool) { return p.spec, true }

func (p *cliProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	var prompt strings.Builder
	for _, m := range req.Messages {
		text := blocksText(m.Content)
		if strings.TrimSpace(text) == "" {
			continue
		}
		if len(req.Messages) > 1 {
			prompt.WriteString("[" + string(m.Role) + "]\n")
		}
		prompt.WriteString(text)
		prompt.WriteString("\n\n")
	}
	var usage cliUsage
	text, _, err := runCLIAgent(ctx, p.spec, cliRunInput{
		System:  strings.Join(req.System, "\n\n"),
		Prompt:  strings.TrimSpace(prompt.String()) + "\n\nAnswer in plain text. Do not use any tool.",
		WorkDir: os.TempDir(), Role: cliRoleNoExec, MaxDuration: 10 * time.Minute, Label: "cli-complete",
	}, func(a db.Activity) {
		if a.Kind == "result" && a.InputTokens != nil {
			usage = cliUsage{in: *a.InputTokens, out: *a.OutputTokens, cacheRead: *a.CacheReadTokens, cacheWrite: *a.CacheWriteTokens}
		}
	})
	u := llm.Usage{InputTokens: usage.in, OutputTokens: usage.out, CacheReadTokens: usage.cacheRead, CacheWriteTokens: usage.cacheWrite}
	if err != nil {
		return llm.Message{}, "", u, err
	}
	msg := llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{Type: llm.BlockText, Text: text}}}
	return msg, "end_turn", u, nil
}

func (p *cliProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		msg, stop, usage, err := p.Complete(ctx, req)
		if err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		if !yield(llm.StreamEvent{Type: llm.SEMessageStart}, nil) {
			return
		}
		if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: blocksText(msg.Content)}, nil) {
			return
		}
		if !yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: stop, Usage: usage}, nil) {
			return
		}
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}
