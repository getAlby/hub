package api

import "testing"

func TestRequireGreenlightCertForSetup(t *testing.T) {
	if err := requireGreenlightCertForSetup("GREENLIGHT", "", ""); err == nil {
		t.Fatal("Greenlight setup must reject a missing developer certificate")
	}
	if err := requireGreenlightCertForSetup("GREENLIGHT", "", "key"); err == nil {
		t.Fatal("Greenlight setup must reject a missing developer certificate key")
	}
	if err := requireGreenlightCertForSetup("GREENLIGHT", "cert", "key"); err != nil {
		t.Fatalf("valid certificate pair should pass: %v", err)
	}
	if err := requireGreenlightCertForSetup("LDK", "", ""); err != nil {
		t.Fatalf("non-Greenlight backends must not require a certificate: %v", err)
	}
}
