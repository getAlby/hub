//go:build linux

package greenlight

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// L2: when the signer exited right after spawn, the error was built from
// the whole (append-only, multi-run) signer.log cut to its first 4 KiB, so
// it showed stale lines from old runs instead of why this spawn died.
func TestL2_SignerExitErrorShowsThisSpawnsOutput(t *testing.T) {
	script := "#!/bin/sh\n" +
		"for a in \"$@\"; do\n" +
		"  if [ \"$a\" = --help ]; then echo 'Usage: glcli signer run --backup-path <BACKUP_PATH>'; exit 0; fi\n" +
		"  if [ \"$a\" = --version ]; then echo 'gl-cli test'; exit 0; fi\n" +
		"done\n" +
		"echo 'secret key: deadbeef'\n" +
		"echo 'legal winner thank year wave sausage worth useful legal winner thank yellow'\n" +
		"echo 'FATAL: this spawn failed: device certificate rejected'\n" +
		"exit 3\n"
	bin := filepath.Join(t.TempDir(), "glcli")
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	old := strings.Repeat("INFO old run: everything fine\n", 1000)
	if err := os.WriteFile(filepath.Join(dataDir, "signer.log"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewGreenlightSignerService()
	s.dataDir = dataDir
	s.network = "testnet"
	s.glcli = bin
	s.pidPath = filepath.Join(dataDir, "signer.pid")
	err := s.spawn()
	defer s.killSigner()
	if err == nil {
		t.Fatal("expected immediate-exit error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "this spawn failed") {
		t.Fatalf("error does not show this spawn's output: %q", msg)
	}
	if strings.Contains(msg, "old run") {
		t.Fatalf("error shows stale lines from previous runs: %q", msg)
	}
	if strings.Contains(msg, "deadbeef") || strings.Contains(msg, "sausage") {
		t.Fatalf("secret leaked in signer error: %q", msg)
	}
}
