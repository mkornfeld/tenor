# Tenor build progress

Tenor is being built out of a fork of ARTEX in milestones. Each milestone ends with a pause:
run the listed test, record the outcome here, fix or re-plan, then continue. A milestone is
merged only after its test passes.

| # | Milestone | Status |
|---|---|---|
| M0 | Builds, baseline green, renamed to Tenor | done 2026-11-28 |
| M1 | Research toolchain image (Lean, gcc/clang, uv, local and LAN models) | done 2026-11-28 |
| M2 | First proof: research domains, harness-run Lean check | done 2026-11-28 |
| M6 | Claude Code and Codex in every role (pulled forward, see below) | done 2026-11-28 |
| M3 | General goal checks (command, reviewer, human) | built; awaiting sign-off |
| M4 | Message board (per task and global) | not started |
| M5 | Specialists and intent routing | not started |
| M7 | Progress tracking and key findings | not started |
| M8 | Pentest code removed | not started |
| M9 | First real research runs | not started |

Order change (2026-11-28): M6 was moved ahead of M3 to M5 at the owner's request. The only
model that runs on this machine is a 4-billion-parameter one on CPU, which cannot carry a role
(see M2), so Codex and Claude Code are the practical way to run tasks here.

## M0: builds, baseline green, renamed to Tenor

Branch: `m0-baseline-rename`. Started 2026-11-27.

### Done

- `go mod download` fetched every dependency, including the agent-loop library
  (`github.com/BaaRai/Norma v0.4.11`, replacing `github.com/Autumn-27/norma`). `go build ./...`
  passes.
- Baseline on the untouched fork: `scripts/verify.sh --go-only` passed (gofmt, build, vet,
  tests). No PostgreSQL was configured for that run, so database-dependent tests skipped
  themselves.
- Renamed ARTEX to Tenor in 513 tracked files: Go module path `github.com/mkornfeld/tenor`,
  `cmd/tenor` and `cmd/tenor-archive-check`, compose services and image names, UI text,
  HTTP header and cookie names, `TENOR_*` environment variables.
- Old `ARTEX_*` environment variables still work: `config.ApplyLegacyEnv` copies each to its
  `TENOR_*` name at start-up (a `TENOR_*` value wins), removes the old name from the process
  environment, and prints a deprecation note. To be removed in M8.
- README carries a fork notice crediting upstream ARTEX; the upstream Discord links are removed.
- The agent-loop library is pinned in the repository at `third_party/norma` (2 MB, Apache-2.0,
  unmodified) and `go.mod` replaces the module with that directory. The plan said
  `go mod vendor`; that would have added 265 MB for every dependency, so only this one module
  is kept in-repo. The Dockerfile copies it before `go mod download`, and the gofmt checks skip
  `third_party/`.
- `docker-compose.yml` and `docker-compose.ghcr.yml` set `name: tenor`, so container and volume
  names do not depend on the checkout directory name.

### Left untouched on purpose

- `LICENSE` (AGPL-3.0) and `web/LICENSE`.
- `CHANGELOG.md`: upstream history, kept as written.
- The pentest feature text in the README and docs. It is rewritten when the pentest code is
  removed (M8).

### Findings from reading Norma

- `harness.HookRunner.PreToolUse` can block a call (its message becomes the tool result) or
  rewrite the input; `PostToolUse` returns nothing. Unread board posts therefore cannot be
  delivered through hooks without blocking a call. M4 will append them to tool results by
  wrapping the tools.
- `norma/mcp` is client-only (`NewStdioClient`, `InProcessServer` builds client-side tools).
  The harness-hosted MCP server for CLI agents (M6) is new code.
- `tool.ToolContext` methods are nil-safe for progress reporting, and the repo already calls
  `CoreTool.Call(ctx, raw, nil)`, so serving tools outside the agent loop is workable.

### Issues hit

- `traffic.TestSinkStripsAndMarks` failed after the rename: the test carried the old marker
  name base64-encoded, which a text rename cannot see. Fixed by re-encoding. A search for other
  base64 or hex encodings of the old name found none.

### Test results (2026-11-28)

| Check | Result |
|---|---|
| `scripts/verify.sh --go-only` on the untouched fork, no database | passed; database tests skipped |
| `scripts/verify.sh` on the renamed tree, with PostgreSQL 16 (`TENOR_PG_DSN`) | passed: gofmt, build, vet, `go test -p 1 ./...`, web type-check and unit tests, posture, benchmark, changelog and bot checks |
| `docker compose up -d --build` | image builds; `tenor-postgres-1` healthy, `tenor-tenor-1` listening on :8787 |
| `http://127.0.0.1:8787/` | HTTP 200; page title reads "Tenor" |
| Repository-wide search for the old name | only the README fork notice, `CHANGELOG.md`, `LICENSE` and `third_party/` |

Not yet tested:

- Starting a task in the UI. That needs the one-time setup (admin password) and an LLM profile,
  which are the owner's to enter.
- `scripts/verify.sh --full` (race tests and the web static build).
- The GitHub Actions workflows, which have not run on this fork.

### Renames (2026-11-28)

- GitHub repository renamed to `mkornfeld/tenor` by the owner; `origin` points at
  `git@github.com:mkornfeld/tenor.git` and `git ls-remote` succeeds.
- Checkout directory renamed to `tenor`. A `mathtex` symlink beside it keeps old paths working
  and can be deleted once nothing uses it.
- The stack was restarted from the new path and answers on :8787.

### Sign-off

Owner checked the UI on 2026-11-28 and approved. Merged into `main`.

### Open items

- README, docs and scripts still reference published releases and container images
  (`ghcr.io/mkornfeld/tenor`, GitHub releases) that this fork does not publish.
- The update check queries the fork's GitHub releases, which do not exist yet.

## M1: research toolchain image

Branch: `m1-research-toolchain`. Started 2026-11-28.

### Done

- Image: `build-essential`, `clang`, `cmake`, `gdb`, `pkg-config`, `libgmp-dev`; uv 0.13.10 and
  elan v4.4.0 from checksum-pinned release tarballs; Lean 4.36.0; Mathlib v4.36.0 fetched with
  its prebuilt cache into `/opt/lean/mathlib-template` (source in `lean/mathlib-template/`).
- `lean`, `lake` and `leanc` are linked straight to the toolchain, not to elan's proxies, so
  agent commands need no extra environment variable. The plan's additions to the command
  environment allowlist turned out not to be needed: uv keeps its cache and Python installs
  under the executor's home.
- `lean-mathlib File.lean` checks a file against the prebuilt Mathlib without a Lake project.
- System git config trusts the root-owned template directories, which Lake inspects.
- Built-in deny rules that fire on ordinary code and build commands are switched off once
  (`db/intercept_research_rules.go`); mkfs, dd to a device, deleting system directories and the
  fork bomb rule stay on. This is global, so it also applies to pentest-style tasks.
- `docker-compose.yml` defines `host.docker.internal`, so the container can reach a model
  server on the host.

### Measurements (2026-11-28, as the executor user uid 10001, minimal environment)

| Check | Result |
|---|---|
| `lean-mathlib` on a file importing Mathlib | passes in 6 to 12 s |
| `lake env lean File.lean` from the template | passes in about 9 s |
| Own Lake project with a path dependency on the template's Mathlib | passes; 83 s the first time, 33 s on a second project, 13 s after an edit |
| `gcc` hello world; `clang --version` | passes (clang 14) |
| `uv run` on a script declaring `sympy` | passes in about 4 s, Python 3.12 |
| Writing under `/opt/lean` as the executor | refused, as intended |
| Database tests for the rule defaults | pass |

Image size grew from 6.0 GB to 20.3 GB (Mathlib build 7.4 GB, Lean toolchain 3.2 GB).

### Findings

- `lean` exits 0 on a file that uses `sorry`; it only prints a warning. The M2 checker must
  look for it explicitly and inspect `#print axioms`.
- The model URL guard (`server/server_mgmt.go`) covers only model listing and triage. Agent
  calls and the connection test already reach private and LAN addresses, so local and LAN
  models work for inference today; only the "list models" button is refused for them unless
  `TENOR_LLM_PRIVATE_ENDPOINTS` names the endpoint.
- Running the stack from the checkout leaves a root-owned `data/` inside the Go module, and
  `go build ./...` then fails on `data/exec-home`. Worked around by writing a `go.mod` marker
  into `data/` from inside the container. Needs a permanent fix.

### Model support (2026-11-28)

GLM, Kimi, DeepSeek and other open models run through a local model server, and Tenor talks to
the server. Ollama, llama.cpp, vLLM and LM Studio all speak the OpenAI chat API, which the
existing profile formats cover; the hosted DeepSeek, Moonshot and Zhipu APIs work as ordinary
API profiles.

- Connection test: with `check_tools` (sent by the UI's test button) a passing test is followed
  by one request that asks the model to call a tool. The result is shown as "Tool calling
  works" or a warning that says what is missing, including the case where the server prints the
  call as text because its tool-call parser is not enabled. The probe is opt-in so existing
  callers still make exactly one request.
- Settings page: "Private model servers", a stored `host:port` allow-list merged with
  `TENOR_LLM_PRIVATE_ENDPOINTS`, so the model list can be fetched from a LAN server without a
  restart. A malformed entry is rejected by name.
- LLM profile form: presets for Ollama, llama.cpp, vLLM and LM Studio. Each selects the keyless
  OpenAI-compatible format (stored as `ollama`) and the server's default port on
  `host.docker.internal`.

| Check | Result |
|---|---|
| `scripts/verify.sh` on the branch, with PostgreSQL 16 | passed |
| Tool-calling probe against fake servers (structured call, text answer, call printed as text, wrong tool, HTTP 400, streaming) | pass |
| Allow-list parsing and guard construction | pass |
| Web type-check and translation dictionary check | pass |
| From the container, `curl http://host.docker.internal:18080/v1/models` against a stand-in server on the host | reachable |
| Rebuilt image serves the new UI | yes |

Not yet tested:

- A real model server. None is installed on this machine (no GPU, 15 GB RAM), so the presets,
  model listing and the tool-calling check have not been exercised against Ollama, llama.cpp,
  vLLM or LM Studio.
- The new settings card and preset buttons in a browser.

One detour worth knowing: the first version ran the tool probe on every connection test, which
broke four server tests that assert a single request per test. Making it opt-in fixed them.

### Local Qwen through Ollama (2026-11-28)

`docker-compose.ollama.yml` is an optional overlay that runs an Ollama model server beside
Tenor (CPU only, published on 127.0.0.1:11434, reachable from Tenor as `http://ollama:11434`).
`qwen3:4b` (2.5 GB) is pulled into its volume.

| Check, against `qwen3:4b` on this machine's CPU (8 cores, no GPU) | Result |
|---|---|
| Connection test, non-streaming | reply "OK" in 11.8 s |
| Connection test, streaming | reply "OK" in 6.3 s |
| Tool-calling probe, non-streaming and streaming | structured tool call returned; about 27 s each |
| Model list fetched from inside the Tenor container | `qwen3:4b` listed |

These ran Tenor's own probe functions (`agent.TestConnection`, `agent.TestToolCalling`) from a
throwaway program, not the UI's test button, which needs the owner's login.

At about 27 s per tool call this model is usable for testing the plumbing, not for real work.
Whether a 4-billion-parameter model can carry a planner or worker role is unknown until M2.

### Sign-off

Merged into `main` on 2026-11-28 on the owner's go-ahead to move on. The owner's own look at the
settings card and preset buttons is still outstanding, as is the permanent fix for
`go build ./...` failing when the stack's `data/` directory sits inside the checkout.

## M2: first proof

Branch: `m2-first-proof`. Started 2026-11-28.

### Done

- **Domains.** `tasks.domain` (migration `0016_domains.sql`): `pentest` (the default, unchanged
  behaviour), `math-lean`, `general`. The new-task form has a domain selector. A research task
  skips the pentest target gate and target seeding, and has asset coverage and the asset target
  gate off. The plan's `domains` table is not built: the three domains are defined in code
  (`db/domain.go`) until user-defined domains are needed.
- **Research prompts** (`agent/prompts_research.go`) for the planner, worker and goal
  decomposer, with a domain paragraph each. They are code defaults; they are not yet editable in
  the UI the way the pentest prompts are.
- **Research tool sets** (`agent/research_tools.go`): graph, intent, fact and goal tools,
  without the asset, scope, scanner, credential and finding tools.
- **Lean check** (`verify/lean.go`). In a `math-lean` task every goal carries a
  `lean_statement`, a Lean proposition. `set_goals` has Lean elaborate it and refuses a goal
  whose statement Lean rejects. A goal closes only through `submit_lean_proof(goal_id, path,
  theorem)`: the harness appends `theorem <random name> : (<statement>) := @<theorem>` and
  `#print axioms` to the submitted file and runs Lean on it as the unprivileged executor. It
  passes only if Lean exits cleanly and the axioms are within `propext`, `Classical.choice`,
  `Quot.sound`. On a pass the harness records the proof (with its source) as a fact, links it to
  the goal and marks the goal met; when the last goal closes the task completes.
  `prove_goal` refuses a goal that has a Lean statement.
- The plan's `skills/lean4/SKILL.md` is folded into the math-lean worker prompt.

### Test results (2026-11-28)

| Check | Result |
|---|---|
| Lean in the image, as the executor: correct proof / `sorry` / classical proof / malformed statement | passes with no axioms / rejected (`sorryAx`) / passes with the three standard axioms / rejected |
| `go test ./verify` (verdicts against a fake Lean: axioms, `sorry`, `native_decide`, own axiom, wrong statement, swallowed footer, forged axioms line) | pass |
| `go test ./agent` with PostgreSQL: domain stored and validated, tool sets per domain, goals need a statement, a failed check leaves the goal open, a pass closes it, the last goal completes the task, a path outside the run directory is refused | pass |
| `go test -p 1 ./db ./server ./agent ./intercept ./verify` with PostgreSQL 16 | pass |
| Live API on a throwaway instance: create a `math-lean` task; unknown domain; pentest goal gate still applies to pentest tasks | created / 400 with the list of domains / 400 as before |
| Goal decomposition by `qwen3:4b` on this machine's CPU | failed after 14 minutes: the model wrote the correct `set_goals` call, including the right Lean statement, as text and never made a tool call |

`scripts/verify.sh` failed on this branch only on four tests that list the expected
migrations; they were updated. The full script then passed on the M6 branch, which contains
this one (see M6).

### Findings

- The check stops mistakes, not deception. The goal statement is elaborated after the
  submission in the same file, so notation, instances or macros declared by the submission can
  change what the statement means. Hardening (checking the compiled proof in a separate
  process) is left for when reviewer and human checks exist (M3).
- A goal added by a human through the task page has no Lean statement, so it closes through
  `prove_goal` on an observed fact, like a `general` goal.
- One of the M1 tests left a rule switched on in the test database and failed on a second run
  against the same database. It now restores the rule.
- `tool.Result.Extra` lets a tool inject a message after its result. That is a better channel
  for delivering unread board posts (M4) than wrapping tool results.
- The task archive tables do not carry `domain`: a research task restored from an archive
  would come back as `pentest`. To fix before archives are used for research tasks.

## M6: Claude Code and Codex in every role

Branch: `m6-cli-agents` (on top of M2). Started 2026-11-28.

### Done

- **Profile formats** `claude-cli` and `codex-cli` (migration `0017_cli_agent_profiles.sql`),
  selectable in the LLM profile form. No API key and no base URL are needed. Model `default`
  leaves the choice of model to the CLI. Which role runs on which CLI is decided the same way
  as for any model: the task's profile, or a profile bound to the planner, worker or goals
  agent.
- **Harness MCP server** (`mcpserve/`): Streamable HTTP with JSON responses on a loopback
  port. Each run registers its own tool list and gets a random bearer token, revoked when the
  run ends. The tools served are the run's own in-process tool values, so a CLI planner's
  `add_intent` or a CLI worker's `submit_lean_proof` changes the same state a native agent's
  would, and each call passes the run's hooks (command rules, target gate) first.
- **Runner** (`agent/clirun.go`): starts `claude -p --output-format stream-json` or
  `codex exec --json` in the run's working directory, with the role prompt, and turns the
  CLI's event stream into the same activity records a native run produces (thinking, text,
  tool calls and results, token usage). The CLI uses its own shell and file tools; Tenor's
  copies of those are not served.
- The planner, the worker and the goal decomposer switch to the runner when the profile they
  resolve to is a CLI profile. The goal decomposer runs with the CLI's shell and file writes
  off.
- **Identity.** A CLI process starts as the executor, like every agent process. When a login
  directory is mounted it runs as that directory's owner instead (keeping the executor group
  for its run directory), with a home of its own, so it can read the login and write refreshed
  tokens back while no other agent process can read it.
- **Image**: Claude Code 2.1.328 and Codex 0.172.0, pinned. `docker-compose.yml` mounts
  `cli-login/claude` and `cli-login/codex`; `cli-login/README.md` explains the one-time login
  and the alternatives (your own `~/.claude` / `~/.codex`, an API key, or a Claude
  subscription token from `claude setup-token`).
- A CLI profile also works where the harness needs a plain completion (connection test,
  summaries): it answers with one tool-less CLI session.

### Test results (2026-11-28)

| Check | Result |
|---|---|
| `go test ./mcpserve`: protocol, missing / wrong / revoked token, one run cannot call another run's tools, a tool call of an ended run gets a cancelled context, loopback-only listener | pass |
| `go test ./agent` runner tests with fake `claude` and `codex` executables: both event streams, arguments and prompt delivery, MCP configuration, error reports, stop on cancel and on time budget (including the CLI's own child process), hooks can refuse or rewrite a harness call | pass |
| Real Codex 0.172.0 on the host against the real MCP server (`TENOR_CLI_E2E=codex go test ./agent -run TestCLIEndToEnd`) | pass in 8 s: Codex used its own shell in the working directory and called a harness tool |
| Connection test of a `codex-cli` profile inside the container, using the mounted login | reply "OK" in 2.9 s |
| **Task in the container, Codex as goal decomposer, planner and worker**: "Prove `theorem t (a b : Nat) : a + b = b + a`" in domain `math-lean` | done in 65 s. Goal written with statement `∀ a b : Nat, a + b = b + a`; planner issued one intent; worker wrote the file and called `submit_lean_proof`; the harness check passed with no axioms and closed the goal; the task completed. About 340k input tokens (307k of them cached), 1k output |
| **Harder task, same setup, after the fixes below**: irrationality of the square root of 2 from first principles, with two Mathlib lemmas forbidden | done in 86 s. Goal statement `∀ p q : Nat, 0 < p → 0 < q → p * p ≠ 2 * q * q`; the task's own restriction was recorded as a constraint; the worker wrote a 33-line descent proof with Codex's own shell, fixed one Lean error, and `submit_lean_proof` passed with the three standard axioms. About 335k input tokens (308k cached), 1.5k output |
| Pausing a task while Codex was working | the Codex process was gone within 2 s |
| Claude Code, by the owner on the main stack: login in `cli-login/claude`, profile of format "Claude Code (CLI agent)", connection test | worked (owner's report, 2026-11-28). The build session itself was not permitted to start a nested Claude Code, so a full task with Claude Code in a role has not been observed by it; the runner is otherwise tested against a fake executable replaying the documented event format |

`scripts/verify.sh` with PostgreSQL 16 passed on this branch. Three small fixes landed while it
ran; `gofmt`, `go vet ./...` and the server and agent test packages were rerun after them and
pass.

Bugs the real runs found, all fixed:

- The goal decomposer was told "do not run shell commands or change files" as part of its
  prompt. Codex recorded that as two constraints of the task, which then blocked the worker.
  The note is now worded as a property of the role, with an instruction never to record it.
- The server puts a `bash` wrapper first on `PATH` that switches to the executor identity. A
  CLI process already runs under its final identity, so its shell failed with "cannot switch to
  uid 10001: the process is not root". The wrapper directory is now removed from a CLI
  process's `PATH`.
- Tenor's interactive shell tools (`shell_open` and friends) were served to the CLI and cannot
  work there. They are no longer served.

### Sign-off

The owner logged in with both CLIs through `cli-login/`, reported that both work, and approved
on 2026-11-28. M2 and M6 merged into `main`.

### Not built from the plan

- Session resume (`0020_cli_sessions.sql`). Every CLI run is a fresh session. The planner's
  prompt carries the whole situation each round, and a re-run worker starts from its intent
  again; it does not see its previous session.
- The main agent (the chat panel on a task) on a CLI profile falls back to the tool-less
  completion, so it cannot use tools there. Use a model profile for the main agent.

### Limits to know

- The CLI's own shell commands do not pass Tenor's command rules or approval gates. They are
  contained by the container and the unprivileged identity only.
- Token budgets (off by default) do not count CLI runs yet. The task's token totals do.
- A run that hits its time budget is killed; whatever it had not recorded through the harness
  tools is lost. Native runs get a wrap-up turn; CLI runs do not.

## M3: general goal checks

Branch: `m3-goal-checks`. Started 2026-11-28.

### Done

- **Checks on goals** (migration `0018_goal_checks.sql`, `db/goal_checks.go`). A goal of a
  research task carries checks and closes only when every required one has passed for the same
  piece of evidence. Kinds: `formal_lean` (M2), `command`, `reviewer`, `human`.
- **Which checks a goal gets.** The goal decomposer can name them in `set_goals`. A goal with a
  Lean statement gets the Lean check. A goal with none named gets a reviewer. A task created
  with "Require my approval" gets a human check on every goal.
- **Submitting.** `prove_goal(goal_id, evidence_id, reason, command?)` no longer closes a
  research goal that has checks: it binds the checks to the evidence and starts them. Research
  workers have `prove_goal` now, since the worker that produced a result knows how to reproduce
  it. The evidence must still be an observed fact tied to recorded output.
- **Running** (`server/checks.go`), in this order, stopping at the first failure:
  - `command`: the harness copies the directory the evidence was produced in, runs the command
    there as the unprivileged executor, and passes it on exit code 0 (and, if the goal names
    one, an expected text in the output). The command comes from the goal, or from the
    submitter if the goal left it open.
  - `reviewer`: a reviewer agent gets the goal, the evidence and the same clean copy, with a
    shell and read access to the team's records, and must call `review_verdict`. No verdict
    counts as a fail. It runs on the task's profile unless a profile is bound to the
    `reviewer` agent, and it works with a CLI profile.
  - `human`: waits for the owner. The task overview shows each goal's checks with their status
    and reason, and Approve / Reject buttons; a rejection needs a note.
- **Outcome.** All passed: the goal is marked met, and with no goal left open the task
  completes. A failure: the goal stays open and the planner is woken with the reason. A new
  submission starts every check again for the new evidence.
- While every open goal is waiting on its checks and no work is queued, the planner is not
  woken, so a task waiting for approval costs nothing.
- Checks interrupted by a pause or a restart go back to pending and run again when the task's
  planner loop next wakes.

### Test results (2026-11-28)

| Check | Result |
|---|---|
| `go test ./agent` with PostgreSQL: default checks per domain, unknown kind refused, `prove_goal` submits and leaves the goal open, a command check without a command is refused, resubmission while a check runs is refused, an inferred fact is still refused, a goal closes only when every check passed, a decision is taken once, a new submission restarts the checks, a Lean goal with approval waits for the owner | pass |
| `scripts/verify.sh` with PostgreSQL 16 on the final tree | passed |
| **Live task on a throwaway instance, Codex in every role including reviewer**, domain `general`, "Require my approval" on: decode a Caesar-ciphered sentence and deliver `decode.py` that finds the shift itself | The goal decomposer attached a command check (`python3 decode.py`), a reviewer check with instructions, and the approval check. The worker wrote the script and recorded the result; the planner submitted it. The harness re-ran the command in a clean copy (exit 0, shift 3, correct plaintext), the reviewer read the script, re-ran it, re-encrypted the plaintext independently and passed it, and the task stopped to wait for approval, 97 s after creation |
| Decision API: rejection without a note / deciding a non-approval check | refused with 400 each |
| **Rejection** with a note asking for a round-trip line in the output | the planner was woken with the note, issued a fix, the new result was submitted, and command and reviewer checks ran again on the new evidence and passed, 2 minutes after the rejection |
| **Approval** | goal met, task done within 5 s |
| Planner rounds while waiting for approval | none (6 rounds before the approval, 6 after) |

Whole task: about 1.13M input tokens (990k cached) and 6k output.

### Differences from the plan

- No `checking` goal state: a goal stays `open` while its checks run, and the checks carry the
  progress. That avoided changing the node-state constraint and every query that reads it.
- No `goal_check_runs` history table: each check keeps its latest result, and the activity log
  has a line per run.
- The reviewer is not prevented from being the same model as the author. Bind a different
  profile to the `reviewer` agent to get an independent one (there is no UI row for that agent
  until M5; it follows the task's profile until then).
