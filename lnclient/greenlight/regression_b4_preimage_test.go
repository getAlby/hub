package greenlight

import (
	"context"
	"testing"
	"time"
)

// B4: a node that reports a paid invoice without its preimage must not have
// the payment published (the hub rejects it with "no preimage in payment")
// and the pump must not move past it. Once the preimage is available the same
// invoice is credited.
func TestB4PaidInvoiceWithoutPreimageIsNotSkipped(t *testing.T) {
	node := newMockNode()
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	pub := &capturePublisher{}
	svc.eventPublisher = pub
	svc.pumpRetryDelay = 50 * time.Millisecond

	tx, err := svc.MakeInvoice(context.Background(), 100000, "b4", "", 3600, nil)
	if err != nil {
		t.Fatal(err)
	}
	node.markPaid(tx.PaymentHash)
	node.mu.Lock()
	node.invoices[tx.PaymentHash].PaymentPreimage = nil // non-conforming node
	node.mu.Unlock()

	svc.goBackground(svc.ctx, "pump", svc.waitForInvoices)

	if ev := pub.waitForEvent("nwc_lnclient_payment_received", 1500*time.Millisecond); ev != nil {
		t.Fatal("a payment without a preimage must not be published")
	}
	if idx, err := svc.loadPumpState(); err == nil && idx != 0 {
		t.Fatalf("the pump advanced to %d past a payment it could not credit", idx)
	}
	if alerts := svc.incomingAlerts(); len(alerts) != 1 || alerts[0] != incomingPreimageMissingAlert {
		t.Fatalf("expected the missing-preimage alert, got %v", alerts)
	}

	node.mu.Lock()
	node.invoices[tx.PaymentHash].PaymentPreimage = node.preimages[tx.PaymentHash]
	node.mu.Unlock()

	ev := pub.waitForEvent("nwc_lnclient_payment_received", 3*time.Second)
	if ev == nil {
		t.Fatal("the payment must be credited once the preimage is available")
	}
	if got := len(svc.incomingAlerts()); got != 0 {
		t.Fatalf("alert must clear after crediting, got %d", got)
	}
	_ = svc.Shutdown()
}
