// Package envx builds the environment handed to child processes. Secrets that the core itself needs
// (the master key, provider API keys) must not reach an agent shell or a plugin process, where a
// `printenv` or a crash dump would leak them into the model context and the log.
package envx

import (
	"os"
	"strings"
)

// blocked reports whether a variable carries a secret the core holds for its own use.
func blocked(name string) bool {
	u := strings.ToUpper(name)
	if u == "CODE418_MASTER_KEY" {
		return true
	}
	for _, suffix := range []string{"_API_KEY", "_APIKEY", "_ACCESS_KEY"} {
		if strings.HasSuffix(u, suffix) {
			return true
		}
	}
	return false
}

// Safe returns the process environment without the core's own secrets.
func Safe() []string {
	return Filter(os.Environ())
}

// Filter drops blocked variables from an explicit environment.
func Filter(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if blocked(name) {
			continue
		}
		out = append(out, kv)
	}
	return out
}
