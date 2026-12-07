package service

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"
)

func startFakeOrphanSigner(t *testing.T, name, dataDir string) (*exec.Cmd, <-chan struct{}, int, string) {
	t.Helper()
	script := filepath.Join(dataDir, name)
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 300 & wait $!\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(script, "-d", dataDir, "-n", "regtest", "signer", "run")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	pid := cmd.Process.Pid
	if err := os.WriteFile(filepath.Join(dataDir, "signer.pid"), []byte(strconv.Itoa(pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	waitForStableSigner(t, dataDir, script)
	t.Cleanup(func() {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		_ = syscall.Kill(pid, syscall.SIGKILL)
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	})
	return cmd, done, pid, script
}


// waitForStableSigner waits until the fake signer's shell is the only
// process matching the data dir. The script forks a `sleep` child; during
// fork/exec the child can briefly carry the shell's cmdline while its exe
// has already become /usr/bin/sleep, which makes identity checks fail
// nondeterministically (seen on CI).
func waitForStableSigner(t *testing.T, dataDir, glcliPath string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		procs, err := findSignerProcesses(dataDir)
		if err == nil && len(procs) == 1 && matchesExecutable(procs[0].pid, procs[0].args, glcliPath) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("fake signer process did not stabilize")
}

func TestReapOrphanKeepsPidFileWhenIdentityUnknown(t *testing.T) {
	dataDir := t.TempDir()
	_, done, _, _ := startFakeOrphanSigner(t, "gl-cli", dataDir)
	s := NewGreenlightSignerService()
	s.dataDir = dataDir
	s.pidPath = filepath.Join(dataDir, "signer.pid")

	if err := s.reapOrphan(""); err == nil {
		t.Fatal("reaping must fail closed when the signer identity is unknown")
	}
	if _, err := os.Stat(s.pidPath); err != nil {
		t.Fatalf("pid file must be retained for retry: %v", err)
	}
	select {
	case <-done:
		t.Fatal("unidentified process must not be killed")
	default:
	}
}

func TestReapOrphanKeepsPidFileOnIdentityMismatch(t *testing.T) {
	dataDir := t.TempDir()
	_, done, _, _ := startFakeOrphanSigner(t, "gl-cli", dataDir)
	s := NewGreenlightSignerService()
	s.dataDir = dataDir
	s.pidPath = filepath.Join(dataDir, "signer.pid")

	if err := s.reapOrphan(filepath.Join(dataDir, "different-glcli")); err == nil {
		t.Fatal("reaping must fail closed on executable mismatch")
	}
	if _, err := os.Stat(s.pidPath); err != nil {
		t.Fatalf("pid file must be retained for retry: %v", err)
	}
	select {
	case <-done:
		t.Fatal("mismatched process must not be killed")
	default:
	}
}

func TestReapOrphanKillsRenamedBinaryAndConfirmsDeath(t *testing.T) {
	dataDir := t.TempDir()
	_, done, _, script := startFakeOrphanSigner(t, "gl-cli", dataDir)
	s := NewGreenlightSignerService()
	s.dataDir = dataDir
	s.pidPath = filepath.Join(dataDir, "signer.pid")

	if err := s.reapOrphan(script); err != nil {
		t.Fatalf("renamed signer was not reaped: %v", err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("renamed orphan signer survived reaping")
	}
	if _, err := os.Stat(s.pidPath); !os.IsNotExist(err) {
		t.Fatal("pid file survived successful reaping")
	}
}

func TestStopGreenlightSignerRetainsOwnershipWhenReapFails(t *testing.T) {
	dataDir := t.TempDir()
	_, done, _, _ := startFakeOrphanSigner(t, "gl-cli", dataDir)
	if err := os.WriteFile(filepath.Join(dataDir, "hsm_secret"), make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := &service{glSignerDir: dataDir, glCleanupDir: dataDir}

	if err := svc.stopGreenlightSigner(); err == nil {
		t.Fatal("cleanup must report an unreaped orphan")
	}
	if svc.glCleanupDir != dataDir {
		t.Fatal("failed reaping must retain pending cleanup ownership")
	}
	select {
	case <-done:
		t.Fatal("unidentified orphan was killed")
	default:
	}

	// Once the process is gone, the same cleanup path must finish and release
	// the pending ownership.
	_ = syscall.Kill(-mustPid(t, dataDir), syscall.SIGKILL)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("test orphan did not exit")
	}
	if err := svc.stopGreenlightSigner(); err != nil {
		t.Fatalf("retry after orphan death failed: %v", err)
	}
	if svc.glCleanupDir != "" {
		t.Fatal("successful retry did not clear pending ownership")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "hsm_secret")); err == nil {
		t.Fatal("seed survived a confirmed-dead cleanup")
	}
}

func TestGlcliBinaryDoesNotGuess(t *testing.T) {
	t.Setenv("GREENLIGHT_GLCLI_PATH", "")
	svc := &service{}
	if got := svc.glcliBinary(); got != "" {
		t.Fatalf("cleanup guessed glcli %q from PATH", got)
	}
}

func TestStopDoesNotShredWhenOrphanUnverified(t *testing.T) {
	dataDir := t.TempDir()
	_, done, _, _ := startFakeOrphanSigner(t, "gl-cli", dataDir)
	seed := filepath.Join(dataDir, "hsm_secret")
	if err := os.WriteFile(seed, make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := &service{glSignerDir: dataDir, glCleanupDir: dataDir}

	if err := svc.stopGreenlightSigner(); err == nil {
		t.Fatal("unverified orphan must fail cleanup")
	}
	if _, err := os.Stat(seed); err != nil {
		t.Fatal("cleanup shredded the seed without confirming the signer was dead")
	}
	select {
	case <-done:
		t.Fatal("unverified orphan was killed")
	default:
	}
}

func TestCleanupDoesNotShredUnownedSignerSeed(t *testing.T) {
	dataDir := t.TempDir()
	seed := filepath.Join(dataDir, "hsm_secret")
	if err := os.WriteFile(seed, make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	signer := NewGreenlightSignerService()
	signer.dataDir = dataDir
	svc := &service{glSigner: signer}

	if err := cleanupFailedStart(svc); err != nil {
		t.Fatalf("cleanup of an unowned signer failed: %v", err)
	}
	if _, err := os.Stat(seed); err != nil {
		t.Fatal("failed start shredded a signer seed the hub does not own")
	}
}

func mustPid(t *testing.T, dataDir string) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dataDir, "signer.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(data))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

func TestStoppedSignerStatus(t *testing.T) {
	signer := NewGreenlightSignerService()
	if err := signer.StopWithError(); err != nil {
		t.Fatalf("stop failed: %v", err)
	}
	if status := signer.Status(); status.Running {
		t.Fatal("stopped signer reported running")
	}
}

func TestSignerStatusConcurrentWithStop(t *testing.T) {
	signer := NewGreenlightSignerService()
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 500; j++ {
				_ = signer.Status()
				_ = signer.LastError()
				_ = signer.IsRunning()
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = signer.StopWithError()
	}()
	wg.Wait()
}

func TestGlcliAccessIsSynchronized(t *testing.T) {
	s := NewGreenlightSignerService()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 500; i++ {
			s.mu.Lock()
			s.glcli = "/bin/true"
			s.mu.Unlock()
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 500; i++ {
			_ = s.configuredGlcli()
			_, _ = s.resolveBinary()
		}
	}()
	wg.Wait()
}

func TestCleanupMalformedPidWithLiveOrphanFailsClosed(t *testing.T) {
	dataDir := t.TempDir()
	_, done, _, _ := startFakeOrphanSigner(t, "gl-cli", dataDir)
	if err := os.WriteFile(filepath.Join(dataDir, "signer.pid"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	seed := filepath.Join(dataDir, "hsm_secret")
	if err := os.WriteFile(seed, make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := &service{glSignerDir: dataDir}

	if err := cleanupFailedStart(svc); err == nil {
		t.Fatal("a malformed pid file must not prove the orphan is gone")
	}
	if _, err := os.Stat(seed); err != nil {
		t.Fatal("cleanup shredded the seed while the orphan was still alive")
	}
	select {
	case <-done:
		t.Fatal("unidentified orphan was killed")
	default:
	}
}

func TestCleanupMalformedPidWithoutOrphanSucceeds(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, "signer.pid"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	seed := filepath.Join(dataDir, "hsm_secret")
	if err := os.WriteFile(seed, make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := &service{glSignerDir: dataDir}

	if err := cleanupFailedStart(svc); err != nil {
		t.Fatalf("cleanup with a proven-absent orphan failed: %v", err)
	}
	if _, err := os.Stat(seed); !os.IsNotExist(err) {
		t.Fatal("seed survived a cleanup with no signer process")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "signer.pid")); !os.IsNotExist(err) {
		t.Fatal("malformed pid file was not removed after proving no orphan exists")
	}
}

func TestCleanupFindsOrphanWithoutPidFile(t *testing.T) {
	dataDir := t.TempDir()
	_, done, _, script := startFakeOrphanSigner(t, "gl-cli", dataDir)
	if err := os.Remove(filepath.Join(dataDir, "signer.pid")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GREENLIGHT_GLCLI_PATH", script)
	seed := filepath.Join(dataDir, "hsm_secret")
	if err := os.WriteFile(seed, make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := &service{glSignerDir: dataDir}

	if err := cleanupFailedStart(svc); err != nil {
		t.Fatalf("cleanup did not find the orphan without a pid file: %v", err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("orphan without a pid file survived cleanup")
	}
	if _, err := os.Stat(seed); !os.IsNotExist(err) {
		t.Fatal("seed survived a confirmed-dead orphan cleanup")
	}
}

func TestClaimRunningSignerOwnershipIgnoresStaleSigner(t *testing.T) {
	signer := NewGreenlightSignerService()
	signer.dataDir = t.TempDir()
	svc := &service{glSigner: signer}

	svc.claimRunningSignerOwnership()
	if svc.glSignerDir != "" {
		t.Fatal("an unrelated successful start claimed a stale signer directory")
	}
}

func TestClaimRunningSignerOwnershipUsesCurrentLaunch(t *testing.T) {
	signer := NewGreenlightSignerService()
	signer.dataDir = t.TempDir()
	launchDir := t.TempDir()
	svc := &service{glSigner: signer, glSignerLaunchDir: launchDir}

	svc.claimRunningSignerOwnership()
	if svc.glSignerDir != launchDir {
		t.Fatalf("claimed %q, want current launch dir %q", svc.glSignerDir, launchDir)
	}
}

func TestBeginGreenlightLaunchClearsStaleLaunchDir(t *testing.T) {
	svc := &service{glSignerLaunchDir: t.TempDir()}
	svc.beginGreenlightLaunch()
	if svc.glSignerLaunchDir != "" {
		t.Fatal("new launch inherited a stale signer launch dir")
	}
}
