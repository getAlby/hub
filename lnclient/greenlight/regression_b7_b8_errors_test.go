package greenlight

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/getAlby/hub/lnclient"
)

// Regression B7 (live testnet): a dust withdraw failed with an error that
// embedded the full raw signed transaction.
func TestB7WithdrawErrorRedactsRawTransaction(t *testing.T) {
	node := newMockNode()
	rawTx := strings.Repeat("02000000000101", 30) // > 100 hex chars
	node.withdrawErr = status.Error(codes.Unknown, "Error code -1: Error broadcasting transaction: dust, tx with dust output must be 0-fee. Unsent tx discarded "+rawTx)
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	_, err := svc.RedeemOnchainFunds(svc.ctx, "tb1qexample", 100, nil, false)
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), rawTx[:100]) {
		t.Fatalf("raw tx leaked: %s", err)
	}
	if !strings.Contains(err.Error(), "dust") || !strings.Contains(err.Error(), "[raw tx redacted]") {
		t.Fatalf("reason must stay readable: %s", err)
	}
	if strings.Contains(err.Error(), "outcome unknown") {
		t.Fatal("a node-side refusal is not ambiguous")
	}
}

func TestB7SanitizeKeepsTxidsAndStatusCode(t *testing.T) {
	txid := strings.Repeat("ab", 32)
	e := sanitizeNodeError(status.Error(codes.Unavailable, "lost reply for "+txid+" "+strings.Repeat("cd", 80)))
	if !strings.Contains(e.Error(), txid) {
		t.Fatal("a 64-char txid must be kept")
	}
	if status.Code(e) != codes.Unavailable || !isNodeUnreachable(e) {
		t.Fatal("status code must survive sanitizing")
	}
	if sanitizeNodeError(nil) != nil {
		t.Fatal("nil stays nil")
	}
	psbt := "cHNidP8B" + strings.Repeat("AAAA", 60)
	if strings.Contains(sanitizeNodeError(errors.New("bad psbt "+psbt)).Error(), psbt) {
		t.Fatal("psbt must be redacted")
	}
}

// A lost reply after the node broadcast must not read as a plain failure:
// the user would retry and pay twice.
func TestWithdrawTransportErrorIsReportedAmbiguous(t *testing.T) {
	node := newMockNode()
	node.withdrawErr = status.Error(codes.DeadlineExceeded, "context deadline exceeded")
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	_, err := svc.RedeemOnchainFunds(svc.ctx, "tb1qexample", 10_000, nil, false)
	if err == nil || !strings.Contains(err.Error(), "outcome unknown") {
		t.Fatalf("expected ambiguous error, got %v", err)
	}
}

// Regression B8 (live testnet): 1,500 msat was shown as "1 sats".
func TestB8FmtSatsKeepsMsatPrecision(t *testing.T) {
	cases := map[int64]string{1500: "1.5 sats", 1000: "1 sats", 2501000: "2501 sats", 1: "0.001 sats", 0: "0 sats", -1500: "-1.5 sats", 1230: "1.23 sats"}
	for in, want := range cases {
		if got := fmtSats(in); got != want {
			t.Errorf("fmtSats(%d) = %q want %q", in, got, want)
		}
	}
	if fmtSats(uint64(1500)) != "1.5 sats" {
		t.Error("uint64 form")
	}
}

func TestB8JitErrorShowsExactAmount(t *testing.T) {
	node := newMockNode()
	zero := uint64(0)
	node.receivable = &zero
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	_, err := svc.MakeInvoice(svc.ctx, 1500, "x", "", 0, nil)
	if err == nil {
		t.Fatal("expected refusal above inbound")
	}
	if strings.Contains(err.Error(), "1 sats") || !strings.Contains(err.Error(), "1.5 sats") {
		t.Fatalf("amount must not be truncated: %s", err)
	}
}

// Live testnet: connecting to an unreachable host held the caller 112 s.
func TestConnectPeerIsBounded(t *testing.T) {
	old := connectPeerTimeout
	connectPeerTimeout = 200 * time.Millisecond
	defer func() { connectPeerTimeout = old }()
	node := newMockNode()
	node.connectBlock = true
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	start := time.Now()
	err := svc.ConnectPeer(ctx, &lnclient.ConnectPeerRequest{Pubkey: "02f1d2e5f1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d", Address: "192.0.2.1", Port: 9735})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout error, got %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("connect not bounded: %s", time.Since(start))
	}
}

// O1: RedeemOnchainFunds multiplied a uint64 sat amount by 1000 without a
// bound; 18,446,744,073,709,552 sats wraps around and a far smaller sum is withdrawn.
func TestO1_WithdrawAmountOverflowRejected(t *testing.T) {
	node := newMockNode()
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	for _, amt := range []uint64{0, 18_446_744_073_709_552, 21_000_000*100_000_000 + 1} {
		if _, err := svc.RedeemOnchainFunds(context.Background(), "bc1qmockaddress0001", amt, nil, false); err == nil {
			t.Errorf("amount %d sats accepted", amt)
		}
	}
	node.mu.Lock()
	calls := node.withdrawCalls
	node.mu.Unlock()
	if calls != 0 {
		t.Fatalf("withdraw RPC reached the node %d times for invalid amounts", calls)
	}
}

// B8b (live testnet): the LSP's minimum-size error reads
// "1000_msatmsat is below minimum 2501000_msatmsat"; show plain units.
func TestB8bLspErrorUnitsAreClean(t *testing.T) {
	got := lspErrorReason(errors.New(`status: Unknown, message: "Error code -32700: Requested payment size 1000_msatmsat is below minimum 2501000_msatmsat required by LSP"`))
	if strings.Contains(got, "msatmsat") || !strings.Contains(got, "2501000 msat") {
		t.Fatalf("unclean LSP error: %q", got)
	}
}
