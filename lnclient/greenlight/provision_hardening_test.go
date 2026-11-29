package greenlight

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const provisionTestMnemonic = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about"

func provisionTestGlcli(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "glcli")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func glcliHash(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestEnsureProvisionedRejectsWrongGlcliHashBeforeRunningIt(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	t.Setenv("GL_PROVISION_TEST_MARKER", marker)
	bin := provisionTestGlcli(t, "#!/bin/sh\necho ran > \"$GL_PROVISION_TEST_MARKER\"\nexit 0\n")
	wrongHash := strings.Repeat("0", 64)

	_, _, err := EnsureProvisioned(context.Background(), ProvisionOptions{
		DataDir: t.TempDir(), Network: "bitcoin", GlcliPath: bin,
		NobodyCrt: "test-cert", NobodyKey: "test-key",
		Mnemonic: provisionTestMnemonic, ExpectedSHA256: wrongHash,
	})
	if err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Fatalf("expected SHA-256 mismatch, got %v", err)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatal("glcli ran despite the wrong hash")
	}
}

func TestEnsureProvisionedAcceptsCorrectGlcliHash(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	t.Setenv("GL_PROVISION_TEST_MARKER", marker)
	bin := provisionTestGlcli(t, "#!/bin/sh\necho ran > \"$GL_PROVISION_TEST_MARKER\"\nexit 0\n")

	_, _, _ = EnsureProvisioned(context.Background(), ProvisionOptions{
		DataDir: t.TempDir(), Network: "bitcoin", GlcliPath: bin,
		NobodyCrt: "test-cert", NobodyKey: "test-key",
		Mnemonic: provisionTestMnemonic, ExpectedSHA256: glcliHash(t, bin),
	})
	if _, statErr := os.Stat(marker); statErr != nil {
		t.Fatal("glcli did not run with the correct hash")
	}
}

func TestEnsureProvisionedStopsHungGlcliOnContextDeadline(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	t.Setenv("GL_PROVISION_TEST_MARKER", marker)
	bin := provisionTestGlcli(t, "#!/bin/sh\necho ran > \"$GL_PROVISION_TEST_MARKER\"\nexec sleep 30\n")
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, _, err := EnsureProvisioned(ctx, ProvisionOptions{
		DataDir: t.TempDir(), Network: "bitcoin", GlcliPath: bin,
		NobodyCrt: "test-cert", NobodyKey: "test-key",
		Mnemonic: provisionTestMnemonic, ExpectedSHA256: "",
	})
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("provisioning did not respect context deadline: %s", time.Since(start))
	}
	if _, statErr := os.Stat(marker); statErr != nil {
		t.Fatal("glcli did not start before the deadline")
	}
}

func TestEnsureProvisionedHasDefaultDeadline(t *testing.T) {
	old := provisionTimeout
	provisionTimeout = 150 * time.Millisecond
	defer func() { provisionTimeout = old }()

	bin := provisionTestGlcli(t, "#!/bin/sh\nexec sleep 30\n")
	start := time.Now()
	_, _, err := EnsureProvisioned(context.Background(), ProvisionOptions{
		DataDir: t.TempDir(), Network: "bitcoin", GlcliPath: bin,
		NobodyCrt: "test-cert", NobodyKey: "test-key",
		Mnemonic: provisionTestMnemonic, ExpectedSHA256: "",
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected default deadline error, got %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("provisioning did not respect the default deadline: %s", time.Since(start))
	}
}

func TestScheduleNodeURIForRegtestVerifiesGlcliHash(t *testing.T) {
	bin := provisionTestGlcli(t, "#!/bin/sh\nexit 0\n")
	if _, err := ScheduleNodeURIForRegtest(t.TempDir(), "regtest", bin, strings.Repeat("0", 64)); err == nil {
		t.Fatal("regtest scheduler helper must reject a mismatched glcli hash")
	}
}
