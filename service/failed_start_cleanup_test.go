package service

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/getAlby/hub/lnclient/greenlight"
)

func TestCleanupFailedStartShredsSignerSeed(t *testing.T) {
	dataDir := t.TempDir()
	if err := greenlight.WriteSeedFile(dataDir, make([]byte, 32)); err != nil {
		t.Fatal(err)
	}
	seedPath := filepath.Join(dataDir, "hsm_secret")

	signer := NewGreenlightSignerService()
	signer.dataDir = dataDir
	svc := &service{glSigner: signer, glSignerDir: dataDir}

	if err := cleanupFailedStart(svc); err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}

	if _, err := os.Stat(seedPath); !os.IsNotExist(err) {
		t.Fatal("hsm_secret survived failed-start cleanup")
	}
}

func TestCleanupFailedStartReportsShredFailure(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dataDir, "hsm_secret"), 0o700); err != nil {
		t.Fatal(err)
	}
	signer := NewGreenlightSignerService()
	signer.dataDir = dataDir
	svc := &service{glSigner: signer, glSignerDir: dataDir}

	if err := cleanupFailedStart(svc); err == nil {
		t.Fatal("expected failed-start cleanup to report shred failure")
	}
}

func TestStartErrorIncludesCleanupFailure(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dataDir, "hsm_secret"), 0o700); err != nil {
		t.Fatal(err)
	}
	signer := NewGreenlightSignerService()
	signer.dataDir = dataDir
	svc := &service{glSigner: signer, glSignerDir: dataDir}
	startErr := errors.New("node launch failed")

	err := startErrorWithCleanup(startErr, svc)
	if !errors.Is(err, startErr) {
		t.Fatalf("original start error was lost: %v", err)
	}
	if !strings.Contains(err.Error(), "hsm_secret") {
		t.Fatalf("cleanup failure was not returned to the caller: %v", err)
	}
}

func TestCleanupFailedStartWithoutSignerReportsShredFailure(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dataDir, "hsm_secret"), 0o700); err != nil {
		t.Fatal(err)
	}
	svc := &service{glSignerDir: dataDir}
	if err := cleanupFailedStart(svc); err == nil {
		t.Fatal("expected cleanup to report a shred failure even before a signer exists")
	}
}

func TestStopGreenlightSignerPreservesEarlierShredFailure(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dataDir, "hsm_secret"), 0o700); err != nil {
		t.Fatal(err)
	}
	signer := NewGreenlightSignerService()
	signer.dataDir = dataDir
	svc := &service{glSigner: signer, glSignerDir: dataDir}

	err := svc.stopGreenlightSigner()
	if err == nil || !strings.Contains(err.Error(), "hsm_secret") {
		t.Fatalf("first shred failure was masked by the second cleanup path: %v", err)
	}
}

func TestStopAppInternalReportsShredFailure(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dataDir, "hsm_secret"), 0o700); err != nil {
		t.Fatal(err)
	}
	svc := &service{glSignerDir: dataDir}
	if err := svc.stopAppInternal(); err == nil {
		t.Fatal("normal stop must report a shred failure to the caller")
	}
}

func TestCleanupFailedStartReapsRenamedOrphanSigner(t *testing.T) {
	dataDir := t.TempDir()
	script := filepath.Join(dataDir, "gl-cli")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 300 & wait $!\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(script, "-d", dataDir, "-n", "regtest", "signer", "run")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	pid := cmd.Process.Pid
	if err := os.WriteFile(filepath.Join(dataDir, "signer.pid"), []byte(strconv.Itoa(pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	waitForStableSigner(t, dataDir, script)
	if err := os.WriteFile(filepath.Join(dataDir, "hsm_secret"), make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	signer := NewGreenlightSignerService()
	signer.glcli = script
	signer.dataDir = dataDir
	svc := &service{glSignerDir: dataDir, glSigner: signer}

	if err := cleanupFailedStart(svc); err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("orphaned signer survived failed-start cleanup")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "hsm_secret")); !os.IsNotExist(err) {
		t.Fatal("hsm_secret survived failed-start cleanup")
	}
	if svc.glSignerDir != "" || svc.glCleanupDir != "" {
		t.Fatal("successful cleanup must clear the owned signer directory")
	}
}

func TestStopAppRetriesPendingCleanup(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dataDir, "hsm_secret"), 0o700); err != nil {
		t.Fatal(err)
	}
	svc := &service{glCleanupDir: dataDir}

	err := svc.StopApp()
	if !errors.Is(err, ErrAppNotStarted) {
		t.Fatalf("expected ErrAppNotStarted, got %v", err)
	}
	if !strings.Contains(err.Error(), "hsm_secret") {
		t.Fatalf("stop did not surface the cleanup failure: %v", err)
	}
	if svc.glCleanupDir == "" {
		t.Fatal("failed cleanup ownership was discarded")
	}

	err = svc.StopApp()
	if !errors.Is(err, ErrAppNotStarted) {
		t.Fatalf("expected ErrAppNotStarted on retry, got %v", err)
	}
	if svc.glCleanupDir != "" {
		t.Fatal("successful retry did not clear pending cleanup")
	}
}
