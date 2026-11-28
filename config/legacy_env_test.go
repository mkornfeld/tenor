package config

import (
	"os"
	"testing"
)

func TestApplyLegacyEnv(t *testing.T) {
	t.Setenv(legacyEnvPrefix+"LEGACY_ONLY", "old")
	t.Setenv(legacyEnvPrefix+"BOTH", "old")
	t.Setenv("TENOR_BOTH", "new")
	os.Unsetenv("TENOR_LEGACY_ONLY")
	t.Cleanup(func() { os.Unsetenv("TENOR_LEGACY_ONLY") })

	applied := ApplyLegacyEnv()

	if got := os.Getenv("TENOR_LEGACY_ONLY"); got != "old" {
		t.Fatalf("TENOR_LEGACY_ONLY = %q, want the legacy value", got)
	}
	if got := os.Getenv("TENOR_BOTH"); got != "new" {
		t.Fatalf("TENOR_BOTH = %q, the TENOR_ value must win", got)
	}
	if _, set := os.LookupEnv(legacyEnvPrefix + "BOTH"); set {
		t.Fatalf("legacy variable still set after ApplyLegacyEnv")
	}
	found := false
	for _, n := range applied {
		if n == legacyEnvPrefix+"BOTH" {
			t.Fatalf("%s reported as applied although TENOR_BOTH was set", n)
		}
		if n == legacyEnvPrefix+"LEGACY_ONLY" {
			found = true
		}
	}
	if !found {
		t.Fatalf("applied = %v, want it to name the legacy-only variable", applied)
	}
}
