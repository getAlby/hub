package greenlight

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"

	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/lnclient/cln/clngrpc"
)

// After restoring a node, the startup reconciliation must report the node's
// own payment times, and must include completed payments older than 7 days.
func TestStartupReconcileReportsNodePaymentTimes(t *testing.T) {
	preimage := bytes.Repeat([]byte{0x31}, 32)
	hash := sha256.Sum256(preimage)
	created := uint64(time.Now().Add(-30 * 24 * time.Hour).Unix())
	completed := created + 4
	node := newMockNode()
	node.pays = []*clngrpc.ListpaysPays{{
		Status:         clngrpc.ListpaysPays_COMPLETE,
		PaymentHash:    hash[:],
		Preimage:       preimage,
		CreatedAt:      created,
		CompletedAt:    &completed,
		AmountMsat:     &clngrpc.Amount{Msat: 1000},
		AmountSentMsat: &clngrpc.Amount{Msat: 1001},
	}}
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	pub := &capturePublisher{}
	svc.eventPublisher = pub

	svc.startupReconcile(context.Background())

	ev := pub.waitForEvent("nwc_lnclient_payment_sent", 100*time.Millisecond)
	if ev == nil {
		t.Fatal("expected a payment_sent event for the old completed payment")
	}
	tx := ev.Properties.(*lnclient.Transaction)
	if tx.CreatedAt != int64(created) {
		t.Errorf("CreatedAt = %d, want node created_at %d", tx.CreatedAt, created)
	}
	if tx.SettledAt == nil || *tx.SettledAt != int64(completed) {
		t.Errorf("SettledAt = %v, want node completed_at %d", tx.SettledAt, completed)
	}
}

// Paid invoices on the node are replayed at startup with their paid_at time,
// so received payments imported after a restore keep their real date.
func TestStartupReconcileReplaysPaidInvoicesWithNodeTimes(t *testing.T) {
	preimage := bytes.Repeat([]byte{0x41}, 32)
	hash := sha256.Sum256(preimage)
	hashHex := hex.EncodeToString(hash[:])
	paidAt := uint64(time.Now().Add(-20 * 24 * time.Hour).Unix())
	bolt11 := "lnbc1000:" + hashHex
	node := newMockNode()
	node.invoices[hashHex] = &clngrpc.ListinvoicesInvoices{
		Label:              "history",
		PaymentHash:        hash[:],
		PaymentPreimage:    preimage,
		Status:             clngrpc.ListinvoicesInvoices_PAID,
		PaidAt:             &paidAt,
		ExpiresAt:          paidAt + 3600,
		Bolt11:             &bolt11,
		AmountMsat:         &clngrpc.Amount{Msat: 1000},
		AmountReceivedMsat: &clngrpc.Amount{Msat: 1000},
	}
	// an unpaid invoice must not be reported as received
	unpaidPreimage := bytes.Repeat([]byte{0x42}, 32)
	unpaidHash := sha256.Sum256(unpaidPreimage)
	unpaidHex := hex.EncodeToString(unpaidHash[:])
	unpaidBolt11 := "lnbc1000:" + unpaidHex
	node.invoices[unpaidHex] = &clngrpc.ListinvoicesInvoices{
		Label: "unpaid", PaymentHash: unpaidHash[:], Status: clngrpc.ListinvoicesInvoices_UNPAID,
		ExpiresAt: paidAt + 3600, Bolt11: &unpaidBolt11,
	}

	svc, cleanup := newTestService(t, node)
	defer cleanup()
	pub := &capturePublisher{}
	svc.eventPublisher = pub

	svc.startupReconcile(context.Background())

	ev := pub.waitForEvent("nwc_lnclient_payment_received", 100*time.Millisecond)
	if ev == nil {
		t.Fatal("expected a payment_received event for the paid invoice")
	}
	tx := ev.Properties.(*lnclient.Transaction)
	if tx.PaymentHash != hashHex {
		t.Fatalf("payment hash = %s, want %s", tx.PaymentHash, hashHex)
	}
	if tx.SettledAt == nil || *tx.SettledAt != int64(paidAt) {
		t.Errorf("SettledAt = %v, want node paid_at %d", tx.SettledAt, paidAt)
	}
	if tx.CreatedAt <= 0 {
		t.Errorf("CreatedAt = %d, want the invoice creation time", tx.CreatedAt)
	}
	if ev := pub.waitForEvent("nwc_lnclient_payment_received", 100*time.Millisecond); ev != nil {
		t.Fatalf("unexpected second payment_received event for %s", ev.Properties.(*lnclient.Transaction).PaymentHash)
	}
}
