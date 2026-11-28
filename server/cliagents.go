package server

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/mkornfeld/tenor/agent"
	"github.com/mkornfeld/tenor/mcpserve"
)

// CLI agents (Claude Code, Codex): the harness MCP server their runs reach
// Tenor's tools through, and the way their processes are started.

// Environment variables naming the login directories mounted into the
// container. A CLI profile without an API key uses the login found there.
const (
	envClaudeConfigDir = "TENOR_CLAUDE_CONFIG_DIR"
	envCodexHome       = "TENOR_CODEX_HOME"
)

// wireCLIAgents starts the MCP server on a loopback port and installs it, with
// the process launcher, behind the CLI runner. A failure leaves CLI profiles
// unavailable (their runs report why) and everything else unaffected.
func wireCLIAgents(p ExecPrivilege) {
	srv := mcpserve.New()
	if err := srv.Listen("127.0.0.1:0"); err != nil {
		log.Printf("[cli] harness MCP server did not start, CLI agent profiles are unavailable: %v", err)
		return
	}
	log.Printf("[cli] harness MCP server for CLI agents on %s", srv.URL())
	agent.SetCLIHost(srv, cliLauncher(p))
}

// cliLauncher starts a CLI agent the way every other agent process starts: as
// the executor identity with the allowlisted environment, so the CLI's own shell
// has exactly the rights a native agent's Bash has. On top of that it gets the
// login directory, when one is mounted.
func cliLauncher(p ExecPrivilege) agent.CLILauncher {
	return func(c *exec.Cmd, spec agent.CLISpec) error {
		// The CLI is started with its final identity, so its own shell must be the
		// real bash: the PATH shim would try to switch identity a second time.
		c.Env = withoutBashShim(agentProcessEnv(p))
		applyExecCredential(c, p) // after c.Env: it sets the executor's HOME there
		var dir, env string
		switch spec.Format {
		case agent.FormatClaudeCLI:
			dir, env = loginDir(envClaudeConfigDir), "CLAUDE_CONFIG_DIR"
		case agent.FormatCodexCLI:
			dir, env = loginDir(envCodexHome), "CODEX_HOME"
		}
		if dir != "" {
			c.Env = append(c.Env, env+"="+dir)
			if err := useLoginOwner(c, p, dir); err != nil {
				return fmt.Errorf("prepare the CLI login %s: %w", dir, err)
			}
		}
		// Headless: no update checks, telemetry prompts or terminal colours.
		c.Env = append(c.Env, "DISABLE_AUTOUPDATER=1", "NO_COLOR=1", "CI=1")
		return nil
	}
}

// withoutBashShim returns env with the bash shim directory removed from PATH.
func withoutBashShim(env []string) []string {
	if bashShimDir == "" {
		return env
	}
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if rest, ok := strings.CutPrefix(kv, "PATH="); ok {
			var keep []string
			for _, dir := range filepath.SplitList(rest) {
				if dir != bashShimDir {
					keep = append(keep, dir)
				}
			}
			kv = "PATH=" + strings.Join(keep, string(os.PathListSeparator))
		}
		out = append(out, kv)
	}
	return out
}

// loginDir returns the directory an environment variable names when it exists
// and holds something.
func loginDir(env string) string {
	dir := filepath.Clean(os.Getenv(env))
	if dir == "." || dir == "" {
		return ""
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return ""
	}
	// An empty directory is a mount point nobody logged in to (Docker creates a
	// missing bind source as an empty root-owned directory): treat it as absent.
	if entries, err := os.ReadDir(dir); err != nil || len(entries) == 0 {
		return ""
	}
	return dir
}
