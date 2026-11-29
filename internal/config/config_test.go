package config

import (
	"os"
	"testing"
)

func TestLimitsDefaultsAndMerge(t *testing.T) {
	t.Setenv("CODE418_HOME", t.TempDir())
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.MaxSteps != 250 || c.MaxAttempts != 5 {
		t.Fatalf("defaults: max_steps=%d max_attempts=%d", c.MaxSteps, c.MaxAttempts)
	}
	// A config written before max_attempts existed must keep the new default.
	if err := os.WriteFile(Path(), []byte(`{"max_steps": 80}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.MaxSteps != 80 || c.MaxAttempts != 5 {
		t.Fatalf("merge: max_steps=%d max_attempts=%d", c.MaxSteps, c.MaxAttempts)
	}
}

func TestLimitsValidation(t *testing.T) {
	t.Setenv("CODE418_HOME", t.TempDir())
	if _, err := Mutate(func(c *Config) error { c.MaxSteps = 0; return nil }); err == nil {
		t.Fatal("max_steps=0 must be rejected")
	}
	if _, err := Mutate(func(c *Config) error { c.MaxAttempts = -1; return nil }); err == nil {
		t.Fatal("max_attempts=-1 must be rejected")
	}
	if _, err := Mutate(func(c *Config) error { c.MaxSteps = 300; c.MaxAttempts = 10; return nil }); err != nil {
		t.Fatalf("valid limits rejected: %v", err)
	}
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.MaxSteps != 300 || c.MaxAttempts != 10 {
		t.Fatalf("round trip: max_steps=%d max_attempts=%d", c.MaxSteps, c.MaxAttempts)
	}
}
