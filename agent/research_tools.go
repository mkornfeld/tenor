package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"

	acperm "github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"

	"github.com/mkornfeld/tenor/db"
	"github.com/mkornfeld/tenor/verify"
)

// Research tool sets and the harness-run Lean check.
//
// A research task (any domain but the inherited pentest one) gets the graph,
// intent, fact and goal tools without the asset, scope, scanner, credential and
// finding tools. In the math-lean domain a goal carries a Lean statement and
// closes only through submit_lean_proof, which has the harness check the proof.

// LeanProofChecker is what the tools need from verify.LeanChecker.
type LeanProofChecker interface {
	CheckStatement(ctx context.Context, statement string) (problem string, err error)
	CheckProof(ctx context.Context, source, theorem, statement string) (verify.LeanResult, error)
}

var (
	leanCheckerMu sync.RWMutex
	leanChecker   LeanProofChecker
)

// SetLeanChecker installs (or, with nil, removes) the Lean checker the research
// tools use. The server wires it to a checker that runs Lean as the executor.
func SetLeanChecker(c LeanProofChecker) {
	leanCheckerMu.Lock()
	leanChecker = c
	leanCheckerMu.Unlock()
}

func currentLeanChecker() LeanProofChecker {
	leanCheckerMu.RLock()
	defer leanCheckerMu.RUnlock()
	return leanChecker
}

// domain is the task's domain, read once per ToolSet.
func (t *ToolSet) domain() string {
	t.domainOnce.Do(func() {
		t.domainKey = db.DomainPentest
		if t.ts != nil {
			t.domainKey = t.ts.Domain()
		}
	})
	return t.domainKey
}

// SetDomain fixes the domain without a database read (tests).
func (t *ToolSet) SetDomain(d string) {
	t.domainOnce.Do(func() {})
	t.domainKey = db.NormalizeTaskDomain(d)
}

func (t *ToolSet) research() bool { return db.IsResearchDomain(t.domain()) }
func (t *ToolSet) mathLean() bool { return t.domain() == db.DomainMathLean }

// PlannerToolsFor returns the planner's tool set for the task's domain.
func (t *ToolSet) PlannerToolsFor() []actool.CoreTool {
	if !t.research() {
		return t.DropCoverageTools(t.PlannerTools())
	}
	tools := []actool.CoreTool{
		t.graphOverview(), t.listFacts(), t.nodeDetail(), t.expandDigest(),
		t.getWorkerOutput(), t.getWorkerTrace(), t.searchAllWorkerTraces(),
		t.listGoals(), t.addIntent(), t.proveGoal(), t.goalMet(),
		t.killWorkTool(), t.steerWorkTool(),
	}
	if t.mathLean() {
		tools = append(tools, t.submitLeanProof())
	}
	return tools
}

// WorkerToolsFor returns the worker's tool set for the task's domain.
func (t *ToolSet) WorkerToolsFor() []actool.CoreTool {
	if !t.research() {
		return t.DropCoverageTools(t.WorkerTools())
	}
	tools := []actool.CoreTool{
		t.recordFact(), t.listFacts(), t.listGoals(),
		t.searchAllWorkerTraces(), t.getWorkerTrace(), t.nodeDetail(),
	}
	if t.mathLean() {
		tools = append(tools, t.submitLeanProof())
	} else {
		// The worker that produced a result submits it: it knows the command that
		// reproduces it.
		tools = append(tools, t.proveGoal())
	}
	return tools
}

// goalLeanStatement returns the Lean statement stored on a goal node, or "".
func goalLeanStatement(n *db.Node) string {
	if n == nil {
		return ""
	}
	var p struct {
		Lean string `json:"lean_statement"`
	}
	_ = json.Unmarshal(n.Payload, &p)
	return strings.TrimSpace(p.Lean)
}

// checkGoalStatement validates a goal's Lean statement when the goal is added.
// Without a configured checker the statement is stored unchecked: the proof
// check still decides later.
func checkGoalStatement(ctx context.Context, statement string) error {
	c := currentLeanChecker()
	if c == nil {
		return nil
	}
	problem, err := c.CheckStatement(ctx, statement)
	if err != nil {
		return nil // the checker could not run; do not block goal creation on it
	}
	if problem != "" {
		return fmt.Errorf("lean_statement is not accepted: %s", problem)
	}
	return nil
}

const submitLeanProofName = "submit_lean_proof"

// submitLeanProof has the harness check a Lean file against a goal's statement
// and, when the check passes, records the proof as a fact and marks the goal met.
func (t *ToolSet) submitLeanProof() actool.CoreTool {
	return actool.Build(actool.Spec{
		Name: submitLeanProofName,
		Description: "Submit a Lean 4 proof of a goal for the harness to check. This is the only way a goal with a Lean statement is closed.\n" +
			"The harness elaborates your file with Mathlib available, then states the goal itself and proves it with your theorem, so the theorem's type must be the goal's lean_statement (binder names and implicit/explicit binders do not matter). " +
			"It fails on any Lean error, on `sorry` anywhere the theorem depends on, on native_decide, and on any axiom beyond propext, Classical.choice and Quot.sound.\n" +
			"Check the file yourself first with `lean-mathlib <file>` in Bash; submit when it compiles without errors.\n" +
			"On success the proof is recorded as a fact and the goal is marked met. On failure nothing is recorded and the reason and Lean's output are returned so you can fix the file and submit again.\n" +
			"Returns: {passed, reason?, axioms, output?, fact_id?, goal_met?, all_goals_met?, seconds}",
		Schema: obj(map[string]any{
			"goal_id": idp("id of the goal node this proof is for (see list_goals)"),
			"path":    str("path of the .lean file, relative to your working directory; it must start with its own imports (for example `import Mathlib`)"),
			"theorem": str("fully qualified name of the theorem in that file that proves the goal, for example add_comm' or MyNamespace.main_theorem"),
			"note":    str("optional: one sentence on the proof idea, stored with the proof"),
		}, "goal_id", "path", "theorem"),
		Permissions: func(context.Context, json.RawMessage, acperm.Context) acperm.Decision { return acperm.Allowed() },
		Run: func(ctx context.Context, in json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
			return t.needExploration(submitLeanProofName, func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
				dir := t.runDir
				if tc != nil && tc.WorkingDir != "" {
					dir = tc.WorkingDir
				}
				return t.runSubmitLeanProof(ctx, in, dir)
			})(ctx, in)
		},
	})
}

func (t *ToolSet) runSubmitLeanProof(ctx context.Context, in json.RawMessage, dir string) (actool.Result, error) {
	var a struct {
		GoalID  json.RawMessage `json:"goal_id"`
		Path    string          `json:"path"`
		Theorem string          `json:"theorem"`
		Note    string          `json:"note"`
	}
	if err := json.Unmarshal(in, &a); err != nil {
		return actool.Errorf("bad input: " + err.Error()), nil
	}
	goalID := pid(a.GoalID)
	a.Path, a.Theorem = strings.TrimSpace(a.Path), strings.TrimSpace(a.Theorem)
	if goalID == 0 || a.Path == "" || a.Theorem == "" {
		return actool.Errorf("goal_id, path and theorem are required"), nil
	}
	checker := currentLeanChecker()
	if checker == nil {
		return actool.Errorf("the Lean checker is not available on this server, so no proof can be checked"), nil
	}
	goal, err := t.ts.GetNode(goalID)
	if err != nil || goal == nil || goal.Kind != db.KindGoal {
		return actool.Errorf("goal_id must be a goal node of this task (see list_goals)"), nil
	}
	statement := goalLeanStatement(goal)
	if statement == "" {
		return actool.Errorf(fmt.Sprintf("goal %d has no lean_statement, so there is nothing to check a proof against. It is closed with prove_goal instead.", goalID)), nil
	}
	if goal.State == "met" {
		return actool.Errorf(fmt.Sprintf("goal %d is already met", goalID)), nil
	}
	f, err := openBbotOutput(t.workBase, dir, a.Path)
	if err != nil {
		return actool.Errorf("cannot open " + a.Path + ": " + err.Error()), nil
	}
	raw, err := io.ReadAll(io.LimitReader(f, verify.MaxLeanSourceBytes+1))
	f.Close()
	if err != nil {
		return actool.Errorf("cannot read " + a.Path + ": " + err.Error()), nil
	}
	res, err := checker.CheckProof(ctx, string(raw), a.Theorem, statement)
	if err != nil {
		return actool.Errorf("the Lean check could not be run: " + err.Error() + ". Nothing was recorded; this is a harness problem, not a problem with the proof."), nil
	}
	out := map[string]any{"passed": res.Passed, "axioms": res.Axioms, "seconds": int(res.Seconds + 0.5)}
	if !res.Passed {
		out["reason"] = res.Reason
		out["output"] = res.Output
		out["goal_statement"] = statement
		return jsonResult(out)
	}
	intent := t.runningIntent()
	summary := fmt.Sprintf("Lean proof of goal %d checked by the harness: theorem %s proves the goal's statement", goalID, a.Theorem)
	detail := "Statement: " + statement + "\nAxioms: " + strings.Join(res.Axioms, ", ")
	if len(res.Axioms) == 0 {
		detail = "Statement: " + statement + "\nAxioms: none"
	}
	if n := strings.TrimSpace(a.Note); n != "" {
		detail += "\nProof idea: " + n
	}
	payload := map[string]any{
		"summary": summary, "detail": detail,
		"source": factSourceToolOutput, "confidence": "observed", "provenance": factProvenanceHarness,
		"lean_check": map[string]any{
			"goal_id": goalID, "theorem": a.Theorem, "statement": statement,
			"axioms": res.Axioms, "sha256": res.SHA256, "path": a.Path, "seconds": res.Seconds,
		},
		"lean_source": string(raw),
	}
	factID, err := t.ts.AddNode(db.KindFact, payload, 5, "confirmed", "harness", nil)
	if err != nil {
		return actool.Errorf("the proof passed the check but could not be recorded: " + err.Error()), nil
	}
	if intent > 0 {
		_ = t.ts.Link(intent, db.RelYields, factID)
	}
	t.writes.Facts++
	out["fact_id"] = factID
	// The Lean check has passed. Any other check of the goal (the owner's
	// approval, a reviewer) still has to: the harness runs those now.
	_ = t.ts.PassGoalCheckKind(goalID, db.CheckFormalLean, factID, "Lean accepted the proof; axioms: "+strings.Join(res.Axioms, ", "), "harness")
	if o, err := t.ts.GoalChecksOutcome(goalID); err == nil && o.Total > 0 && !o.AllPassed() {
		_ = t.ts.ResetGoalChecks(goalID, factID)
		startGoalChecks(t.ts.ID(), goalID)
		out["goal_met"] = false
		out["note"] = "The proof passed the Lean check and is recorded. The goal has further checks, which the harness is running now; it closes when they pass."
		if t.notify != nil {
			t.notify()
		}
		return jsonResult(out)
	}
	_ = t.ts.Link(factID, db.RelProves, goalID)
	_ = t.ts.SetNodeState(goalID, "met")
	out["goal_met"] = true
	if t.allGoalsMet() {
		t.GoalMet = true
		t.Reason = fmt.Sprintf("all goals are met (last: goal %d, closed by a harness-checked Lean proof)", goalID)
		out["all_goals_met"] = true
	}
	if t.notify != nil {
		t.notify()
	}
	return jsonResult(out)
}

// allGoalsMet reports whether the task has goals and every one is met.
func (t *ToolSet) allGoalsMet() bool {
	goals, err := t.ts.ListByKind(db.KindGoal, 1000)
	if err != nil || len(goals) == 0 {
		return false
	}
	for _, g := range goals {
		if g.State != "met" {
			return false
		}
	}
	return true
}
