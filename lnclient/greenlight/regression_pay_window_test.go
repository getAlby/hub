package greenlight

import (
	"crypto/sha256"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/lnclient/cln/clngrpc"
)

// Regression R1 (fund safety): between xpay attempts ListPays reports the
// payment group as "failed" while the node is still retrying. The
// reconciler used to publish payment_failed at that moment, releasing the
// budget and letting the hub pay again while the first payment could still
// succeed. A failed outcome is final only after the node's retry window.

func freshFailedPays(hash []byte, created time.Time) []*clngrpc.ListpaysPays {
	return []*clngrpc.ListpaysPays{{PaymentHash: hash, Status: clngrpc.ListpaysPays_FAILED, CreatedAt: uint64(created.Unix())}}
}

func countEvents(pub *capturePublisher, name string) int {
	pub.mu.Lock()
	defer pub.mu.Unlock()
	n := 0
	for _, e := range pub.events {
		if e.Event == name {
			n++
		}
	}
	return n
}

func TestR1ReconcileDoesNotFailInsideRetryWindow(t *testing.T) {
	node := newMockNode()
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	pub := &capturePublisher{}
	svc.eventPublisher = pub

	pre := []byte("0123456789abcdef0123456789abcdef")
	hash := sha256.Sum256(pre)
	start := time.Now()
	node.mu.Lock()
	node.pays = freshFailedPays(hash[:], start)
	node.mu.Unlock()

	tp := &trackedPayment{PaymentHash: hexOf(hash[:]), AmountMsat: 1000, Started: start}
	if svc.reconcileOnce(svc.ctx, tp, start.Add(30*time.Second)) {
		t.Fatal("a failed group inside the retry window must stay pending")
	}
	if n := countEvents(pub, "nwc_lnclient_payment_failed"); n != 0 {
		t.Fatalf("no failed event may be published inside the window, got %d", n)
	}

	// the node's next attempt succeeds: the payment must settle, never fail
	node.mu.Lock()
	node.pays = append(node.pays, &clngrpc.ListpaysPays{PaymentHash: hash[:], Status: clngrpc.ListpaysPays_COMPLETE, Preimage: pre,
		CreatedAt: uint64(start.Add(40 * time.Second).Unix()), AmountMsat: &clngrpc.Amount{Msat: 1000}, AmountSentMsat: &clngrpc.Amount{Msat: 1001}})
	node.mu.Unlock()
	if !svc.reconcileOnce(svc.ctx, tp, start.Add(50*time.Second)) {
		t.Fatal("complete must be final")
	}
	if countEvents(pub, "nwc_lnclient_payment_sent") != 1 || countEvents(pub, "nwc_lnclient_payment_failed") != 0 {
		t.Fatal("expected exactly one sent event and no failed event")
	}
}

func TestR1ReconcileFailsAfterRetryWindow(t *testing.T) {
	node := newMockNode()
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	pub := &capturePublisher{}
	svc.eventPublisher = pub
	hash := sha256.Sum256([]byte("x"))
	start := time.Now()
	node.pays = freshFailedPays(hash[:], start)
	tp := &trackedPayment{PaymentHash: hexOf(hash[:]), Started: start}
	if !svc.reconcileOnce(svc.ctx, tp, start.Add(failedFinalAfter+time.Second)) {
		t.Fatal("must be final after the retry window")
	}
	if countEvents(pub, "nwc_lnclient_payment_failed") != 1 {
		t.Fatal("expected one failed event")
	}
}

func TestR1TransportErrorThenFailedGapIsNotFinal(t *testing.T) {
	node := newMockNode()
	hash := sha256.Sum256([]byte("gap"))
	node.xpayErr = status.Error(codes.Unavailable, "connection reset mid-xpay")
	node.pays = freshFailedPays(hash[:], time.Now())
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	pub := &capturePublisher{}
	svc.eventPublisher = pub
	_, err := svc.SendPaymentSync(makeTestInvoice(t, testInvoiceOpts{amountMsat: 1000, paymentHash: &hash}), nil)
	if !errors.Is(err, lnclient.ErrPaymentPending) {
		t.Fatalf("expected pending, got %v", err)
	}
	for _, tp := range svc.reconciler.tracked {
		if svc.reconcileOnce(svc.ctx, tp, time.Now()) {
			t.Fatal("must not finalize while the node may retry")
		}
	}
	if countEvents(pub, "nwc_lnclient_payment_failed") != 0 {
		t.Fatal("no failed event expected")
	}
}

func TestR1StartupReconcileTracksFreshFailure(t *testing.T) {
	node := newMockNode()
	hash := sha256.Sum256([]byte("startup"))
	node.pays = freshFailedPays(hash[:], time.Now())
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	pub := &capturePublisher{}
	svc.eventPublisher = pub
	svc.startupReconcile(svc.ctx)
	if countEvents(pub, "nwc_lnclient_payment_failed") != 0 {
		t.Fatal("fresh failure at startup must not be published as failed")
	}
	if _, ok := svc.reconciler.tracked[hexOf(hash[:])]; !ok {
		t.Fatal("fresh failure must be tracked")
	}
}

func TestR1StartupReconcileFailsOldFailure(t *testing.T) {
	node := newMockNode()
	hash := sha256.Sum256([]byte("old"))
	node.pays = freshFailedPays(hash[:], time.Now().Add(-time.Hour))
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	pub := &capturePublisher{}
	svc.eventPublisher = pub
	svc.startupReconcile(svc.ctx)
	if countEvents(pub, "nwc_lnclient_payment_failed") != 1 {
		t.Fatal("a failure older than the window must be published")
	}
}

func TestR1ManualResolveAndOrphanHoldInsideWindow(t *testing.T) {
	node := newMockNode()
	hash := sha256.Sum256([]byte("manual"))
	node.pays = freshFailedPays(hash[:], time.Now())
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	pub := &capturePublisher{}
	svc.eventPublisher = pub
	out, err := svc.ResolvePaymentByHash(svc.ctx, hexOf(hash[:]))
	if err != nil {
		t.Fatal(err)
	}
	if out["action"] != "tracked" {
		t.Fatalf("manual resolve inside window must hold, got %v", out)
	}
	svc.TrackOrphanPendingHashes(svc.ctx, []string{hexOf(hash[:])})
	if countEvents(pub, "nwc_lnclient_payment_failed") != 0 {
		t.Fatal("no failed event expected inside window")
	}
}
