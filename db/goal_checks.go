package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// Goal check kinds.
const (
	CheckFormalLean = "formal_lean"
	CheckCommand    = "command"
	CheckReviewer   = "reviewer"
	CheckHuman      = "human"
)

// Goal check statuses.
const (
	CheckPending = "pending"
	CheckRunning = "running"
	CheckPassed  = "passed"
	CheckFailed  = "failed"
)

// GoalCheckKinds lists the kinds in the order checks are run: the cheap and
// mechanical ones first, the owner's attention last.
var GoalCheckKinds = []string{CheckFormalLean, CheckCommand, CheckReviewer, CheckHuman}

// ValidGoalCheckKind reports whether kind is a known check kind.
func ValidGoalCheckKind(kind string) bool {
	for _, k := range GoalCheckKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// GoalCheck is one check attached to a goal.
type GoalCheck struct {
	ID       int64           `json:"id"`
	GoalID   int64           `json:"goal_id"`
	Kind     string          `json:"kind"`
	Spec     json.RawMessage `json:"spec"`
	Required bool            `json:"required"`
	Status   string          `json:"status"`
	// EvidenceID is the fact the check ran (or is to run) against; 0 before any
	// submission.
	EvidenceID int64     `json:"evidence_id,omitempty"`
	Detail     string    `json:"detail,omitempty"`
	DecidedBy  string    `json:"decided_by,omitempty"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// CommandSpec is the spec of a command check.
type CommandSpec struct {
	// Cmd is run with bash in a clean copy of the evidence's working directory.
	// Empty means the submitter names the command when it submits.
	Cmd string `json:"cmd,omitempty"`
	// Expect, when set, must appear in the command's output.
	Expect string `json:"expect,omitempty"`
	// TimeoutSeconds bounds the run; 0 means the default.
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`
}

// ReviewerSpec is the spec of a reviewer check.
type ReviewerSpec struct {
	// Instructions are extra points the reviewer must check for this goal.
	Instructions string `json:"instructions,omitempty"`
}

const goalCheckCols = `id, goal_node_id, kind, spec, required, status, COALESCE(evidence_node_id,0), detail, decided_by, updated_at`

func scanGoalCheck(sc interface{ Scan(...any) error }) (GoalCheck, error) {
	var c GoalCheck
	var spec []byte
	err := sc.Scan(&c.ID, &c.GoalID, &c.Kind, &spec, &c.Required, &c.Status, &c.EvidenceID, &c.Detail, &c.DecidedBy, &c.UpdatedAt)
	c.Spec = json.RawMessage(spec)
	return c, err
}

// RequireApproval reports whether the task that owns this exploration asks for
// the owner's approval on every goal.
func (s *ExplorationStore) RequireApproval() bool {
	if s == nil || s.db == nil {
		return false
	}
	var v sql.NullBool
	if err := s.db.QueryRow(`SELECT require_approval FROM tasks WHERE exploration_id=$1`, s.expID).Scan(&v); err != nil {
		return false
	}
	return v.Bool
}

// AddGoalCheck attaches a check to a goal of this exploration. A goal has at
// most one check of a kind: adding the same kind again replaces its spec and
// leaves its status.
func (s *ExplorationStore) AddGoalCheck(goalID int64, kind string, spec any, required bool) (int64, error) {
	if !ValidGoalCheckKind(kind) {
		return 0, fmt.Errorf("unknown check kind %q: use one of %v", kind, GoalCheckKinds)
	}
	raw, err := json.Marshal(spec)
	if err != nil || string(raw) == "null" {
		raw = []byte("{}")
	}
	var id int64
	err = s.db.QueryRow(`
INSERT INTO goal_checks(exploration_id, goal_node_id, kind, spec, required)
SELECT $1, n.id, $3, $4::jsonb, $5 FROM exploration_nodes n
WHERE n.id=$2 AND n.exploration_id=$1 AND n.kind='goal'
ON CONFLICT (goal_node_id, kind) DO UPDATE SET spec=EXCLUDED.spec, required=EXCLUDED.required, updated_at=now()
RETURNING id`, s.expID, goalID, kind, string(raw), required).Scan(&id)
	if err == sql.ErrNoRows {
		return 0, fmt.Errorf("goal %d is not a goal of this task", goalID)
	}
	return id, err
}

// GoalChecks returns the checks of one goal in run order.
func (s *ExplorationStore) GoalChecks(goalID int64) ([]GoalCheck, error) {
	return s.queryChecks(`AND goal_node_id=$2`, goalID)
}

// AllGoalChecks returns every check of this exploration, by goal then run order.
func (s *ExplorationStore) AllGoalChecks() ([]GoalCheck, error) {
	return s.queryChecks(``)
}

func (s *ExplorationStore) queryChecks(where string, args ...any) ([]GoalCheck, error) {
	rows, err := s.db.Query(`SELECT `+goalCheckCols+` FROM goal_checks WHERE exploration_id=$1 `+where+`
ORDER BY goal_node_id, array_position(ARRAY['formal_lean','command','reviewer','human'], kind), id`,
		append([]any{s.expID}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []GoalCheck{}
	for rows.Next() {
		c, err := scanGoalCheck(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// GoalCheck returns one check of this exploration, or nil.
func (s *ExplorationStore) GoalCheck(id int64) (*GoalCheck, error) {
	c, err := scanGoalCheck(s.db.QueryRow(`SELECT `+goalCheckCols+` FROM goal_checks WHERE exploration_id=$1 AND id=$2`, s.expID, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// ResetGoalChecks starts a new round of checking for a goal: every check that
// has not already passed for this evidence goes back to pending, bound to it.
// A check that passed for the same evidence is kept.
func (s *ExplorationStore) ResetGoalChecks(goalID, evidenceID int64) error {
	_, err := s.db.Exec(`
UPDATE goal_checks SET status='pending', detail='', decided_by='', evidence_node_id=$3, updated_at=now()
WHERE exploration_id=$1 AND goal_node_id=$2
  AND NOT (status='passed' AND evidence_node_id IS NOT DISTINCT FROM $3)`, s.expID, goalID, evidenceID)
	return err
}

// SetGoalCheckStatus moves a check from one of the states in from to status. It
// reports whether the check was in one of those states: a false result means
// another writer got there first and nothing was changed.
func (s *ExplorationStore) SetGoalCheckStatus(id int64, from []string, status, detail, decidedBy string) (bool, error) {
	if len(detail) > 8000 {
		detail = detail[:8000] + "\n… [truncated]"
	}
	res, err := s.db.Exec(`
UPDATE goal_checks SET status=$3, detail=$4, decided_by=$5, updated_at=now()
WHERE exploration_id=$1 AND id=$2 AND status = ANY($6)`, s.expID, id, status, detail, decidedBy, from)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// PassGoalCheckKind marks the goal's check of a kind passed for evidence, if the
// goal has one. It is how a check the harness ran inline (the Lean check) is
// recorded.
func (s *ExplorationStore) PassGoalCheckKind(goalID int64, kind string, evidenceID int64, detail, decidedBy string) error {
	_, err := s.db.Exec(`
UPDATE goal_checks SET status='passed', detail=$5, decided_by=$6, evidence_node_id=$4, updated_at=now()
WHERE exploration_id=$1 AND goal_node_id=$2 AND kind=$3`, s.expID, goalID, kind, evidenceID, detail, decidedBy)
	return err
}

// GoalChecksOutcome summarises a goal's required checks.
type GoalChecksOutcome struct {
	// Total is the number of required checks.
	Total int
	// Passed, Failed and Waiting (pending or running) partition them.
	Passed, Failed, Waiting int
}

// AllPassed reports whether the goal has required checks and all of them passed.
func (o GoalChecksOutcome) AllPassed() bool { return o.Total > 0 && o.Passed == o.Total }

// GoalChecksOutcome counts the goal's required checks by state.
func (s *ExplorationStore) GoalChecksOutcome(goalID int64) (GoalChecksOutcome, error) {
	var o GoalChecksOutcome
	err := s.db.QueryRow(`
SELECT COUNT(*), COUNT(*) FILTER (WHERE status='passed'), COUNT(*) FILTER (WHERE status='failed'),
       COUNT(*) FILTER (WHERE status IN ('pending','running'))
FROM goal_checks WHERE exploration_id=$1 AND goal_node_id=$2 AND required`, s.expID, goalID).Scan(&o.Total, &o.Passed, &o.Failed, &o.Waiting)
	return o, err
}

// ResetRunningGoalChecks returns checks left running by a stopped process to
// pending, so they run again. It reports the goals affected, across all tasks.
func (d *DB) ResetRunningGoalChecks() error {
	_, err := d.Exec(`UPDATE goal_checks SET status='pending', updated_at=now() WHERE status='running'`)
	return err
}

// YieldingIntent returns the intent that yielded a fact, or 0 when the fact was
// not written by a worker run.
func (s *ExplorationStore) YieldingIntent(factID int64) (int64, error) {
	var id int64
	err := s.db.QueryRow(`
SELECT e.src_id FROM exploration_edges e JOIN exploration_nodes n ON n.id=e.src_id
WHERE e.exploration_id=$1 AND e.dst_id=$2 AND e.rel=$3 AND n.kind='intent' ORDER BY e.src_id LIMIT 1`,
		s.expID, factID, RelYields).Scan(&id)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return id, err
}

// CloseGoalIfChecksPassed marks the goal met when every required check has
// passed, linking the evidence they passed for. It reports whether the goal is
// now met. A goal without required checks is left alone.
func (s *ExplorationStore) CloseGoalIfChecksPassed(goalID int64) (bool, error) {
	o, err := s.GoalChecksOutcome(goalID)
	if err != nil || !o.AllPassed() {
		return false, err
	}
	checks, err := s.GoalChecks(goalID)
	if err != nil {
		return false, err
	}
	for _, c := range checks {
		if c.Required && c.EvidenceID > 0 {
			_ = s.Link(c.EvidenceID, RelProves, goalID)
		}
	}
	if err := s.SetNodeState(goalID, "met"); err != nil {
		return false, err
	}
	return true, nil
}

// GoalsToCheck returns the open goals of this exploration that have a pending
// check bound to evidence and no failed check: the ones whose checking should be
// in progress.
func (s *ExplorationStore) GoalsToCheck() ([]int64, error) {
	rows, err := s.db.Query(`
SELECT n.id FROM exploration_nodes n
WHERE n.exploration_id=$1 AND n.kind='goal' AND n.state='open'
  AND EXISTS (SELECT 1 FROM goal_checks c WHERE c.goal_node_id=n.id AND c.status='pending' AND c.evidence_node_id IS NOT NULL)
  AND NOT EXISTS (SELECT 1 FROM goal_checks c WHERE c.goal_node_id=n.id AND c.status='failed')
ORDER BY n.id`, s.expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// AllOpenGoalsAwaitChecks reports whether the task has open goals and every one
// of them is waiting on its checks (submitted, none failed). Then there is
// nothing for a planner to decide.
func (s *ExplorationStore) AllOpenGoalsAwaitChecks() (bool, error) {
	var open, waiting int
	err := s.db.QueryRow(`
SELECT COUNT(*),
       COUNT(*) FILTER (WHERE
         EXISTS (SELECT 1 FROM goal_checks c WHERE c.goal_node_id=n.id AND c.status IN ('pending','running') AND c.evidence_node_id IS NOT NULL)
         AND NOT EXISTS (SELECT 1 FROM goal_checks c WHERE c.goal_node_id=n.id AND c.status='failed'))
FROM exploration_nodes n WHERE n.exploration_id=$1 AND n.kind='goal' AND n.state='open'`, s.expID).Scan(&open, &waiting)
	return open > 0 && open == waiting, err
}
