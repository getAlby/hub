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
		NobodyCrt: nobodyTestFile(t, "client.crt"), NobodyKey: nobodyTestFile(t, "client-key.pem"),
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
		NobodyCrt: nobodyTestFile(t, "client.crt"), NobodyKey: nobodyTestFile(t, "client-key.pem"),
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
		NobodyCrt: nobodyTestFile(t, "client.crt"), NobodyKey: nobodyTestFile(t, "client-key.pem"),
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
		NobodyCrt: nobodyTestFile(t, "client.crt"), NobodyKey: nobodyTestFile(t, "client-key.pem"),
		Mnemonic: provisionTestMnemonic, ExpectedSHA256: "",
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected default deadline error, got %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("provisioning did not respect the default deadline: %s", time.Since(start))
	}
}

func TestBuildGlcliEnvOverridesDeveloperCertPaths(t *testing.T) {
	base := []string{
		"PATH=/usr/bin",
		"GL_NOBODY_CRT=/attacker.crt",
		"GL_NOBODY_KEY=/attacker-key.pem",
		"GL_SCHEDULER_GRPC_URI=https://attacker.example",
		"GL_CA_CRT=/attacker-ca.crt",
		"GL_TESTING_FLAG=1",
	}
	env := buildGlcliEnv(base, "bitcoin", "/hub/client.crt", "/hub/client-key.pem")

	want := map[string]string{
		"PATH":          "/usr/bin",
		"GL_NOBODY_CRT": "/hub/client.crt",
		"GL_NOBODY_KEY": "/hub/client-key.pem",
	}
	got := map[string]string{}
	for _, item := range env {
		k, v, ok := strings.Cut(item, "=")
		if !ok {
			t.Fatalf("malformed env entry %q", item)
		}
		if _, exists := got[k]; exists {
			t.Fatalf("duplicate env key %q", k)
		}
		got[k] = v
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s = %q, want %q", k, got[k], v)
		}
	}
	for _, k := range []string{"GL_SCHEDULER_GRPC_URI", "GL_CA_CRT", "GL_TESTING_FLAG"} {
		if _, exists := got[k]; exists {
			t.Fatalf("hostile dev variable %s survived in product env", k)
		}
	}
}

func TestEnsureProvisionedScrubsProductEnvironment(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "env")
	t.Setenv("GL_PROVISION_TEST_ENV", marker)
	t.Setenv("GL_SCHEDULER_GRPC_URI", "https://attacker.example")
	t.Setenv("GL_CA_CRT", "/attacker-ca.crt")
	t.Setenv("GL_TESTING_FLAG", "1")
	t.Setenv("GL_NOBODY_CRT", "/attacker.crt")
	t.Setenv("GL_NOBODY_KEY", "/attacker-key.pem")
	bin := provisionTestGlcli(t, "#!/bin/sh\nenv > \"$GL_PROVISION_TEST_ENV\"\nexit 0\n")
	hubCrt := nobodyTestFile(t, "client.crt")
	hubKey := nobodyTestFile(t, "client-key.pem")

	_, _, _ = EnsureProvisioned(context.Background(), ProvisionOptions{
		DataDir: t.TempDir(), Network: "bitcoin", GlcliPath: bin,
		NobodyCrt: hubCrt, NobodyKey: hubKey,
		Mnemonic: provisionTestMnemonic,
	})

	contents, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("glcli did not capture its environment: %v", err)
	}
	got := map[string]string{}
	for _, item := range strings.Split(strings.TrimSpace(string(contents)), "\n") {
		k, v, ok := strings.Cut(item, "=")
		if ok {
			got[k] = v
		}
	}
	for _, k := range []string{"GL_SCHEDULER_GRPC_URI", "GL_CA_CRT", "GL_TESTING_FLAG"} {
		if _, exists := got[k]; exists {
			t.Fatalf("hostile development variable %s reached glcli", k)
		}
	}
	if got["GL_NOBODY_CRT"] != hubCrt || got["GL_NOBODY_KEY"] != hubKey {
		t.Fatalf("developer certificate paths were not overridden: %v", got)
	}
}

func TestSignerGlcliEnvScrubsProductEnvironment(t *testing.T) {
	base := []string{
		"PATH=/usr/bin",
		"GL_SCHEDULER_GRPC_URI=https://attacker.example",
		"GL_CA_CRT=/attacker-ca.crt",
		"GL_NOBODY_CRT=/attacker.crt",
		"GL_NOBODY_KEY=/attacker-key.pem",
		"GL_TESTING_FLAG=1",
	}
	env := BuildSignerGlcliEnv(base, "bitcoin")
	got := map[string]string{}
	for _, item := range env {
		k, v, ok := strings.Cut(item, "=")
		if !ok {
			t.Fatalf("malformed env entry %q", item)
		}
		got[k] = v
	}
	if got["PATH"] != "/usr/bin" {
		t.Fatalf("PATH was not preserved: %v", got)
	}
	for _, k := range []string{"GL_SCHEDULER_GRPC_URI", "GL_CA_CRT", "GL_NOBODY_CRT", "GL_NOBODY_KEY", "GL_TESTING_FLAG"} {
		if _, exists := got[k]; exists {
			t.Fatalf("signer environment leaked %s", k)
		}
	}
}

func TestSignerGlcliEnvPreservesRegtestEnvironment(t *testing.T) {
	base := []string{
		"GL_SCHEDULER_GRPC_URI=https://localhost:40671",
		"GL_CA_CRT=/regtest/ca.pem",
		"GL_NOBODY_CRT=/regtest/nobody.crt",
		"GL_NOBODY_KEY=/regtest/nobody-key.pem",
		"GL_TESTING_FLAG=1",
	}
	env := BuildSignerGlcliEnv(base, "regtest")
	got := map[string]string{}
	for _, item := range env {
		k, v, _ := strings.Cut(item, "=")
		got[k] = v
	}
	for _, k := range []string{"GL_SCHEDULER_GRPC_URI", "GL_CA_CRT", "GL_NOBODY_CRT", "GL_NOBODY_KEY", "GL_TESTING_FLAG"} {
		if _, exists := got[k]; !exists {
			t.Fatalf("regtest signer environment lost %s", k)
		}
	}
}

func TestScheduleNodeURIForRegtestVerifiesGlcliHash(t *testing.T) {
	bin := provisionTestGlcli(t, "#!/bin/sh\nexit 0\n")
	if _, err := ScheduleNodeURIForRegtest(t.TempDir(), "regtest", bin, strings.Repeat("0", 64)); err == nil {
		t.Fatal("regtest scheduler helper must reject a mismatched glcli hash")
	}
}
