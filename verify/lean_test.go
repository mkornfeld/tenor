package verify

import (
	"context"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// fakeLean answers like Lean would for the check theorem found in the source.
func fakeLean(reply func(check, src string) (string, int)) RunFunc {
	re := regexp.MustCompile(`theorem (tenor_check_[0-9a-f]+) `)
	return func(_ context.Context, argv []string, stdin string) (string, int, error) {
		m := re.FindStringSubmatch(stdin)
		check := ""
		if m != nil {
			check = m[1]
		}
		out, code := reply(check, stdin)
		return out, code, nil
	}
}

func TestCheckProofVerdicts(t *testing.T) {
	const src = "import Mathlib\ntheorem t (a b : Nat) : a + b = b + a := Nat.add_comm a b\n"
	cases := []struct {
		name   string
		reply  func(check, src string) (string, int)
		passed bool
		reason string
	}{
		{"no axioms", func(c, _ string) (string, int) { return "'" + c + "' does not depend on any axioms\n", 0 }, true, ""},
		{"standard axioms", func(c, _ string) (string, int) {
			return "'" + c + "' depends on axioms: [propext, Classical.choice, Quot.sound]\n", 0
		}, true, ""},
		{"axioms wrapped over lines, in a namespace", func(c, _ string) (string, int) {
			return "'Foo." + c + "' depends on axioms: [propext,\n Classical.choice,\n Quot.sound]\n", 0
		}, true, ""},
		{"sorry", func(c, _ string) (string, int) {
			return "<stdin>:2:8: warning: declaration uses `sorry`\n'" + c + "' depends on axioms: [sorryAx]\n", 0
		}, false, "sorry"},
		{"native_decide", func(c, _ string) (string, int) {
			return "'" + c + "' depends on axioms: [Lean.ofReduceBool, propext]\n", 0
		}, false, "native_decide"},
		{"own axiom", func(c, _ string) (string, int) { return "'" + c + "' depends on axioms: [my_axiom]\n", 0 }, false, "my_axiom"},
		{"error in the file", func(_, _ string) (string, int) { return "<stdin>:2:40: error: unknown identifier\n", 1 }, false, "errors in the submitted file"},
		{"wrong statement", func(c, _ string) (string, int) {
			return "<stdin>:6:5: error: type mismatch\n  @t\n" + c + "\n", 1
		}, false, "not the goal's statement"},
		{"footer swallowed by a comment", func(_, _ string) (string, int) { return "", 0 }, false, "did not run"},
		{"axioms line forged for another name", func(_, _ string) (string, int) {
			return "'tenor_check_0000000000000000' does not depend on any axioms\n", 0
		}, false, "did not run"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &LeanChecker{Run: fakeLean(tc.reply)}
			res, err := c.CheckProof(context.Background(), src, "t", "∀ a b : Nat, a + b = b + a")
			if err != nil {
				t.Fatal(err)
			}
			if res.Passed != tc.passed {
				t.Fatalf("passed = %v, want %v (reason %q)", res.Passed, tc.passed, res.Reason)
			}
			if !strings.Contains(res.Reason, tc.reason) {
				t.Fatalf("reason %q does not mention %q", res.Reason, tc.reason)
			}
		})
	}
}

func TestCheckProofRefusesBeforeRunning(t *testing.T) {
	ran := false
	c := &LeanChecker{Run: func(context.Context, []string, string) (string, int, error) { ran = true; return "", 0, nil }}
	for name, args := range map[string][3]string{
		"empty file":       {"  ", "t", "True"},
		"bad theorem name": {"import Mathlib", "t := by sorry\n#exit", "True"},
		"no statement":     {"import Mathlib", "t", " "},
	} {
		res, err := c.CheckProof(context.Background(), args[0], args[1], args[2])
		if err != nil || res.Passed || res.Reason == "" {
			t.Errorf("%s: passed=%v reason=%q err=%v", name, res.Passed, res.Reason, err)
		}
	}
	if ran {
		t.Fatal("Lean was run for input that must be refused first")
	}
}

func TestCheckProofSendsStatementAndTheorem(t *testing.T) {
	var got string
	c := &LeanChecker{Run: func(_ context.Context, argv []string, stdin string) (string, int, error) {
		got = stdin
		if len(argv) != 2 || argv[0] != "lean-mathlib" || argv[1] != "--stdin" {
			t.Errorf("argv = %v", argv)
		}
		return "", 0, nil
	}}
	_, _ = c.CheckProof(context.Background(), "import Mathlib\n-- body", "Foo.main", "∀ n : Nat, n = n")
	if !strings.HasPrefix(got, "import Mathlib\n-- body\n") || !strings.Contains(got, ": (\n∀ n : Nat, n = n\n) := @Foo.main\n") {
		t.Fatalf("unexpected source sent to Lean:\n%s", got)
	}
}

func TestCheckStatement(t *testing.T) {
	c := &LeanChecker{Run: func(_ context.Context, _ []string, stdin string) (string, int, error) {
		if strings.Contains(stdin, "bad") {
			return "<stdin>:4:0: error: unknown identifier 'bad'", 1, nil
		}
		return "", 0, nil
	}}
	if p, err := c.CheckStatement(context.Background(), "∀ n : Nat, n = n"); err != nil || p != "" {
		t.Fatalf("good statement: %q %v", p, err)
	}
	if p, _ := c.CheckStatement(context.Background(), "bad"); !strings.Contains(p, "unknown identifier") {
		t.Fatalf("bad statement: %q", p)
	}
	if p, _ := c.CheckStatement(context.Background(), ""); p == "" {
		t.Fatal("empty statement accepted")
	}
}

// TestRealLean runs the checker against the real toolchain. It is skipped
// where lean-mathlib is not installed (everywhere but the research image).
func TestRealLean(t *testing.T) {
	path, err := exec.LookPath("lean-mathlib")
	if err != nil {
		t.Skip("lean-mathlib is not installed")
	}
	c := &LeanChecker{Run: func(ctx context.Context, argv []string, stdin string) (string, int, error) {
		cmd := exec.CommandContext(ctx, path, argv[1:]...)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		if ee, ok := err.(*exec.ExitError); ok {
			return string(out), ee.ExitCode(), nil
		}
		return string(out), 0, err
	}}
	ctx := context.Background()
	const stmt = "∀ a b : Nat, a + b = b + a"
	good := "import Mathlib\ntheorem t (a b : Nat) : a + b = b + a := Nat.add_comm a b\n"
	for name, tc := range map[string]struct {
		src, thm, stmt string
		passed         bool
	}{
		"good":            {good, "t", stmt, true},
		"sorry":           {"import Mathlib\ntheorem t (a b : Nat) : a + b = b + a := by sorry\n", "t", stmt, false},
		"wrong theorem":   {"import Mathlib\ntheorem t (a : Nat) : a = a := rfl\n", "t", stmt, false},
		"own axiom":       {"import Mathlib\naxiom cheat : ∀ a b : Nat, a + b = b + a\ntheorem t (a b : Nat) : a + b = b + a := cheat a b\n", "t", stmt, false},
		"open comment":    {good + "/- unterminated\n", "t", stmt, false},
		"missing theorem": {good, "nope", stmt, false},
	} {
		res, err := c.CheckProof(ctx, tc.src, tc.thm, tc.stmt)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if res.Passed != tc.passed {
			t.Errorf("%s: passed = %v, want %v; reason %q\n%s", name, res.Passed, tc.passed, res.Reason, res.Output)
		}
	}
	if p, _ := c.CheckStatement(ctx, stmt); p != "" {
		t.Errorf("statement rejected: %s", p)
	}
	if p, _ := c.CheckStatement(ctx, "∀ a b : Nat, a + b = b + a +"); p == "" {
		t.Error("malformed statement accepted")
	}
}
