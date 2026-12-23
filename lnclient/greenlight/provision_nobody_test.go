package greenlight

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/getAlby/hub/logger"
)

// nobodyTestFile writes a placeholder developer certificate file. The fake
// glcli never parses it; the hub only checks that it is a readable file.
func nobodyTestFile(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("placeholder"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := logger.Logger.Out
	logger.Logger.SetOutput(&buf)
	t.Cleanup(func() { logger.Logger.SetOutput(old) })
	return &buf
}

func captureEnvGlcli(t *testing.T) (bin, envFile string) {
	t.Helper()
	envFile = filepath.Join(t.TempDir(), "env")
	t.Setenv("GL_PROVISION_TEST_ENV", envFile)
	bin = provisionTestGlcli(t, "#!/bin/sh\nenv > \"$GL_PROVISION_TEST_ENV\"\nexit 1\n")
	return bin, envFile
}

func envSeenByGlcli(t *testing.T, envFile string) map[string]string {
	t.Helper()
	b, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("glcli did not run: %v", err)
	}
	got := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			got[k] = v
		}
	}
	return got
}

// glcli panics when GL_NOBODY_CRT/KEY name a missing file. Registering a new
// node without a usable certificate must fail with the plain error, before
// glcli runs, and say why once in the log.
func TestEnsureProvisionedWithoutUsableCertRefusesToRegister(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent")
	dirNotFile := t.TempDir()
	good := nobodyTestFile(t, "client.crt")
	cases := map[string][2]string{
		"both missing": {missing, missing + "-key"},
		"key missing":  {good, missing},
		"crt missing":  {missing, good},
		"a directory":  {dirNotFile, good},
		"both unset":   {"", ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			argsFile := filepath.Join(t.TempDir(), "args")
			bin := provisionTestGlcli(t, "#!/bin/sh\necho \"$@\" > \"$GL_PROVISION_TEST_ARGS\"\nexit 1\n")
			t.Setenv("GL_PROVISION_TEST_ARGS", argsFile)
			t.Setenv("GL_NOBODY_CRT", c[0])
			t.Setenv("GL_NOBODY_KEY", c[1])

			_, _, err := EnsureProvisioned(context.Background(), ProvisionOptions{
				DataDir: t.TempDir(), Network: "bitcoin", GlcliPath: bin,
				Mnemonic: provisionTestMnemonic,
			})
			if err == nil || !strings.Contains(err.Error(), "GL_NOBODY_CRT and GL_NOBODY_KEY required to register a greenlight node") {
				t.Fatalf("expected the registration error, got %v", err)
			}
			args, statErr := os.ReadFile(argsFile)
			if statErr != nil {
				t.Fatal("glcli did not attempt certificate-free recovery")
			}
			if !strings.Contains(string(args), "scheduler recover") {
				t.Fatalf("recovery was not attempted: %s", args)
			}
			if strings.Contains(string(args), "scheduler register") {
				t.Fatalf("register ran without a usable certificate: %s", args)
			}
			warnings := strings.Count(logs.String(), "ignoring the developer certificate")
			if name == "both unset" {
				if warnings != 0 {
					t.Fatalf("an unset certificate is normal and must not warn, got %d warnings", warnings)
				}
			} else if warnings != 1 {
				t.Fatalf("expected exactly one warning, got %d", warnings)
			}
		})
	}
}

// An existing node (device credentials present) and a restore must still
// reach glcli, but without the unusable certificate variables.
func TestEnsureProvisionedExistingNodeStripsUnusableCertEnv(t *testing.T) {
	logs := captureLogs(t)
	bin, envFile := captureEnvGlcli(t)
	missing := filepath.Join(t.TempDir(), "absent")
	t.Setenv("GL_NOBODY_CRT", missing)
	t.Setenv("GL_NOBODY_KEY", missing+"-key")
	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, credentialsFileName), []byte("not-parsed-by-this-test"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, _, _ = EnsureProvisioned(context.Background(), ProvisionOptions{
		DataDir: dataDir, Network: "bitcoin", GlcliPath: bin,
		Mnemonic: provisionTestMnemonic,
	})

	got := envSeenByGlcli(t, envFile)
	for _, k := range []string{"GL_NOBODY_CRT", "GL_NOBODY_KEY"} {
		if v, ok := got[k]; ok {
			t.Fatalf("%s reached glcli (%q) although its file is missing", k, v)
		}
	}
	if n := strings.Count(logs.String(), "ignoring the developer certificate"); n != 1 {
		t.Fatalf("expected exactly one warning, got %d", n)
	}
}

func TestEnsureProvisionedUnreadableCertIsIgnored(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("file permissions do not apply to root")
	}
	bin, envFile := captureEnvGlcli(t)
	crt := nobodyTestFile(t, "client.crt")
	key := nobodyTestFile(t, "client-key.pem")
	if err := os.Chmod(key, 0o000); err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, credentialsFileName), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, _, _ = EnsureProvisioned(context.Background(), ProvisionOptions{
		DataDir: dataDir, Network: "bitcoin", GlcliPath: bin,
		NobodyCrt: crt, NobodyKey: key, Mnemonic: provisionTestMnemonic,
	})

	got := envSeenByGlcli(t, envFile)
	if _, ok := got["GL_NOBODY_CRT"]; ok {
		t.Fatal("a certificate without its key must not reach glcli")
	}
}

func TestEnsureProvisionedUsableCertReachesGlcliAndDoesNotWarn(t *testing.T) {
	logs := captureLogs(t)
	bin, envFile := captureEnvGlcli(t)
	crt := nobodyTestFile(t, "client.crt")
	key := nobodyTestFile(t, "client-key.pem")

	_, _, _ = EnsureProvisioned(context.Background(), ProvisionOptions{
		DataDir: t.TempDir(), Network: "bitcoin", GlcliPath: bin,
		NobodyCrt: crt, NobodyKey: key, Mnemonic: provisionTestMnemonic,
	})

	got := envSeenByGlcli(t, envFile)
	if got["GL_NOBODY_CRT"] != crt || got["GL_NOBODY_KEY"] != key {
		t.Fatal("the usable certificate pair was not passed to glcli")
	}
	if strings.Contains(logs.String(), "ignoring the developer certificate") {
		t.Fatal("unexpected warning for a usable certificate")
	}
}
