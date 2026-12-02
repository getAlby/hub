package service

import (
	"errors"
	"testing"

	"github.com/getAlby/hub/config"
)

func TestFailSetupCheckOnlyQueriesGreenlight(t *testing.T) {
	probeErr := errors.New("hosted node unreachable")
	called := false
	setupCompleted := func() (bool, error) {
		called = true
		return false, nil
	}

	failed, err := shouldFailSetupOnNodeInfoError(config.CLNBackendType, probeErr, setupCompleted)
	if err != nil || failed {
		t.Fatalf("non-Greenlight backend must preserve degraded boot, failed=%v err=%v", failed, err)
	}
	if called {
		t.Fatal("non-Greenlight backend must not read setup state")
	}

	failed, err = shouldFailSetupOnNodeInfoError(config.GreenlightBackendType, probeErr, func() (bool, error) {
		return true, nil
	})
	if err != nil || failed {
		t.Fatalf("configured Greenlight node must start degraded, failed=%v err=%v", failed, err)
	}

	failed, err = shouldFailSetupOnNodeInfoError(config.GreenlightBackendType, probeErr, func() (bool, error) {
		return false, nil
	})
	if err != nil || !failed {
		t.Fatalf("first Greenlight setup must fail, failed=%v err=%v", failed, err)
	}

	failed, err = shouldFailSetupOnNodeInfoError(config.GreenlightBackendType, probeErr, func() (bool, error) {
		return false, errors.New("db unavailable")
	})
	if err == nil || failed {
		t.Fatalf("setup-state read failure must be returned, failed=%v err=%v", failed, err)
	}
	if !errors.Is(err, probeErr) {
		t.Fatalf("setup-state error lost the original node-info failure: %v", err)
	}

	failed, err = shouldFailSetupOnNodeInfoError(config.GreenlightBackendType, nil, func() (bool, error) {
		t.Fatal("setup state must not be read without a node-info error")
		return false, nil
	})
	if err != nil || failed {
		t.Fatalf("successful node info must not fail setup, failed=%v err=%v", failed, err)
	}
}
