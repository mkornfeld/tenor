package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mkornfeld/tenor/agent"
	"github.com/mkornfeld/tenor/db"
)

// Goal checks, server side. A goal of a research task is submitted with a piece
// of evidence (prove_goal, or a passed Lean check on a goal that has more
// checks). The harness then runs the goal's checks in order and closes the goal
// only when every required one has passed for that evidence:
//
//	command   re-run by the harness in a clean copy of the evidence's directory
//	reviewer  a reviewer agent's verdict
//	human     the owner's approval, through the API
//
// A failed check leaves the goal open and tells the planner why.

const (
	defaultCommandCheckTimeout = 10 * time.Minute
	maxCommandCheckTimeout     = 2 * time.Hour
	reviewerRunTimeout         = 45 * time.Minute
)

// goalChecking holds the goals whose checks are being run by a goroutine, so a
// goal is never checked twice at once.
var goalChecking sync.Map // "<taskID>/<goalID>" -> struct{}

// wireGoalChecks installs the check runner behind prove_goal and
// submit_lean_proof, and returns checks left running by a previous process to
// pending.
func (s *Server) wireGoalChecks() {
	if err := s.m.pg.ResetRunningGoalChecks(); err != nil {
		log.Printf("[checks] could not reset interrupted checks: %v", err)
	}
	agent.SetGoalCheckHost(func(expID, goalID int64) {
		if t := s.taskByExploration(expID); t != nil {
			s.startGoalChecks(t, goalID)
		}
	})
}

func (s *Server) taskByExploration(expID int64) *Task {
	s.m.mu.RLock()
	defer s.m.mu.RUnlock()
	for _, t := range s.m.tasks {
		if t.ExpID == expID {
			return t
		}
	}
	return nil
}

// startGoalChecks runs the goal's pending checks in the background, unless a
// run for this goal is already going.
func (s *Server) startGoalChecks(t *Task, goalID int64) {
	key := t.ID + "/" + strconv.FormatInt(goalID, 10)
	if _, running := goalChecking.LoadOrStore(key, struct{}{}); running {
		return
	}
	go func() {
		defer goalChecking.Delete(key)
		s.runGoalChecks(t, goalID)
	}()
}

// resumeGoalChecks restarts checking for goals that were submitted and whose
// checks are not being run: after a restart, or after a pause cancelled them.
func (s *Server) resumeGoalChecks(t *Task) {
	if !db.IsResearchDomain(t.Domain) {
		return
	}
	ids, err := t.Store.GoalsToCheck()
	if err != nil {
		return
	}
	for _, id := range ids {
		s.startGoalChecks(t, id)
	}
}

// runGoalChecks runs the goal's pending checks in order until one fails, one
// needs the owner, or none is left, then settles the goal.
func (s *Server) runGoalChecks(t *Task, goalID int64) {
	ctx := s.engine.execContextFor(s.ctx, t.ID) // cancelled by pause, delete and shutdown
	for ctx.Err() == nil && !s.engine.IsPaused(t.ID) {
		checks, err := t.Store.GoalChecks(goalID)
		if err != nil {
			log.Printf("[checks] task %s goal %d: %v", t.ID, goalID, err)
			return
		}
		var next *db.GoalCheck
		for i := range checks {
			if checks[i].Status == db.CheckFailed {
				next = nil
				break
			}
			if checks[i].Status == db.CheckPending && next == nil {
				next = &checks[i]
			}
		}
		if next == nil || next.EvidenceID == 0 {
			break
		}
		if next.Kind == db.CheckHuman {
			// Nothing to run: the owner decides through the API. Say so once per
			// submission.
			if next.Detail == "" {
				_, _ = t.Store.SetGoalCheckStatus(next.ID, []string{db.CheckPending}, db.CheckPending, "waiting for the owner's approval", "")
				s.checkActivity(t, fmt.Sprintf("Goal %d passed its other checks and is waiting for your approval", goalID), false)
			}
			break
		}
		if won, _ := t.Store.SetGoalCheckStatus(next.ID, []string{db.CheckPending}, db.CheckRunning, "", ""); !won {
			continue
		}
		s.checkActivity(t, fmt.Sprintf("Goal %d: running the %s check on evidence %d", goalID, next.Kind, next.EvidenceID), false)
		passed, detail, by, err := s.runOneGoalCheck(ctx, t, goalID, *next)
		if ctx.Err() != nil {
			// Paused or shut down mid-check: it runs again when the task resumes.
			_, _ = t.Store.SetGoalCheckStatus(next.ID, []string{db.CheckRunning}, db.CheckPending, "", "")
			return
		}
		status := db.CheckFailed
		switch {
		case err != nil:
			detail = "the check could not be run: " + err.Error()
			by = "harness"
		case passed:
			status = db.CheckPassed
		}
		_, _ = t.Store.SetGoalCheckStatus(next.ID, []string{db.CheckRunning}, status, detail, by)
		s.checkActivity(t, fmt.Sprintf("Goal %d: %s check %s. %s", goalID, next.Kind, status, firstLineOf(detail, 300)), status == db.CheckFailed)
	}
	if ctx.Err() == nil {
		s.settleGoalChecks(t, goalID)
	}
}

// settleGoalChecks closes the goal when its checks have all passed, or tells the
// planner which check failed. It is also what follows the owner's decision.
func (s *Server) settleGoalChecks(t *Task, goalID int64) {
	checks, err := t.Store.GoalChecks(goalID)
	if err != nil {
		return
	}
	for _, c := range checks {
		if c.Status == db.CheckFailed && c.Required {
			who := c.Kind
			if c.Kind == db.CheckHuman {
				who = "owner approval"
			}
			t.NotifyHint("checks", []string{fmt.Sprintf(
				"Goal %d was submitted with evidence %d and FAILED its %s check, so it stays open. Reason: %s\nFix exactly this and have the corrected result submitted again; do not resubmit the same evidence unchanged.",
				goalID, c.EvidenceID, who, strings.TrimSpace(c.Detail))})
			return
		}
	}
	met, err := t.Store.CloseGoalIfChecksPassed(goalID)
	if err != nil || !met {
		return
	}
	s.checkActivity(t, fmt.Sprintf("Goal %d met: every check passed", goalID), false)
	t.Notify() // the planner loop sees the goal closed; with none left open the task completes
}

func (s *Server) checkActivity(t *Task, summary string, isErr bool) {
	s.engine.emitActivity(t, db.Activity{Worker: "checks", Kind: "text", IsError: isErr, Summary: summary, Detail: summary})
}

// runOneGoalCheck runs a command or reviewer check and returns its verdict.
func (s *Server) runOneGoalCheck(ctx context.Context, t *Task, goalID int64, c db.GoalCheck) (passed bool, detail, by string, err error) {
	taskNum, _ := strconv.ParseInt(t.ID, 10, 64)
	goal, err := t.Store.GetNode(goalID)
	if err != nil || goal == nil {
		return false, "", "", fmt.Errorf("goal %d not found", goalID)
	}
	evidence, err := t.Store.GetNode(c.EvidenceID)
	if err != nil || evidence == nil {
		return false, "", "", fmt.Errorf("evidence %d not found", c.EvidenceID)
	}
	// A clean copy of the directory the evidence was produced in: the check sees
	// the files as submitted, and nothing it does changes the original.
	dir := agent.EnsureCheckDir(s.m.dir, taskNum, c.ID)
	if out, code, err := runAsExecutor(ctx, s.execPriv, dir, []string{"bash", "-c", `find . -mindepth 1 -delete`}, ""); err != nil || code != 0 {
		return false, "", "", fmt.Errorf("could not clear the check directory: %v %s", err, firstLineOf(out, 200))
	}
	if intent, _ := t.Store.YieldingIntent(c.EvidenceID); intent > 0 {
		src := agent.IntentRunDir(s.m.dir, taskNum, intent)
		if out, code, err := runAsExecutor(ctx, s.execPriv, dir, []string{"bash", "-c", `[ -d "$1" ] && cp -a "$1"/. . || true`, "copy", src}, ""); err != nil || code != 0 {
			return false, "", "", fmt.Errorf("could not copy the evidence's files: %v %s", err, firstLineOf(out, 200))
		}
	}
	switch c.Kind {
	case db.CheckCommand:
		var spec db.CommandSpec
		_ = json.Unmarshal(c.Spec, &spec)
		if strings.TrimSpace(spec.Cmd) == "" {
			return false, "no command was given for this check", "harness", nil
		}
		timeout := defaultCommandCheckTimeout
		if spec.TimeoutSeconds > 0 {
			timeout = min(time.Duration(spec.TimeoutSeconds)*time.Second, maxCommandCheckTimeout)
		}
		cctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		out, code, err := runAsExecutor(cctx, s.execPriv, dir, []string{"bash", "-c", spec.Cmd}, "")
		if ctx.Err() != nil {
			return false, "", "", nil
		}
		if cctx.Err() == context.DeadlineExceeded {
			return false, fmt.Sprintf("`%s` did not finish within %s in a clean copy of the work.\n%s", spec.Cmd, timeout, tailOf(out, 3000)), "harness", nil
		}
		if err != nil {
			return false, "", "", err
		}
		if code != 0 {
			return false, fmt.Sprintf("`%s` exited with code %d when the harness re-ran it in a clean copy of the work.\n%s", spec.Cmd, code, tailOf(out, 3000)), "harness", nil
		}
		if spec.Expect != "" && !strings.Contains(out, spec.Expect) {
			return false, fmt.Sprintf("`%s` exited 0 but its output does not contain the expected text %q.\n%s", spec.Cmd, spec.Expect, tailOf(out, 3000)), "harness", nil
		}
		return true, fmt.Sprintf("`%s` exited 0 when the harness re-ran it in a clean copy of the work.\n%s", spec.Cmd, tailOf(out, 1500)), "harness", nil
	case db.CheckReviewer:
		var spec db.ReviewerSpec
		_ = json.Unmarshal(c.Spec, &spec)
		runtime := &taskLLMRuntime{s: s, taskID: t.ID, agentKey: "reviewer"}
		s.engine.BeginLLMCall(t.ID)
		verdict, err := agent.ReviewGoal(ctx, runtime, t.Store, agent.ReviewInput{
			TaskID: taskNum, Goal: goal, Evidence: evidence, Instructions: spec.Instructions,
			DataDir: s.m.dir, WorkDir: dir,
			MaxTurns: s.agentMaxTurns("worker"), MaxDuration: reviewerRunTimeout,
		}, t.Guard.Hooks(), func(a db.Activity) { s.engine.emitActivity(t, a) })
		s.engine.EndLLMCall(t.ID)
		if ctx.Err() != nil {
			return false, "", "", nil
		}
		if !verdict.Decided {
			if err != nil {
				return false, "", "", fmt.Errorf("the reviewer run failed: %w", err)
			}
			return false, "the reviewer ended without giving a verdict, so the result is not confirmed", "reviewer", nil
		}
		return verdict.Pass, verdict.Reason, "reviewer", nil
	case db.CheckFormalLean:
		return false, "this goal has a Lean statement: it is checked when a proof is submitted with submit_lean_proof", "harness", nil
	}
	return false, "", "", fmt.Errorf("check kind %q cannot be run", c.Kind)
}

func firstLineOf(s string, n int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > n {
		s = s[:n] + "…"
	}
	return s
}

func tailOf(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		s = "…" + s[len(s)-n:]
	}
	if s == "" {
		return "(no output)"
	}
	return "Output:\n" + s
}

// --- API ---

// listTaskChecks returns every goal check of the task.
func (s *Server) listTaskChecks(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	checks, err := t.Store.AllGoalChecks()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"checks": checks})
}

// decideTaskCheck records the owner's decision on a human check.
func (s *Server) decideTaskCheck(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	cid, err := strconv.ParseInt(r.PathValue("cid"), 10, 64)
	if err != nil {
		writeErr(w, 400, "bad check id")
		return
	}
	var body struct {
		Approve *bool  `json:"approve"`
		Note    string `json:"note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Approve == nil {
		writeErr(w, 400, "approve (true or false) is required")
		return
	}
	c, err := t.Store.GoalCheck(cid)
	if err != nil || c == nil {
		writeErr(w, 404, "check not found")
		return
	}
	if c.Kind != db.CheckHuman {
		writeErr(w, 400, "only an approval check is decided by the owner; the others are run by the harness")
		return
	}
	if c.EvidenceID == 0 {
		writeErr(w, 409, "nothing has been submitted for this goal yet")
		return
	}
	note := strings.TrimSpace(body.Note)
	status, detail := db.CheckPassed, "approved by the owner"
	if !*body.Approve {
		if note == "" {
			writeErr(w, 400, "a rejection needs a note saying what is wrong, so the team can fix it")
			return
		}
		status, detail = db.CheckFailed, "rejected by the owner"
	}
	if note != "" {
		detail += ": " + note
	}
	won, err := t.Store.SetGoalCheckStatus(cid, []string{db.CheckPending}, status, detail, "human")
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !won {
		writeErr(w, 409, "this check is no longer waiting for a decision")
		return
	}
	s.checkActivity(t, fmt.Sprintf("Goal %d: %s", c.GoalID, detail), status == db.CheckFailed)
	s.settleGoalChecks(t, c.GoalID)
	updated, _ := t.Store.GoalCheck(cid)
	writeJSON(w, 200, updated)
}
