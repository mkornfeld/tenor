-- Goal checks: what must pass before a goal counts as met. A goal with checks
-- stays open while they run; it is marked met only when every required check
-- has passed for the same piece of evidence.
--
--   formal_lean  the harness's own Lean run on a submitted proof
--   command      a command the harness re-runs itself in a clean copy of the work
--   reviewer     the verdict of a reviewer agent
--   human        the owner's approval
--
-- evidence_node_id is the fact a check was (or is being) run against. A new
-- submission resets every check of the goal to pending for the new evidence.
CREATE TABLE IF NOT EXISTS goal_checks (
    id               BIGSERIAL PRIMARY KEY,
    exploration_id   BIGINT NOT NULL REFERENCES explorations(id) ON DELETE CASCADE,
    goal_node_id     BIGINT NOT NULL REFERENCES exploration_nodes(id) ON DELETE CASCADE,
    kind             TEXT NOT NULL CHECK (kind IN ('formal_lean','command','reviewer','human')),
    spec             JSONB NOT NULL DEFAULT '{}'::jsonb,
    required         BOOLEAN NOT NULL DEFAULT true,
    status           TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','running','passed','failed')),
    evidence_node_id BIGINT,
    detail           TEXT NOT NULL DEFAULT '',
    decided_by       TEXT NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (goal_node_id, kind)
);
CREATE INDEX IF NOT EXISTS idx_goal_checks_exploration ON goal_checks(exploration_id);

-- Per-task switch: every goal of the task also needs the owner's approval.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS require_approval BOOLEAN NOT NULL DEFAULT false;
