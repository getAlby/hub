package service

import "testing"

func TestProductGreenlightRequiresPinnedGlcliHash(t *testing.T) {
	if err := requireProductGlcliPin(true, ""); err == nil {
		t.Fatal("product Greenlight must reject an empty glcli hash pin")
	}
	if err := requireProductGlcliPin(true, "  "); err == nil {
		t.Fatal("product Greenlight must reject a whitespace glcli hash pin")
	}
	if err := requireProductGlcliPin(true, "abc123"); err != nil {
		t.Fatalf("valid pin should pass: %v", err)
	}
	if err := requireProductGlcliPin(false, ""); err != nil {
		t.Fatalf("dev harness should allow an unpinned glcli: %v", err)
	}
}
