package greenlight

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/lnclient/cln/clngrpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TestModelCheck_ReconcilerStateMachine exhaustively enumerates all attempt
// combinations (0..3 attempts over COMPLETE/PENDING/FAILED), valid/invalid
// preimages, and time buckets to verify money-safety invariants (b) and (d).
func TestModelCheck_ReconcilerStateMachine(t *testing.T) {
	statuses := []clngrpc.ListpaysPays_ListpaysPaysStatus{
		clngrpc.ListpaysPays_COMPLETE,
		clngrpc.ListpaysPays_PENDING,
		clngrpc.ListpaysPays_FAILED,
	}
	baseTime := time.Unix(1_700_000_000, 0)
	timeOffsets := []time.Duration{
		0,
		time.Minute,
		failedFinalAfter - time.Second,
		failedFinalAfter + time.Second,
		noRecordFailAfter - time.Second,
		noRecordFailAfter + time.Second,
	}

	preimage := make([]byte, 32)
	preimage[0] = 0x42
	goodHash := sha256.Sum256(preimage)
	badPreimage := make([]byte, 32)
	badPreimage[0] = 0x99

	// Generate all status tuples of length 0..3 (1 + 3 + 9 + 27 = 40 tuples).
	var tuples [][]clngrpc.ListpaysPays_ListpaysPaysStatus
	tuples = append(tuples, nil)
	for _, a := range statuses {
		tuples = append(tuples, []clngrpc.ListpaysPays_ListpaysPaysStatus{a})
		for _, b := range statuses {
			tuples = append(tuples, []clngrpc.ListpaysPays_ListpaysPaysStatus{a, b})
			for _, c := range statuses {
				tuples = append(tuples, []clngrpc.ListpaysPays_ListpaysPaysStatus{a, b, c})
			}
		}
	}

	node := newMockNode()
	svc, cleanup := newTestService(t, node)
	defer cleanup()

	checked := 0
	for _, tuple := range tuples {
		for _, validPre := range []bool{true, false} {
			for _, dt := range timeOffsets {
				checked++
				var pays []*clngrpc.ListpaysPays
				hasComplete, hasPending := false, false
				for _, st := range tuple {
					if st == clngrpc.ListpaysPays_COMPLETE {
						hasComplete = true
					}
					if st == clngrpc.ListpaysPays_PENDING {
						hasPending = true
					}
					p := &clngrpc.ListpaysPays{
						PaymentHash: goodHash[:],
						Status:      st,
						CreatedAt:   uint64(baseTime.Unix()),
					}
					if st == clngrpc.ListpaysPays_COMPLETE {
						if validPre {
							p.Preimage = preimage
						} else {
							p.Preimage = badPreimage
						}
					}
					pays = append(pays, p)
				}

				node.mu.Lock()
				node.pays = pays
				node.mu.Unlock()
				pub := &capturePublisher{}
				svc.eventPublisher = pub

				tp := &trackedPayment{
					PaymentHash: hex.EncodeToString(goodHash[:]),
					AmountMsat:  1000,
					Started:     baseTime,
				}
				now := baseTime.Add(dt)
				done := svc.reconcileOnce(context.Background(), tp, now)

				pub.mu.Lock()
				sent, failed := 0, 0
				for _, ev := range pub.events {
					switch ev.Event {
					case "nwc_lnclient_payment_sent":
						sent++
					case "nwc_lnclient_payment_failed":
						failed++
					}
				}
				pub.mu.Unlock()

				// Invariant 1: at most one terminal event, never both.
				if sent+failed > 1 {
					t.Fatalf("tuple=%v dt=%v: emitted sent=%d failed=%d", tuple, dt, sent, failed)
				}
				if done != (sent+failed == 1) {
					t.Fatalf("tuple=%v dt=%v: done=%v mismatch with events sent=%d failed=%d", tuple, dt, done, sent, failed)
				}
				// Invariant 2: never settle without valid preimage.
				if sent > 0 && (!hasComplete || !validPre) {
					t.Fatalf("tuple=%v validPre=%v: settled without valid complete attempt", tuple, validPre)
				}
				// Invariant 3: never fail if COMPLETE or PENDING exists, or inside failedFinalAfter.
				if failed > 0 {
					if hasComplete || hasPending {
						t.Fatalf("tuple=%v: marked failed despite complete/pending attempt", tuple)
					}
					if len(tuple) > 0 && dt <= failedFinalAfter {
						t.Fatalf("tuple=%v dt=%v: marked failed inside retry window", tuple, dt)
					}
					if len(tuple) == 0 && dt <= noRecordFailAfter {
						t.Fatalf("empty tuple dt=%v: marked failed before noRecordFailAfter", dt)
					}
				}
				// Invariant 4 (liveness / termination): final node states must terminate.
				if hasComplete && validPre && !done {
					t.Fatalf("tuple=%v: valid COMPLETE did not terminate", tuple)
				}
				if len(tuple) > 0 && !hasComplete && !hasPending && dt > failedFinalAfter && !done {
					t.Fatalf("tuple=%v dt=%v: final FAILED did not terminate", tuple, dt)
				}
				if len(tuple) == 0 && dt > noRecordFailAfter && !done {
					t.Fatalf("empty tuple dt=%v: missing record past noRecordFailAfter did not terminate", dt)
				}
			}
		}
	}
	t.Logf("exhaustively verified %d reconciler state transitions", checked)
}

// Regression test for c0a852b: GetLiquiditySourceLsps2 must not panic before
// the node gRPC client is initialized.
func TestRegression_c0a852b_GetLiquiditySourceLsps2NilClient(t *testing.T) {
	svc := &GreenlightService{}
	if got := svc.GetLiquiditySourceLsps2(); got != greenlightLiquiditySource {
		t.Fatalf("got %q, want %q", got, greenlightLiquiditySource)
	}
}

// Regression test for 8c2e8d4: FetchInvoice timeout must fail cleanly (not
// ErrPaymentPending) and must never call Xpay.
func TestRegression_8c2e8d4_FetchInvoiceTimeoutDoesNotPayOrReturnPending(t *testing.T) {
	node := newMockNode()
	node.fetchInvoiceErr = status.Error(codes.DeadlineExceeded, "context deadline exceeded")
	svc, cleanup := newTestService(t, node)
	defer cleanup()

	amt := uint64(5000)
	_, err := svc.PayOfferSync(context.Background(), "lno1mockoffer", &amt, "")
	if err == nil {
		t.Fatal("expected error on fetchinvoice timeout")
	}
	if errors.Is(err, lnclient.ErrPaymentPending) {
		t.Fatalf("fetchinvoice timeout must not return ErrPaymentPending: %v", err)
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout message, got: %v", err)
	}
	if node.xpayCalls != 0 {
		t.Fatalf("xpay must not be called when fetchinvoice times out; calls=%d", node.xpayCalls)
	}
}

func TestSanitizeGlcliOutputWrappedMnemonic(t *testing.T) {
	mnemonic := "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about"
	for _, wrapped := range []string{"(" + mnemonic + ")", "[" + mnemonic + "]", "{" + mnemonic + "}", "<" + mnemonic + ">"} {
		out := sanitizeGlcliOutput("err: " + wrapped)
		if strings.Contains(out, "abandon") {
			t.Fatalf("wrapped mnemonic leaked: %q -> %q", wrapped, out)
		}
	}
}

// FuzzSanitizeGlcliOutput checks that any 12-word BIP39 mnemonic separated by
// spaces is redacted regardless of surrounding text.
func FuzzSanitizeGlcliOutput(f *testing.F) {
	mnemonic := "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about"
	f.Add("prefix ", " suffix")
	f.Add("line1\n", "\nline2")
	f.Add("", "")
	f.Fuzz(func(t *testing.T, prefix, suffix string) {
		if len(prefix) > 100 || len(suffix) > 100 {
			return
		}
		in := prefix + " " + mnemonic + " " + suffix
		out := sanitizeGlcliOutput(in)
		if strings.Contains(out, mnemonic) {
			t.Fatalf("mnemonic leaked! in=%q out=%q", in, out)
		}
	})
}
