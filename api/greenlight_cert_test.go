package api

import (
	"archive/zip"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	crand "crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/getAlby/hub/config"
	"github.com/getAlby/hub/logger"
	test_db "github.com/getAlby/hub/tests/db"
)

func greenlightCertZip(t *testing.T, extraFile bool) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), crand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(crand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}, &x509.Certificate{SerialNumber: big.NewInt(1)}, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	crt := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	priv := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range map[string][]byte{"client.crt": crt, "client-key.pem": priv} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if extraFile {
		w, err := zw.Create("extra.txt")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte("extra"))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestParseGreenlightDeveloperCertZip(t *testing.T) {
	crt, key, err := parseGreenlightDeveloperCertZip(greenlightCertZip(t, false))
	if err != nil {
		t.Fatalf("valid zip rejected: %v", err)
	}
	if crt == "" || key == "" {
		t.Fatal("expected PEM contents")
	}
	if _, _, err := parseGreenlightDeveloperCertZip(greenlightCertZip(t, true)); err == nil {
		t.Fatal("extra file must be rejected")
	}
}

func TestStartGreenlightCertUploadRejectedAfterSetup(t *testing.T) {
	logger.Init("4")
	gormDB, err := test_db.NewDB(t)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { test_db.CloseDB(gormDB) })
	cfg, err := config.NewConfig(&config.AppConfig{
		Workdir: t.TempDir(), DatabaseUri: test_db.GetTestDatabaseURI(),
	}, gormDB)
	if err != nil {
		t.Fatal(err)
	}
	api := &api{cfg: cfg}
	if err := api.cfg.SetUpdate("NodeLastStartTime", "1", ""); err != nil {
		t.Fatal(err)
	}

	err = api.StartGreenlightCertUpload("password", bytes.NewReader(greenlightCertZip(t, false)))
	if err == nil {
		t.Fatal("certificate upload must be rejected after setup")
	}
}

func newLocalCertTestAPI(t *testing.T, zipPath string) *api {
	t.Helper()
	logger.Init("4")
	gormDB, err := test_db.NewDB(t)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { test_db.CloseDB(gormDB) })
	cfg, err := config.NewConfig(&config.AppConfig{
		Workdir: t.TempDir(), DatabaseUri: test_db.GetTestDatabaseURI(),
		GreenlightCertZipPath: zipPath,
	}, gormDB)
	if err != nil {
		t.Fatal(err)
	}
	return &api{cfg: cfg}
}

func TestGreenlightCertFromLocalFileStoresAndShredsFile(t *testing.T) {
	zipPath := filepath.Join(t.TempDir(), "certs.zip")
	if err := os.WriteFile(zipPath, greenlightCertZip(t, false), 0o600); err != nil {
		t.Fatal(err)
	}
	a := newLocalCertTestAPI(t, zipPath)

	if st := a.GetGreenlightCertStatus(); !st.LocalCertAvailable {
		t.Fatal("local certificate should be offered")
	}
	if err := a.StartGreenlightCertFromLocalFile("password"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(zipPath); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("local certificate file was not deleted after it was stored")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st := a.GetGreenlightCertStatus(); st.Stage != "ready" || st.LocalCertAvailable {
		t.Fatalf("unexpected status after store: %+v", st)
	}
	crt, _ := a.cfg.Get("GreenlightNobodyCrt", "password")
	key, _ := a.cfg.Get("GreenlightNobodyKey", "password")
	if crt == "" || key == "" {
		t.Fatal("certificate and key must be stored encrypted")
	}
}

func TestGreenlightCertFromLocalFileRejectsBadZipAndKeepsFile(t *testing.T) {
	zipPath := filepath.Join(t.TempDir(), "certs.zip")
	if err := os.WriteFile(zipPath, greenlightCertZip(t, true), 0o600); err != nil {
		t.Fatal(err)
	}
	a := newLocalCertTestAPI(t, zipPath)
	if err := a.StartGreenlightCertFromLocalFile("password"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for a.GetGreenlightCertStatus().Stage != "failed" {
		if time.Now().After(deadline) {
			t.Fatal("invalid zip must fail validation")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(zipPath); err != nil {
		t.Fatal("file must be kept when validation fails")
	}
}

func TestGreenlightCertLocalFileUnavailableCases(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.zip")
	if err := os.WriteFile(real, greenlightCertZip(t, false), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.zip")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"unset": "", "missing": filepath.Join(dir, "none.zip"), "symlink": link} {
		a := newLocalCertTestAPI(t, path)
		if a.GetGreenlightCertStatus().LocalCertAvailable {
			t.Fatalf("%s: must not be offered", name)
		}
		if err := a.StartGreenlightCertFromLocalFile("password"); err == nil {
			t.Fatalf("%s: must be rejected", name)
		}
	}
}
