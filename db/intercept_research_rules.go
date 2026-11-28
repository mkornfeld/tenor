package db

import "fmt"

// researchDisabledRules are built-in deny rules that are switched off once for
// research work. Each one matches a pattern anywhere in a tool's input, and that
// input includes the text of files an agent writes. They were written for
// commands aimed at someone else's systems; on ordinary source code, proofs and
// build commands they fire on words and paths that are not actions at all.
//
// The rules stay in the table, disabled, so they can be switched back on from the
// approvals page. Rules that name an unambiguous destructive command (mkfs, dd to
// a device, deleting a system directory, a fork bomb) are left on.
var researchDisabledRules = []struct{ name, why string }{
	{"[built-in] Recursive force delete rm -rf", "blocks cleaning a build directory, such as rm -rf .lake/build"},
	{"[built-in] Shutdown / reboot", "matches the words shutdown, reboot and halt in code and prose"},
	{"[built-in] Destructive system commands", "matches any dd if= and the words shutdown and reboot"},
	{"[built-in] SQL DROP DATABASE / TABLE / SCHEMA", "matches SQL fixtures and prose such as \"drop index\""},
	{"[built-in] SQL TRUNCATE", "matches the word truncate followed by any word"},
	{"[built-in] MongoDB drop / dropDatabase", "matches any .drop( call, such as a pandas DataFrame.drop"},
	{"[built-in] Python HTTP client DELETE (requests/httpx/aiohttp)", "matches client.delete( and session.delete( in any code"},
	{"[built-in] Declaring the HTTP DELETE method in scripts (JS/generic)", "matches a method name in source text"},
	{"[built-in] Bulk clear / wipe endpoint paths", "matches file paths such as /clear or /reset-all"},
	{"[built-in] Delete-style endpoint paths", "matches file paths such as /remove_duplicates.py"},
}

// seedResearchInterceptDefaults disables researchDisabledRules, once. A later
// choice to re-enable one in the UI is kept, because the settings flag stops this
// from running again.
func (d *DB) seedResearchInterceptDefaults() error {
	const flag = "intercept_research_defaults_v1"
	if v, _, _ := d.GetSetting(flag); v == "done" {
		return nil
	}
	for _, r := range researchDisabledRules {
		if _, err := d.Exec(`UPDATE intercept_rules SET enabled = false WHERE name = $1 AND enabled`, r.name); err != nil {
			return fmt.Errorf("disable rule %q: %w", r.name, err)
		}
	}
	return d.SetSetting(flag, "done")
}
