//go:build !linux

package greenlight

import (
	"context"
	"time"

	"github.com/getAlby/hub/events"
)

// The signer supervisor needs Linux process control (process groups, procfs).
// On every other OS it is a stub that fails with errLinuxOnly, so the hub still
// builds and runs there with the Greenlight backend unavailable.

type GreenlightSignerService struct{}

func NewGreenlightSignerService() *GreenlightSignerService { return &GreenlightSignerService{} }

func (s *GreenlightSignerService) Start(context.Context, string, string, string, string, events.EventPublisher) error {
	return errLinuxOnly
}

func (s *GreenlightSignerService) StopProcess() error { return nil }

func (s *GreenlightSignerService) Status() SignerStatus {
	return SignerStatus{LastError: errLinuxOnly.Error()}
}

func (s *GreenlightSignerService) LastError() string { return errLinuxOnly.Error() }

func waitForSignerRunning(*GreenlightSignerService, time.Duration) bool { return false }

func reapGreenlightSigner(string, string) error { return nil }
