package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mkornfeld/tenor/db"
	"github.com/mkornfeld/tenor/verify"
)

func researchStoreOpts(t *testing.T, opts db.TaskCreateOptions) *db.ExplorationStore {
	t.Helper()
	d := testDB(t)
	t.Cleanup(func() { _ = d.Close() })
	task, err := d.CreateTaskWithOptions("goal checks", "exercise goal checks", opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	return d.Exploration(task.ExplorationID)
}

func checkKinds(t *testing.T, s *db.ExplorationStore, goal int64) string {
	t.Helper()
	cs, err := s.GoalChecks(goal)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range cs {
		out = append(out, c.Kind+":"+c.Status)
	}
	return strings.Join(out, ",")
}

// captureHost records which goals were handed to the check runner.
func captureHost(t *testing.T) *[]int64 {
	t.Helper()
	var got []int64
	SetGoalCheckHost(func(_, goalID int64) { got = append(got, goalID) })
	t.Cleanup(func() { SetGoalCheckHost(nil) })
	return &got
}

func observedFact(t *testing.T, s *db.ExplorationStore) int64 {
	t.Helper()
	return addGuardNode(t, s, db.KindFact, map[string]any{"summary": "decoded the text", "confidence": "observed", "source": "tool_output", "provenance": factProvenanceRecorded}, "confirmed")
}

func TestGoalsGetTheirDefaultChecks(t *testing.T) {
	ctx := context.Background()
	general := NewToolSet(researchStoreOpts(t, db.TaskCreateOptions{Domain: db.DomainGeneral}), "goals")
	g1, err := general.addOneGoal(ctx, goalItem{Text: "decode the message"})
	if err != nil {
		t.Fatal(err)
	}
	if got := checkKinds(t, general.ts, g1); got != "reviewer:pending" {
		t.Fatalf("general goal with no checks named: %s", got)
	}
	g2, err := general.addOneGoal(ctx, goalItem{Text: "compute the value", Checks: []goalCheckItem{{Kind: "command", Cmd: "python3 verify.py", Expect: "OK"}, {Kind: "human"}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := checkKinds(t, general.ts, g2); got != "command:pending,human:pending" {
		t.Fatalf("named checks: %s", got)
	}
	if _, err := general.addOneGoal(ctx, goalItem{Text: "x", Checks: []goalCheckItem{{Kind: "vibes"}}}); err == nil {
		t.Fatal("an unknown check kind was accepted")
	}

	approval := NewToolSet(researchStoreOpts(t, db.TaskCreateOptions{Domain: db.DomainGeneral, RequireApproval: true}), "goals")
	g3, _ := approval.addOneGoal(ctx, goalItem{Text: "answer the question"})
	if got := checkKinds(t, approval.ts, g3); got != "reviewer:pending,human:pending" {
		t.Fatalf("task that requires approval: %s", got)
	}

	lean := NewToolSet(researchStoreOpts(t, db.TaskCreateOptions{Domain: db.DomainMathLean}), "goals")
	g4, _ := lean.addOneGoal(ctx, goalItem{Text: "t", LeanStatement: "True"})
	if got := checkKinds(t, lean.ts, g4); got != "formal_lean:pending" {
		t.Fatalf("math-lean goal: %s", got)
	}

	pentest := NewToolSet(guardTaskStore(t), "goals")
	g5, _ := pentest.addOneGoal(ctx, goalItem{Text: "get admin"})
	if got := checkKinds(t, pentest.ts, g5); got != "" {
		t.Fatalf("pentest goal got checks: %s", got)
	}
}

func TestProveGoalSubmitsForChecks(t *testing.T) {
	s := researchStoreOpts(t, db.TaskCreateOptions{Domain: db.DomainGeneral})
	started := captureHost(t)
	ts := NewToolSet(s, "worker-1")
	goal, err := ts.addOneGoal(context.Background(), goalItem{Text: "compute it", Checks: []goalCheckItem{{Kind: "command"}, {Kind: "reviewer"}}})
	if err != nil {
		t.Fatal(err)
	}
	fact := observedFact(t, s)
	call := func(extra string) string {
		t.Helper()
		res := callGuardTool(t, ts.proveGoal(), `{"goal_id":`+itoa(goal)+`,"evidence_id":`+itoa(fact)+`,"reason":"it is computed"`+extra+`}`)
		return resultText(res)
	}
	if out := call(""); !strings.Contains(out, "pass `command`") || len(*started) != 0 {
		t.Fatalf("command check without a command: %q, started %v", out, *started)
	}
	out := call(`,"command":"python3 verify.py"`)
	if !strings.Contains(out, "submitted for checking") || len(*started) != 1 || (*started)[0] != goal {
		t.Fatalf("submission: %q, started %v", out, *started)
	}
	if st := nodeState(t, s, goal); st != "open" || ts.GoalMet {
		t.Fatalf("a submitted goal must stay open: state %q GoalMet %v", st, ts.GoalMet)
	}
	checks, _ := s.GoalChecks(goal)
	var spec db.CommandSpec
	_ = json.Unmarshal(checks[0].Spec, &spec)
	if spec.Cmd != "python3 verify.py" || checks[0].EvidenceID != fact || checks[1].EvidenceID != fact {
		t.Fatalf("checks after submission: %+v", checks)
	}
	// While a check runs, a second submission is refused.
	if won, _ := s.SetGoalCheckStatus(checks[0].ID, []string{db.CheckPending}, db.CheckRunning, "", ""); !won {
		t.Fatal("could not mark the check running")
	}
	if out := call(""); !strings.Contains(out, "being checked right now") {
		t.Fatalf("resubmission while running: %q", out)
	}
	// An inferred fact is still refused before any check starts.
	weak := addGuardNode(t, s, db.KindFact, map[string]any{"summary": "probably", "confidence": "inferred"}, "confirmed")
	res := callGuardTool(t, ts.proveGoal(), `{"goal_id":`+itoa(goal)+`,"evidence_id":`+itoa(weak)+`,"reason":"x"}`)
	if !res.IsError || !strings.Contains(resultText(res), "observed") {
		t.Fatalf("inferred fact: %q", resultText(res))
	}
}

func TestGoalClosesOnlyWhenEveryCheckPassed(t *testing.T) {
	s := researchStoreOpts(t, db.TaskCreateOptions{Domain: db.DomainGeneral, RequireApproval: true})
	captureHost(t)
	ts := NewToolSet(s, "worker-1")
	goal, _ := ts.addOneGoal(context.Background(), goalItem{Text: "answer"})
	fact := observedFact(t, s)
	callGuardTool(t, ts.proveGoal(), `{"goal_id":`+itoa(goal)+`,"evidence_id":`+itoa(fact)+`,"reason":"r"}`)
	checks, _ := s.GoalChecks(goal)
	reviewer, human := checks[0], checks[1]

	if waiting, _ := s.AllOpenGoalsAwaitChecks(); !waiting {
		t.Fatal("a submitted goal with pending checks should count as awaiting checks")
	}
	if ids, _ := s.GoalsToCheck(); len(ids) != 1 || ids[0] != goal {
		t.Fatalf("GoalsToCheck = %v", ids)
	}
	_, _ = s.SetGoalCheckStatus(reviewer.ID, []string{db.CheckPending}, db.CheckPassed, "checked", "reviewer")
	if met, _ := s.CloseGoalIfChecksPassed(goal); met || nodeState(t, s, goal) != "open" {
		t.Fatal("the goal closed before the owner approved")
	}
	// A decision is taken once: a second writer does not overwrite it.
	if won, _ := s.SetGoalCheckStatus(human.ID, []string{db.CheckPending}, db.CheckFailed, "rejected: wrong units", "human"); !won {
		t.Fatal("could not record the rejection")
	}
	if won, _ := s.SetGoalCheckStatus(human.ID, []string{db.CheckPending}, db.CheckPassed, "approved", "human"); won {
		t.Fatal("a decided check was decided again")
	}
	if waiting, _ := s.AllOpenGoalsAwaitChecks(); waiting {
		t.Fatal("a goal with a failed check is not awaiting checks: the planner must act")
	}
	if ids, _ := s.GoalsToCheck(); len(ids) != 0 {
		t.Fatalf("GoalsToCheck after a failure = %v", ids)
	}

	// A new submission with new evidence starts every check again.
	fact2 := observedFact(t, s)
	callGuardTool(t, ts.proveGoal(), `{"goal_id":`+itoa(goal)+`,"evidence_id":`+itoa(fact2)+`,"reason":"fixed"}`)
	if got := checkKinds(t, s, goal); got != "reviewer:pending,human:pending" {
		t.Fatalf("after resubmission: %s", got)
	}
	checks, _ = s.GoalChecks(goal)
	for _, c := range checks {
		_, _ = s.SetGoalCheckStatus(c.ID, []string{db.CheckPending}, db.CheckPassed, "ok", "test")
	}
	if met, err := s.CloseGoalIfChecksPassed(goal); err != nil || !met || nodeState(t, s, goal) != "met" {
		t.Fatalf("goal did not close after every check passed: met %v err %v", met, err)
	}
}

func TestLeanGoalWithApprovalWaitsForTheOwner(t *testing.T) {
	s := researchStoreOpts(t, db.TaskCreateOptions{Domain: db.DomainMathLean, RequireApproval: true})
	started := captureHost(t)
	SetLeanChecker(&stubLean{result: verify.LeanResult{Passed: true, Axioms: []string{}}})
	t.Cleanup(func() { SetLeanChecker(nil) })
	base := t.TempDir()
	run := filepath.Join(base, "tasks", "1", "i1")
	_ = os.MkdirAll(run, 0o755)
	_ = os.WriteFile(filepath.Join(run, "P.lean"), []byte("import Mathlib\ntheorem t : True := trivial\n"), 0o644)
	ts := NewToolSet(s, "worker-1")
	ts.SetWorkBase(base)
	ts.runDir = run
	goal, err := ts.addOneGoal(context.Background(), goalItem{Text: "t", LeanStatement: "True"})
	if err != nil {
		t.Fatal(err)
	}
	res := callGuardTool(t, ts.submitLeanProof(), `{"goal_id":`+itoa(goal)+`,"path":"P.lean","theorem":"t"}`)
	var out map[string]any
	_ = json.Unmarshal([]byte(resultText(res)), &out)
	if out["passed"] != true || out["goal_met"] != false || nodeState(t, s, goal) != "open" || ts.GoalMet {
		t.Fatalf("lean passed but approval is outstanding: %v state %q", out, nodeState(t, s, goal))
	}
	if got := checkKinds(t, s, goal); got != "formal_lean:passed,human:pending" || len(*started) != 1 {
		t.Fatalf("checks %s, runner started %v", got, *started)
	}
	checks, _ := s.GoalChecks(goal)
	_, _ = s.SetGoalCheckStatus(checks[1].ID, []string{db.CheckPending}, db.CheckPassed, "approved", "human")
	if met, _ := s.CloseGoalIfChecksPassed(goal); !met {
		t.Fatal("goal did not close after the approval")
	}
}

func TestListGoalsShowsChecks(t *testing.T) {
	s := researchStoreOpts(t, db.TaskCreateOptions{Domain: db.DomainGeneral})
	ts := NewToolSet(s, "planner")
	_, _ = ts.addOneGoal(context.Background(), goalItem{Text: "compute", Checks: []goalCheckItem{{Kind: "command", Cmd: "make test"}}})
	out := resultText(callGuardTool(t, ts.listGoals(), `{}`))
	for _, want := range []string{`"checks"`, `"kind":"command"`, `"status":"pending"`, `"cmd":"make test"`} {
		if !strings.Contains(out, want) {
			t.Errorf("list_goals lacks %s: %s", want, out)
		}
	}
}

func itoa(n int64) string { return jsonInt(n) }

func jsonInt(n int64) string { b, _ := json.Marshal(n); return string(b) }
