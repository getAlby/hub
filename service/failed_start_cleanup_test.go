package service

import (
	"os"
	"path/filepath"
	"testing"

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
	svc := &service{glSigner: signer}

	cleanupFailedStart(svc)

	if _, err := os.Stat(seedPath); !os.IsNotExist(err) {
		t.Fatal("hsm_secret survived failed-start cleanup")
	}
}
