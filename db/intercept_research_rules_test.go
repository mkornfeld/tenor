package db

import "testing"

// Every rule named for disabling must exist under exactly that name, or the seed
// silently does nothing for it; and after Open they are off while the rules that
// name an unambiguous destructive command stay on.
func TestResearchInterceptDefaults(t *testing.T) {
	d := openTargetDB(t) // Open already ran the seeds once
	for _, r := range researchDisabledRules {
		var n int
		var enabled bool
		err := d.QueryRow(`SELECT count(*), COALESCE(bool_or(enabled), false) FROM intercept_rules WHERE name = $1`, r.name).Scan(&n, &enabled)
		if err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Errorf("%q: %d rows, want 1", r.name, n)
		}
		if enabled {
			t.Errorf("%q is still enabled", r.name)
		}
	}
	for _, name := range []string{
		"[built-in] Disk formatting mkfs",
		"[built-in] Overwrite disk device dd",
		"[built-in] Delete critical system directories",
		"[built-in] Fork bomb",
	} {
		var enabled bool
		if err := d.QueryRow(`SELECT enabled FROM intercept_rules WHERE name = $1`, name).Scan(&enabled); err != nil {
			t.Fatalf("%q: %v", name, err)
		}
		if !enabled {
			t.Errorf("%q was disabled; it must stay on", name)
		}
	}
}

// Re-enabling a rule in the UI must survive a restart: the seed runs once.
func TestResearchInterceptDefaultsRunOnce(t *testing.T) {
	d := openTargetDB(t)
	name := researchDisabledRules[0].name
	if _, err := d.Exec(`UPDATE intercept_rules SET enabled = true WHERE name = $1`, name); err != nil {
		t.Fatal(err)
	}
	// The test database outlives this run: put the rule back as the seed left it.
	t.Cleanup(func() { _, _ = d.Exec(`UPDATE intercept_rules SET enabled = false WHERE name = $1`, name) })
	if err := d.seedResearchInterceptDefaults(); err != nil {
		t.Fatal(err)
	}
	var enabled bool
	if err := d.QueryRow(`SELECT enabled FROM intercept_rules WHERE name = $1`, name).Scan(&enabled); err != nil {
		t.Fatal(err)
	}
	if !enabled {
		t.Errorf("%q was disabled again after the operator re-enabled it", name)
	}
}
