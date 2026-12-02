package service

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/getAlby/hub/config"
	test_db "github.com/getAlby/hub/tests/db"
)

func TestPreconfiguredGreenlightFailurePreservesExistingSeed(t *testing.T) {
	workDir := t.TempDir()
	signerDir := filepath.Join(workDir, "signer")
	if err := os.MkdirAll(signerDir, 0o700); err != nil {
		t.Fatal(err)
	}
	seedPath := filepath.Join(signerDir, "hsm_secret")
	if err := os.WriteFile(seedPath, make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}

	gormDB, err := test_db.NewDB(t)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { test_db.CloseDB(gormDB) })
	cfg, err := config.NewConfig(&config.AppConfig{
		Workdir:                 workDir,
		DatabaseUri:             test_db.GetTestDatabaseURI(),
		GreenlightSignerDataDir: signerDir,
	}, gormDB)
	if err != nil {
		t.Fatal(err)
	}
	svc := &service{cfg: cfg}

	if _, err := svc.launchGreenlight(context.Background(), ""); err == nil {
		t.Fatal("preconfigured Greenlight without credentials must fail")
	}
	if svc.glSignerDir != "" {
		t.Fatal("a preconfigured failure must not claim ownership of the seed")
	}
	if err := cleanupFailedStart(svc); err != nil {
		t.Fatalf("cleanup must leave a pre-existing seed untouched: %v", err)
	}
	if _, err := os.Stat(seedPath); err != nil {
		t.Fatalf("pre-existing hsm_secret was removed: %v", err)
	}
}

func TestPreconfiguredSignerStartFailurePreservesSeed(t *testing.T) {
	workDir := t.TempDir()
	signerDir := filepath.Join(workDir, "signer")
	if err := os.MkdirAll(signerDir, 0o700); err != nil {
		t.Fatal(err)
	}
	seedPath := filepath.Join(signerDir, "hsm_secret")
	if err := os.WriteFile(seedPath, make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(workDir, "glcli")
	body := "#!/bin/sh\n" +
		"if [ \"$1\" = signer ] && [ \"$2\" = run ] && [ \"$3\" = --help ]; then echo '--backup-path'; exit 0; fi\n" +
		"for a in \"$@\"; do if [ \"$a\" = --help ]; then echo '--backup-path'; exit 0; fi; done\n" +
		"exit 1\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	creds := filepath.Join(workDir, "creds")
	if err := os.MkdirAll(creds, 0o700); err != nil {
		t.Fatal(err)
	}
	gormDB, err := test_db.NewDB(t)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { test_db.CloseDB(gormDB) })
	cfg, err := config.NewConfig(&config.AppConfig{
		Workdir:                 workDir,
		DatabaseUri:             test_db.GetTestDatabaseURI(),
		Network:                 "regtest",
		GreenlightSignerDataDir: signerDir,
		GreenlightCredsPath:     creds,
		GreenlightNodeURI:       "127.0.0.1:1",
		GreenlightGlcliPath:     script,
	}, gormDB)
	if err != nil {
		t.Fatal(err)
	}
	svc := &service{cfg: cfg}

	if _, err := svc.launchGreenlight(context.Background(), ""); err == nil {
		t.Fatal("signer start failure must fail the launch")
	}
	if err := cleanupFailedStart(svc); err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}
	if _, err := os.Stat(seedPath); err != nil {
		t.Fatalf("preconfigured seed was destroyed by a failed signer start: %v", err)
	}
}

func TestPreconfiguredFailureKeepsPendingCleanup(t *testing.T) {
	workDir := t.TempDir()
	signerDir := filepath.Join(workDir, "signer")
	if err := os.MkdirAll(signerDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(signerDir, "hsm_secret"), make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	gormDB, err := test_db.NewDB(t)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { test_db.CloseDB(gormDB) })
	cfg, err := config.NewConfig(&config.AppConfig{
		Workdir:                 workDir,
		DatabaseUri:             test_db.GetTestDatabaseURI(),
		GreenlightSignerDataDir: signerDir,
	}, gormDB)
	if err != nil {
		t.Fatal(err)
	}
	svc := &service{cfg: cfg, glCleanupDir: signerDir}

	if _, err := svc.launchGreenlight(context.Background(), ""); err == nil {
		t.Fatal("preconfigured Greenlight without credentials must fail")
	}
	if svc.glCleanupDir != signerDir {
		t.Fatal("launch discarded pending seed cleanup ownership")
	}
}
