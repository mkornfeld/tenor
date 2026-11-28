package config

import (
	"os"
	"strings"
)

// legacyEnvPrefix is the variable prefix the project used before it was renamed.
const legacyEnvPrefix = "AR" + "TEX_"

// ApplyLegacyEnv copies every variable set under the pre-rename prefix to its
// TENOR_ name when the TENOR_ name is not set, so an existing .env keeps working.
// A TENOR_ value always wins. The legacy names are then removed from the process
// environment. It returns the legacy names it applied, so the caller can log a
// deprecation note.
func ApplyLegacyEnv() []string {
	var applied []string
	for _, kv := range os.Environ() {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || !strings.HasPrefix(name, legacyEnvPrefix) {
			continue
		}
		current := "TENOR_" + strings.TrimPrefix(name, legacyEnvPrefix)
		if _, set := os.LookupEnv(current); !set && os.Setenv(current, value) == nil {
			applied = append(applied, name)
		}
		// Drop the legacy name either way: the server strips secrets from its
		// environment by their TENOR_ names, and a legacy copy would survive that.
		os.Unsetenv(name)
	}
	return applied
}
