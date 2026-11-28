package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	actool "github.com/Autumn-27/norma/tool"

	"github.com/mkornfeld/tenor/db"
	"github.com/mkornfeld/tenor/verify"
)

// stubLean is a LeanProofChecker with fixed answers.
type stubLean struct {
	badStatement string // a statement containing this is rejected
	result       verify.LeanResult
	gotSource    string
	gotTheorem   string
	gotStatement string
}

func (s *stubLean) CheckStatement(_ context.Context, st string) (string, error) {
	if s.badStatement != "" && strings.Contains(st, s.badStatement) {
		return "Lean rejects the statement", nil
	}
	return "", nil
}

func (s *stubLean) CheckProof(_ context.Context, src, thm, st string) (verify.LeanResult, error) {
	s.gotSource, s.gotTheorem, s.gotStatement = src, thm, st
	return s.result, nil
}

func researchStore(t *testing.T, domain string) *db.ExplorationStore {
	t.Helper()
	d := testDB(t)
	t.Cleanup(func() { _ = d.Close() })
	task, err := d.CreateTaskWithOptions("research tools", "prove a small theorem", db.TaskCreateOptions{Domain: domain})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	if task.Domain != domain || task.CoverageEnabled || task.TargetGate {
		t.Fatalf("task = domain %q coverage %v gate %v", task.Domain, task.CoverageEnabled, task.TargetGate)
	}
	return d.Exploration(task.ExplorationID)
}

func toolNames(tools []actool.CoreTool) map[string]bool {
	out := map[string]bool{}
	for _, t := range tools {
		out[t.Name()] = true
	}
	return out
}

func TestTaskDomainIsStoredAndValidated(t *testing.T) {
	s := researchStore(t, db.DomainMathLean)
	if got := s.Domain(); got != db.DomainMathLean {
		t.Fatalf("Domain() = %q", got)
	}
	d := testDB(t)
	defer d.Close()
	if _, err := d.CreateTaskWithOptions("x", "y", db.TaskCreateOptions{Domain: "astrology"}); err == nil {
		t.Fatal("an unknown domain was accepted")
	}
	plain, err := d.CreateTaskWithOptions("x", "y", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(plain.ID)
	if plain.Domain != db.DomainPentest || !plain.CoverageEnabled {
		t.Fatalf("default task = domain %q coverage %v", plain.Domain, plain.CoverageEnabled)
	}
}

func TestResearchToolSets(t *testing.T) {
	pentest := NewToolSet(nil, "w")
	if n := toolNames(pentest.WorkerToolsFor()); !n["insert_assets"] || n[submitLeanProofName] {
		t.Fatalf("pentest worker tools changed: %v", n)
	}
	for _, domain := range []string{db.DomainMathLean, db.DomainGeneral} {
		ts := NewToolSet(nil, "w")
		ts.SetDomain(domain)
		worker, planner := toolNames(ts.WorkerToolsFor()), toolNames(ts.PlannerToolsFor())
		for _, gone := range []string{"insert_assets", "list_assets", "report_finding", "ingest_bbot", "save_task_credential", "add_task_scope", "list_companies"} {
			if worker[gone] || planner[gone] {
				t.Errorf("%s: pentest tool %s is still offered", domain, gone)
			}
		}
		for _, want := range []string{"record_fact", "list_facts", "list_goals", "node_detail"} {
			if !worker[want] {
				t.Errorf("%s: worker lacks %s", domain, want)
			}
		}
		for _, want := range []string{"add_intent", "prove_goal", "list_goals", "graph_overview"} {
			if !planner[want] {
				t.Errorf("%s: planner lacks %s", domain, want)
			}
		}
		if lean := domain == db.DomainMathLean; worker[submitLeanProofName] != lean || planner[submitLeanProofName] != lean {
			t.Errorf("%s: submit_lean_proof offered = %v/%v", domain, worker[submitLeanProofName], planner[submitLeanProofName])
		}
	}
}

func TestMathLeanGoalsNeedAStatement(t *testing.T) {
	s := researchStore(t, db.DomainMathLean)
	SetLeanChecker(&stubLean{badStatement: "nonsense"})
	t.Cleanup(func() { SetLeanChecker(nil) })
	ts := NewToolSet(s, "goals")

	res := callGuardTool(t, ts.setGoals(), `{"text":"addition commutes"}`)
	if !res.IsError || !strings.Contains(resultText(res), "lean_statement is required") {
		t.Fatalf("goal without a statement: %+v", res)
	}
	res = callGuardTool(t, ts.setGoals(), `{"text":"addition commutes","lean_statement":"nonsense"}`)
	if !res.IsError || !strings.Contains(resultText(res), "not accepted") {
		t.Fatalf("goal with a rejected statement: %+v", res)
	}
	res = callGuardTool(t, ts.setGoals(), `{"goals":[{"text":"addition commutes","lean_statement":"∀ a b : Nat, a + b = b + a"}]}`)
	if res.IsError {
		t.Fatalf("good goal refused: %s", resultText(res))
	}
	goals, _ := s.ListByKind(db.KindGoal, 10)
	if len(goals) != 1 || goalLeanStatement(goals[0]) != "∀ a b : Nat, a + b = b + a" {
		t.Fatalf("goals = %+v", goals)
	}
}

func TestSubmitLeanProofClosesTheGoalOnlyWhenTheCheckPasses(t *testing.T) {
	s := researchStore(t, db.DomainMathLean)
	stub := &stubLean{}
	SetLeanChecker(stub)
	t.Cleanup(func() { SetLeanChecker(nil) })

	base := t.TempDir()
	run := filepath.Join(base, "tasks", "1", "i1")
	if err := os.MkdirAll(run, 0o755); err != nil {
		t.Fatal(err)
	}
	const src = "import Mathlib\ntheorem t (a b : Nat) : a + b = b + a := Nat.add_comm a b\n"
	if err := os.WriteFile(filepath.Join(run, "Proof.lean"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	ts := NewToolSet(s, "worker-1")
	ts.SetWorkBase(base)
	ts.runDir = run
	goal1, err := ts.addOneGoal(context.Background(), goalItem{Text: "addition commutes", LeanStatement: "∀ a b : Nat, a + b = b + a"})
	if err != nil {
		t.Fatal(err)
	}
	goal2, err := ts.addOneGoal(context.Background(), goalItem{Text: "zero is a left identity", LeanStatement: "∀ a : Nat, 0 + a = a"})
	if err != nil {
		t.Fatal(err)
	}
	submit := func(goal int64, path string) map[string]any {
		t.Helper()
		in, _ := json.Marshal(map[string]any{"goal_id": goal, "path": path, "theorem": "t"})
		res := callGuardTool(t, ts.submitLeanProof(), string(in))
		if res.IsError {
			return map[string]any{"error": resultText(res)}
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(resultText(res)), &out); err != nil {
			t.Fatalf("result is not JSON: %s", resultText(res))
		}
		return out
	}

	// The planner cannot close a Lean goal by judgment.
	fact := addGuardNode(t, s, db.KindFact, map[string]any{"summary": "I proved it", "confidence": "observed", "source": "tool_output"}, "confirmed")
	in, _ := json.Marshal(map[string]any{"goal_id": goal1, "evidence_id": fact, "reason": "trust me"})
	if res := callGuardTool(t, ts.proveGoal(), string(in)); !res.IsError || !strings.Contains(resultText(res), submitLeanProofName) {
		t.Fatalf("prove_goal on a Lean goal: %+v", res)
	}

	// A failing check records nothing and leaves the goal open.
	stub.result = verify.LeanResult{Passed: false, Reason: "the proof depends on sorryAx", Axioms: []string{"sorryAx"}}
	out := submit(goal1, "Proof.lean")
	if out["passed"] != false || out["reason"] != "the proof depends on sorryAx" || out["fact_id"] != nil {
		t.Fatalf("failed check: %v", out)
	}
	if st := nodeState(t, s, goal1); st != "open" {
		t.Fatalf("goal state after a failed check = %q", st)
	}
	if stub.gotSource != src || stub.gotTheorem != "t" || stub.gotStatement != "∀ a b : Nat, a + b = b + a" {
		t.Fatalf("checker got source %q theorem %q statement %q", stub.gotSource, stub.gotTheorem, stub.gotStatement)
	}

	// A path outside the run directory is refused before any check.
	if out := submit(goal1, "/etc/passwd"); out["error"] == nil {
		t.Fatalf("path outside the run directory accepted: %v", out)
	}

	// A passing check records the proof and closes that goal only.
	stub.result = verify.LeanResult{Passed: true, Axioms: []string{"propext"}, SHA256: "abc"}
	out = submit(goal1, "Proof.lean")
	if out["passed"] != true || out["goal_met"] != true || out["all_goals_met"] != nil {
		t.Fatalf("passed check: %v", out)
	}
	if nodeState(t, s, goal1) != "met" || nodeState(t, s, goal2) != "open" || ts.GoalMet {
		t.Fatalf("states: goal1 %q goal2 %q GoalMet %v", nodeState(t, s, goal1), nodeState(t, s, goal2), ts.GoalMet)
	}
	proof, err := s.GetNode(int64(out["fact_id"].(float64)))
	if err != nil || proof == nil {
		t.Fatalf("proof fact: %v", err)
	}
	var p map[string]any
	_ = json.Unmarshal(proof.Payload, &p)
	if p["lean_source"] != src || p["provenance"] != factProvenanceHarness || proof.Origin != "harness" {
		t.Fatalf("proof fact payload = %v origin %q", p, proof.Origin)
	}
	if out := submit(goal1, "Proof.lean"); out["error"] == nil {
		t.Fatalf("resubmitting a met goal: %v", out)
	}

	// The last goal closing completes the task.
	out = submit(goal2, "Proof.lean")
	if out["all_goals_met"] != true || !ts.GoalMet {
		t.Fatalf("last goal: %v GoalMet %v", out, ts.GoalMet)
	}
	if open, err := s.HasOpenGoal(); err != nil || open {
		t.Fatalf("HasOpenGoal = %v, %v", open, err)
	}
}

func TestSubmitLeanProofWithoutAChecker(t *testing.T) {
	s := researchStore(t, db.DomainMathLean)
	SetLeanChecker(nil)
	ts := NewToolSet(s, "worker-1")
	res := callGuardTool(t, ts.submitLeanProof(), `{"goal_id":1,"path":"a.lean","theorem":"t"}`)
	if !res.IsError || !strings.Contains(resultText(res), "not available") {
		t.Fatalf("%+v", res)
	}
}

func TestResearchPromptsRender(t *testing.T) {
	for _, domain := range []string{db.DomainMathLean, db.DomainGeneral} {
		for name, body := range map[string]string{
			"planner": researchPlannerSystem(domain, "prove X", "/data"),
			"worker":  researchWorkerSystem(domain, "/data"),
			"goals":   researchGoalsSystem(domain, "/data"),
		} {
			if strings.Contains(body, "{{") || strings.Contains(body, "<no value>") {
				t.Errorf("%s/%s: template did not render", domain, name)
			}
			for _, word := range []string{"penetration", "pentest", "vulnerab", "exploit", "attack"} {
				if strings.Contains(strings.ToLower(body), word) {
					t.Errorf("%s/%s: research prompt mentions %q", domain, name, word)
				}
			}
		}
	}
	if !strings.Contains(researchWorkerSystem(db.DomainMathLean, "/d"), submitLeanProofName) ||
		strings.Contains(researchWorkerSystem(db.DomainGeneral, "/d"), submitLeanProofName) {
		t.Error("submit_lean_proof must be described to math-lean workers only")
	}
	if !strings.Contains(researchPlannerSystem(db.DomainMathLean, "prove X", "/d"), "prove X") {
		t.Error("planner prompt lost the goal")
	}
}

func resultText(r actool.Result) string {
	var b strings.Builder
	for _, c := range r.Content {
		b.WriteString(c.Text)
	}
	return b.String()
}
