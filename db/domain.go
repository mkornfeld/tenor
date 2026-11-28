package db

import (
	"database/sql"
	"errors"
	"strings"
)

// Research domains. A task's domain selects its prompts, tool sets and the way
// its goals are closed.
const (
	// DomainPentest is the behaviour inherited from the fork: asset graph,
	// traffic capture, findings. It is the default until that code is removed.
	DomainPentest = "pentest"
	// DomainMathLean is theorem proving: every goal carries a Lean statement and
	// closes only when the harness checks a submitted proof of it.
	DomainMathLean = "math-lean"
	// DomainGeneral is open-ended research with the general tool set.
	DomainGeneral = "general"
)

// TaskDomains lists the known domain keys in display order.
var TaskDomains = []string{DomainPentest, DomainMathLean, DomainGeneral}

// ErrTaskDomainInvalid reports a domain key outside TaskDomains.
var ErrTaskDomainInvalid = errors.New("unknown task domain")

// NormalizeTaskDomain trims and lower-cases a domain key; empty is DomainPentest.
func NormalizeTaskDomain(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return DomainPentest
	}
	return s
}

// ValidTaskDomain reports whether s (already normalized) is a known domain.
func ValidTaskDomain(s string) bool {
	for _, d := range TaskDomains {
		if s == d {
			return true
		}
	}
	return false
}

// IsResearchDomain reports whether a domain uses the research prompts and tool
// sets, which is every domain but the inherited pentest one.
func IsResearchDomain(s string) bool { return NormalizeTaskDomain(s) != DomainPentest }

// Domain returns the domain of the task that owns this exploration. An
// exploration without a task (chat sessions, tests) and any read error give
// DomainPentest, the inherited behaviour.
func (s *ExplorationStore) Domain() string {
	if s == nil || s.db == nil {
		return DomainPentest
	}
	var d sql.NullString
	if err := s.db.QueryRow(`SELECT domain FROM tasks WHERE exploration_id=$1`, s.expID).Scan(&d); err != nil {
		return DomainPentest
	}
	return NormalizeTaskDomain(d.String)
}
