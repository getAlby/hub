package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/getAlby/hub/events"
	"github.com/getAlby/hub/lnclient/greenlight"
	"github.com/getAlby/hub/logger"
)

func (svc *service) StopApp() error {
	// do not allow stopping while a start or stop is already in progress
	return svc.WithStartLock(func() error {
		// Even when the app is already stopped, retry any pending Greenlight
		// seed cleanup before reporting that there is nothing to stop.
		if svc.lnClient == nil {
			if cleanupErr := svc.stopGreenlightSigner(); cleanupErr != nil {
				return errors.Join(ErrAppNotStarted, cleanupErr)
			}
			return ErrAppNotStarted
		}
		return svc.stopAppInternal()
	})
}

// stopGreenlightSigner stops the supervised signer (when present) and shreds
// the seed from owned directories. Both the signer path and direct directory
// paths run so one failure cannot hide another. Pending ownership survives
// until every cleanup step succeeds.
func (svc *service) stopGreenlightSigner() error {
	var errs []error
	dirs := []string{}
	if svc.glCleanupDir != "" {
		dirs = append(dirs, svc.glCleanupDir)
	}
	if svc.glSignerDir != "" && filepath.Clean(svc.glSignerDir) != filepath.Clean(svc.glCleanupDir) {
		dirs = append(dirs, svc.glSignerDir)
	}
	glcliPath := svc.glcliBinary()
	reaped := map[string]string{}
	for _, dir := range dirs {
		if err := reapGreenlightSigner(dir, glcliPath); err != nil {
			errs = append(errs, err)
			continue
		}
		reaped[filepath.Clean(dir)] = dir
	}
	if svc.glSigner != nil {
		signerDir := svc.glSigner.dataDirPath()
		if signerDir != "" && reaped[filepath.Clean(signerDir)] != "" {
			errs = append(errs, svc.glSigner.StopWithError())
		} else {
			errs = append(errs, svc.glSigner.StopProcess())
		}
	}
	for _, dir := range reaped {
		errs = append(errs, greenlight.ShredSeedFile(dir))
	}
	err := errors.Join(errs...)
	if err == nil {
		svc.glSignerDir = ""
		svc.glCleanupDir = ""
		return nil
	}
	if svc.glCleanupDir == "" && svc.glSignerDir != "" {
		svc.glCleanupDir = svc.glSignerDir
	}
	return err
}

func (svc *service) glcliBinary() string {
	if svc.glSigner != nil {
		// Only an explicit configured path is identity. Never guess from PATH.
		if p := svc.glSigner.configuredGlcli(); p != "" {
			return p
		}
	}
	if svc.cfg != nil {
		if p := svc.cfg.GetEnv().GreenlightGlcliPath; p != "" {
			return p
		}
	}
	if p := os.Getenv("GREENLIGHT_GLCLI_PATH"); p != "" {
		return p
	}
	return ""
}

// stopAppInternal must be called while holding the start lock
func (svc *service) stopAppInternal() error {
	var errs []error
	if err := svc.stopGreenlightSigner(); err != nil {
		errs = append(errs, err)
	}
	if svc.appCancelFn != nil {
		logger.Logger.Info("Stopping app...")
		svc.appCancelFn()
		svc.wg.Wait()
		logger.Logger.Info("app stopped")
	}
	return errors.Join(errs...)
}

func (svc *service) stopLNClient() {
	svc.lnClientShuttingDown.Store(true)
	defer func() {
		svc.lnClientShuttingDown.Store(false)
		svc.wg.Done()
	}()

	if svc.lnClient == nil {
		return
	}
	lnClient := svc.lnClient
	svc.lnClient = nil

	logger.Logger.Info("Shutting down LN client")
	err := lnClient.Shutdown()
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to stop LN client")
		svc.eventPublisher.Publish(&events.Event{
			Event: "nwc_node_stop_failed",
			Properties: map[string]interface{}{
				"error": fmt.Sprintf("%v", err),
			},
		})
		return
	}
	logger.Logger.Info("Publishing node shutdown event")
	svc.eventPublisher.Publish(&events.Event{
		Event: "nwc_node_stopped",
	})
	logger.Logger.Info("LNClient stopped successfully")
}
