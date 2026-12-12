package greenlight

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestLaunchRequiresGreenlightEnabled(t *testing.T) {
	t.Setenv("GREENLIGHT_ENABLED", "")
	_, err := Launch(context.Background(), nil, nil, "")
	if err == nil || !strings.Contains(err.Error(), "GREENLIGHT_ENABLED") {
		t.Fatalf("Launch must refuse without GREENLIGHT_ENABLED=true, got %v", err)
	}
}

func TestShutdownRunsOnShutdownOnce(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()
	calls := 0
	svc.config.OnShutdown = func() error { calls++; return errors.New("signer stop failed") }
	if err := svc.Shutdown(); err == nil || err.Error() != "signer stop failed" {
		t.Fatalf("Shutdown must return the OnShutdown error, got %v", err)
	}
	_ = svc.Shutdown()
	if calls != 1 {
		t.Fatalf("OnShutdown ran %d times", calls)
	}
}
