package greenlight

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeExec(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
}

// Regression: provisioning and the signer fell back to a hardcoded
// /root/.cargo/bin/glcli even when GREENLIGHT_GLCLI_PATH pointed elsewhere
// (or was wrong), so a different binary than the pinned one could run
// against the plaintext hsm_secret.
func TestGlcliConfiguredPathFailsClosed(t *testing.T) {
	dir := t.TempDir()
	onPath := filepath.Join(dir, "path", "glcli")
	writeExec(t, onPath)
	t.Setenv("PATH", filepath.Dir(onPath))
	t.Setenv("GREENLIGHT_GLCLI_PATH", "")
	_, err := ResolveGlcli(filepath.Join(dir, "missing", "glcli"))
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("a missing configured glcli must fail, got %v", err)
	}
}

func TestGlcliEnvPathIsHonoured(t *testing.T) {
	dir := t.TempDir()
	envBin := filepath.Join(dir, "env", "glcli")
	writeExec(t, envBin)
	onPath := filepath.Join(dir, "path", "glcli")
	writeExec(t, onPath)
	t.Setenv("PATH", filepath.Dir(onPath))
	t.Setenv("GREENLIGHT_GLCLI_PATH", envBin)
	got, err := ResolveGlcli("")
	if err != nil || got != envBin {
		t.Fatalf("want env path %s, got %s %v", envBin, got, err)
	}
	t.Setenv("GREENLIGHT_GLCLI_PATH", filepath.Join(dir, "nope"))
	if _, err := ResolveGlcli(""); err == nil {
		t.Fatal("a wrong GREENLIGHT_GLCLI_PATH must fail closed, not fall back to PATH")
	}
}

func TestGlcliUnconfiguredUsesPathThenHomeCargo(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	t.Setenv("HOME", home)
	t.Setenv("GREENLIGHT_GLCLI_PATH", "")
	t.Setenv("PATH", filepath.Join(dir, "empty"))
	cargo := filepath.Join(home, ".cargo", "bin", "glcli")
	writeExec(t, cargo)
	got, err := ResolveGlcli("")
	if err != nil || got != cargo {
		t.Fatalf("want %s, got %s %v", cargo, got, err)
	}
	onPath := filepath.Join(dir, "path", "glcli")
	writeExec(t, onPath)
	t.Setenv("PATH", filepath.Dir(onPath))
	if got, _ := ResolveGlcli(""); got != onPath {
		t.Fatalf("PATH must win when nothing is configured, got %s", got)
	}
}
