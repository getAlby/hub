package api

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/require"

	"github.com/getAlby/hub/config"
	"github.com/getAlby/hub/logger"
	test_db "github.com/getAlby/hub/tests/db"
	"github.com/getAlby/hub/tests/mocks"
)

type finalWriteFailureWriter struct {
	err       error
	writes    int
	allowUpTo int
}

func (w *finalWriteFailureWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.writes > w.allowUpTo {
		return 0, w.err
	}
	return len(p), nil
}
func (w *finalWriteFailureWriter) Close() error { return nil }

func TestCreateBackupReportsFinalCipherWriteFailure(t *testing.T) {
	logger.Init(strconv.Itoa(int(logrus.DebugLevel)))
	workDir := t.TempDir()
	storageDir := filepath.Join(workDir, "node-storage")
	require.NoError(t, os.MkdirAll(storageDir, 0o700))

	gormDB, err := test_db.NewDB(t)
	require.NoError(t, err)
	t.Cleanup(func() { test_db.CloseDB(gormDB) })
	cfg, err := config.NewConfig(&config.AppConfig{
		Workdir:     workDir,
		DatabaseUri: test_db.GetTestDatabaseURI(),
	}, gormDB)
	require.NoError(t, err)
	password := "final-close-test"
	require.NoError(t, cfg.SaveUnlockPasswordCheck(password))

	lnClient := mocks.NewMockLNClient(t)
	lnClient.On("GetStorageDir").Return(storageDir, nil)
	lnClient.On("ResetRouter", "ALL").Return(nil)
	svc := mocks.NewMockService(t)
	svc.On("GetLNClient").Return(lnClient)
	svc.On("StopApp").Return(nil)
	albyOAuthSvc := mocks.NewMockAlbyOAuthService(t)
	albyOAuthSvc.On("RemoveOAuthAccessToken").Return(nil)
	api := &api{db: gormDB, cfg: cfg, svc: svc, albyOAuthSvc: albyOAuthSvc}

	writeErr := errors.New("disk full during final archive write")
	err = api.CreateBackup(password, &finalWriteFailureWriter{err: writeErr, allowUpTo: 2})
	require.ErrorContains(t, err, writeErr.Error())
}
