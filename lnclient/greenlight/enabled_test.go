package greenlight

import (
	"runtime"
	"testing"
)

// The setup screen lists Greenlight only when /api/info reports it enabled.
func TestEnabledFollowsFlag(t *testing.T) {
	t.Setenv("GREENLIGHT_ENABLED", "")
	if Enabled() {
		t.Fatal("Greenlight must not be offered without GREENLIGHT_ENABLED=true")
	}
	t.Setenv("GREENLIGHT_ENABLED", "false")
	if Enabled() {
		t.Fatal("Greenlight must not be offered with GREENLIGHT_ENABLED=false")
	}
	t.Setenv("GREENLIGHT_ENABLED", "true")
	if got, want := Enabled(), runtime.GOOS == "linux"; got != want {
		t.Fatalf("Enabled() = %v with the flag set on %s, want %v", got, runtime.GOOS, want)
	}
}

func TestEnabledFalseOnInvalidEnv(t *testing.T) {
	t.Setenv("GREENLIGHT_ENABLED", "maybe")
	if Enabled() {
		t.Fatal("an unparsable GREENLIGHT_ENABLED must not enable the backend")
	}
}
