// Package verify holds the checks the harness runs itself before it accepts a
// result. A check is run by Tenor, on the artifact an agent submitted, so a goal
// does not close on an agent's word alone.
package verify

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

// RunFunc runs argv with the given standard input and returns its combined
// output and exit code. The server supplies one that runs the command as the
// unprivileged executor identity: a Lean file can execute arbitrary code while it
// is elaborated. err is set only when the command could not be run at all.
type RunFunc func(ctx context.Context, argv []string, stdin string) (output string, exitCode int, err error)

// AllowedLeanAxioms are the axioms a checked proof may depend on: the three
// standard ones of Lean 4 and Mathlib. Anything else fails the check, including
// sorryAx (a `sorry`) and Lean.ofReduceBool (native_decide).
var AllowedLeanAxioms = []string{"propext", "Classical.choice", "Quot.sound"}

// DefaultLeanTimeout bounds one Lean run.
const DefaultLeanTimeout = 15 * time.Minute

// MaxLeanSourceBytes bounds a submitted file.
const MaxLeanSourceBytes = 512 << 10

// LeanChecker checks Lean 4 files against the Mathlib build in the image.
type LeanChecker struct {
	// Run executes the Lean command. Required.
	Run RunFunc
	// Command is the Lean launcher; it must read the file from standard input
	// when given --stdin. Default: lean-mathlib.
	Command []string
	// Timeout bounds one run. Default: DefaultLeanTimeout.
	Timeout time.Duration
}

// LeanResult is the outcome of one check.
type LeanResult struct {
	Passed bool `json:"passed"`
	// Reason says why the check failed, in words the submitting agent can act on.
	Reason string `json:"reason,omitempty"`
	// Axioms the checked theorem depends on (empty when it depends on none).
	Axioms []string `json:"axioms"`
	// Output is Lean's output, truncated.
	Output string `json:"output,omitempty"`
	// SHA256 of the submitted source.
	SHA256   string  `json:"sha256"`
	Seconds  float64 `json:"seconds"`
	Theorem  string  `json:"theorem,omitempty"`
	Checked  string  `json:"statement,omitempty"`
	TimedOut bool    `json:"timed_out,omitempty"`
}

var (
	leanNameRE   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_'!?]*(\.[A-Za-z_][A-Za-z0-9_'!?]*)*$`)
	leanAxiomsRE = regexp.MustCompile(`'([^']+)' depends on axioms: \[([^\]]*)\]`)
	leanNoAxRE   = regexp.MustCompile(`'([^']+)' does not depend on any axioms`)
)

// ValidLeanName reports whether s is a plain (possibly dotted) Lean identifier.
func ValidLeanName(s string) bool { return leanNameRE.MatchString(s) }

func (c *LeanChecker) command() []string {
	if len(c.Command) > 0 {
		return c.Command
	}
	return []string{"lean-mathlib"}
}

func (c *LeanChecker) timeout() time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}
	return DefaultLeanTimeout
}

func (c *LeanChecker) run(ctx context.Context, src string) (out string, code int, timedOut bool, secs float64, err error) {
	if c == nil || c.Run == nil {
		return "", 0, false, 0, fmt.Errorf("the Lean checker is not configured on this server")
	}
	rctx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()
	start := time.Now()
	out, code, err = c.Run(rctx, append(append([]string{}, c.command()...), "--stdin"), src)
	secs = time.Since(start).Seconds()
	if rctx.Err() == context.DeadlineExceeded && ctx.Err() == nil {
		return out, code, true, secs, nil
	}
	return out, code, false, secs, err
}

// CheckStatement elaborates a goal statement on its own: it must be a
// proposition that Lean accepts with Mathlib imported. It returns "" when the
// statement is well formed and Lean's complaint otherwise.
func (c *LeanChecker) CheckStatement(ctx context.Context, statement string) (problem string, err error) {
	statement = strings.TrimSpace(statement)
	if statement == "" {
		return "the statement is empty", nil
	}
	src := "import Mathlib\n\nexample : Prop := (\n" + statement + "\n)\n"
	out, code, timedOut, _, err := c.run(ctx, src)
	if err != nil {
		return "", err
	}
	if timedOut {
		return "Lean did not finish elaborating the statement in time", nil
	}
	if code != 0 {
		return "Lean rejects the statement as a proposition:\n" + clip(out, 2000), nil
	}
	return "", nil
}

// CheckProof checks that source proves statement.
//
// The submitted file is elaborated with one extra declaration appended: a
// theorem whose type is the goal's statement and whose proof is the submitted
// theorem. Lean therefore decides whether the submitted theorem really is the
// goal, and the axioms of that extra theorem are the axioms of the whole proof.
// The extra theorem carries a random name the submission cannot know in advance.
//
// Limits: the statement is elaborated after the submission, in the same file, so
// notation, instances or macros the submission declares can change what the
// statement means. This check stops mistakes (a `sorry`, the wrong theorem, an
// added axiom, native_decide); it is not proof against a submission written to
// deceive it.
func (c *LeanChecker) CheckProof(ctx context.Context, source, theorem, statement string) (LeanResult, error) {
	sum := sha256.Sum256([]byte(source))
	res := LeanResult{SHA256: hex.EncodeToString(sum[:]), Theorem: theorem, Checked: strings.TrimSpace(statement), Axioms: []string{}}
	fail := func(reason string) (LeanResult, error) {
		res.Reason = reason
		return res, nil
	}
	if strings.TrimSpace(source) == "" {
		return fail("the submitted file is empty")
	}
	if len(source) > MaxLeanSourceBytes {
		return fail(fmt.Sprintf("the submitted file is larger than %d KB", MaxLeanSourceBytes>>10))
	}
	if !ValidLeanName(theorem) {
		return fail(fmt.Sprintf("theorem %q is not a plain Lean name (give the fully qualified name of the theorem that proves the goal, for example my_theorem or Foo.my_theorem)", theorem))
	}
	if res.Checked == "" {
		return fail("the goal has no Lean statement to check against")
	}
	nonce := make([]byte, 8)
	if _, err := rand.Read(nonce); err != nil {
		return res, err
	}
	check := "tenor_check_" + hex.EncodeToString(nonce)
	// `end`-less namespaces or sections left open by the submission are legal at
	// end of file, so the footer still elaborates; an unterminated comment or
	// string swallows it, and then the axioms line is missing and the check fails.
	footer := fmt.Sprintf("\n\ntheorem %s : (\n%s\n) := @%s\n#print axioms %s\n", check, res.Checked, theorem, check)
	out, code, timedOut, secs, err := c.run(ctx, source+footer)
	res.Seconds = secs
	res.Output = clip(out, 6000)
	if err != nil {
		return res, err
	}
	if timedOut {
		res.TimedOut = true
		return fail(fmt.Sprintf("Lean did not finish within %s", c.timeout()))
	}
	if code != 0 {
		if strings.Contains(out, check) {
			return fail("Lean reported errors. If the file compiles on its own, the errors come from the harness's final step, which states the goal and proves it with `@" + theorem + "`: then the submitted theorem's type is not the goal's statement. Lean's output is in `output`.")
		}
		return fail("Lean reported errors in the submitted file (see `output`)")
	}
	axioms, found := parseAxioms(out, check)
	if !found {
		return fail("the harness's final step did not run: the submitted file must end cleanly (no unterminated comment or string) so the goal statement appended after it is checked")
	}
	res.Axioms = axioms
	var bad []string
	for _, a := range axioms {
		if !allowedAxiom(a) {
			bad = append(bad, a)
		}
	}
	if len(bad) > 0 {
		why := "the proof depends on axioms outside the standard three (" + strings.Join(AllowedLeanAxioms, ", ") + "): " + strings.Join(bad, ", ")
		for _, a := range bad {
			switch a {
			case "sorryAx":
				why += ". sorryAx means the proof, or a lemma it uses, contains `sorry`: finish every proof"
			case "Lean.ofReduceBool", "Lean.trustCompiler":
				why += ". " + a + " comes from native_decide, which is not accepted: use decide or a real proof"
			}
		}
		return fail(why)
	}
	res.Passed = true
	return res, nil
}

func allowedAxiom(a string) bool {
	for _, ok := range AllowedLeanAxioms {
		if a == ok {
			return true
		}
	}
	return false
}

// parseAxioms finds the `#print axioms` line for the check theorem. The theorem
// may be reported under a namespace the submission left open, so the name is
// matched by its last component.
func parseAxioms(out, check string) (axioms []string, found bool) {
	match := func(name string) bool { return name == check || strings.HasSuffix(name, "."+check) }
	for _, m := range leanNoAxRE.FindAllStringSubmatch(out, -1) {
		if match(m[1]) {
			return []string{}, true
		}
	}
	// Lean wraps a long axiom list over several lines; (?s) is not needed because
	// the character class [^\]] already spans newlines.
	for _, m := range leanAxiomsRE.FindAllStringSubmatch(out, -1) {
		if !match(m[1]) {
			continue
		}
		axioms = []string{}
		for _, a := range strings.Split(m[2], ",") {
			if a = strings.TrimSpace(a); a != "" {
				axioms = append(axioms, a)
			}
		}
		sort.Strings(axioms)
		return axioms, true
	}
	return nil, false
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n/2] + "\n… [output truncated] …\n" + s[len(s)-n/2:]
}
