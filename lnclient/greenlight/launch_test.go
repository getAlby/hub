package greenlight

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestUseProductProvisioning(t *testing.T) {
	mnemonic := "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about"
	cases := []struct {
		name string
		env  Env
		want bool
	}{
		{"mnemonic only", Env{}, true},
		{"explicit connect-only", Env{ConnectOnly: true}, false},
		{"env credentials", Env{CredsPath: "/creds", NodeURI: "gl1.example:443"}, false},
		{"env credentials without mnemonic", Env{CredsPath: "/creds", NodeURI: "gl1.example:443"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := useProductProvisioning(mnemonic, tc.env); got != tc.want {
				t.Fatalf("useProductProvisioning() = %v, want %v", got, tc.want)
			}
		})
	}
	if useProductProvisioning("", Env{}) {
		t.Fatal("empty mnemonic must not use product provisioning")
	}
}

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
