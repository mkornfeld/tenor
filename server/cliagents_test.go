package server

import (
	"os"
	"testing"
)

func TestWithoutBashShim(t *testing.T) {
	old := bashShimDir
	t.Cleanup(func() { bashShimDir = old })
	sep := string(os.PathListSeparator)
	env := []string{"HOME=/h", "PATH=/tmp/tenor-exec-1" + sep + "/usr/local/bin" + sep + "/usr/bin"}

	bashShimDir = ""
	if got := withoutBashShim(env); got[1] != env[1] {
		t.Fatalf("no shim installed, PATH changed: %q", got[1])
	}
	bashShimDir = "/tmp/tenor-exec-1"
	got := withoutBashShim(env)
	if got[0] != "HOME=/h" || got[1] != "PATH=/usr/local/bin"+sep+"/usr/bin" {
		t.Fatalf("env = %q", got)
	}
}

func TestLoginDirNeedsContent(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(envCodexHome, dir)
	if got := loginDir(envCodexHome); got != "" {
		t.Fatalf("an empty directory counted as a login: %q", got)
	}
	if err := os.WriteFile(dir+"/auth.json", []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := loginDir(envCodexHome); got != dir {
		t.Fatalf("loginDir = %q, want %q", got, dir)
	}
	t.Setenv(envCodexHome, "")
	if got := loginDir(envCodexHome); got != "" {
		t.Fatalf("unset variable gave %q", got)
	}
}
