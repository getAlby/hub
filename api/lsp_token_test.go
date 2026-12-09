package api

import "testing"

func TestLSPOrderToken(t *testing.T) {
	tag := "v1.24.8+gl-e31f8165"

	// Olympus rejects '+' as InvalidTokenFormatInCreateOrderRequest and
	// rejects a made-up UUID as an unrecognized coupon. An empty token is valid.
	if got := lspOrderToken("olympus", tag); got != "" {
		t.Fatalf("olympus token %q must be empty; a plus sign or invented coupon is rejected", got)
	}
	if got := lspOrderToken("lnserver", tag); got != "AlbyHub/"+tag {
		t.Fatalf("lnserver token = %q, want the 0-conf client tag", got)
	}
	if got := lspOrderToken("flashsats", tag); got != "AlbyHub/"+tag {
		t.Fatalf("flashsats token = %q, want the 0-conf client tag", got)
	}
	if got := lspOrderToken("megalith", tag); got != "" {
		t.Fatalf("megalith token = %q, want empty", got)
	}
	if got := lspOrderToken("bhodl", tag); got != "" {
		t.Fatalf("bhodl token = %q, want empty", got)
	}
}
