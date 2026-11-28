-- Research domains. A task's domain selects its prompts, tool sets and the way
-- its goals are closed. 'pentest' is the inherited behaviour and stays the
-- default until the pentest code is removed; 'math-lean' closes goals with a
-- harness-run Lean check; 'general' is open-ended research.
-- The known keys live in code (db.TaskDomains); the column is free text so a
-- later migration can add user-defined domains without a constraint change.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS domain TEXT NOT NULL DEFAULT 'pentest';
