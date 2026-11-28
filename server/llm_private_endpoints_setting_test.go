package server

import (
	"strings"
	"testing"
)

func TestNormalizePrivateModelEndpoints(t *testing.T) {
	got, err := normalizePrivateModelEndpoints(" 192.168.1.50:8000,\nhost.docker.internal:11434 , 192.168.1.50:8000\n")
	if err != nil {
		t.Fatal(err)
	}
	if got != "192.168.1.50:8000,host.docker.internal:11434" {
		t.Fatalf("normalized = %q", got)
	}
	if got, err := normalizePrivateModelEndpoints("  \n"); err != nil || got != "" {
		t.Fatalf("empty input = %q, %v; want empty and no error", got, err)
	}
	for _, bad := range []string{"192.168.1.50", "http://192.168.1.50:8000", "host:99999", "10.0.0.0/8:80"} {
		if _, err := normalizePrivateModelEndpoints("127.0.0.1:11434," + bad); err == nil || !strings.Contains(err.Error(), bad) {
			t.Errorf("%q: err = %v, want an error naming the entry", bad, err)
		}
	}
}

// A guard built for a server with no store must fall back to the environment
// list alone, not panic.
func TestModelURLGuardWithoutStore(t *testing.T) {
	t.Setenv(LLMPrivateEndpointsEnv, "127.0.0.1:11434")
	g := newModelURLGuard(&Server{})
	if !g.privateEndpoints["127.0.0.1:11434"] || len(g.privateEndpoints) != 1 {
		t.Fatalf("privateEndpoints = %v", g.privateEndpoints)
	}
	if g := newModelURLGuard(nil); len(g.privateEndpoints) != 1 {
		t.Fatalf("nil server: privateEndpoints = %v", g.privateEndpoints)
	}
}
