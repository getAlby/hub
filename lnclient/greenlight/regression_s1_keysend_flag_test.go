package greenlight

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"

	"github.com/getAlby/hub/lnclient"
)

// S1: the hub ignores a received keysend that targets an existing invoice,
// but only when the backend marks the transaction as a keysend. Check every
// path that publishes an incoming payment.
func TestS1KeysendFlagOnLookupAndPump(t *testing.T) {
	node := newMockNode()
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	pub := &capturePublisher{}
	svc.eventPublisher = pub
	svc.pumpRetryDelay = 50 * time.Millisecond

	pre := make([]byte, 32)
	pre[0] = 21
	keysendHash := addPaidKeysendInvoice(node, "keysend-1764720000.1", pre, 1000, time.Now().Add(-time.Hour))
	inv, err := svc.MakeInvoice(context.Background(), 5000, "plain", "", 3600, nil)
	if err != nil {
		t.Fatal(err)
	}
	node.markPaid(inv.PaymentHash)

	for hash, want := range map[string]bool{keysendHash: true, inv.PaymentHash: false} {
		tx, err := svc.LookupInvoice(context.Background(), hash)
		if err != nil {
			t.Fatal(err)
		}
		if tx.IsKeysend != want {
			t.Fatalf("LookupInvoice IsKeysend = %v, want %v", tx.IsKeysend, want)
		}
	}

	svc.goBackground(svc.ctx, "pump", svc.waitForInvoices)
	got := map[string]bool{}
	for len(got) < 2 {
		ev := pub.waitForEvent("nwc_lnclient_payment_received", 3*time.Second)
		if ev == nil {
			t.Fatalf("expected two payment_received events, got %d", len(got))
		}
		tx := ev.Properties.(*lnclient.Transaction)
		got[tx.PaymentHash] = tx.IsKeysend
	}
	if !got[keysendHash] || got[inv.PaymentHash] {
		t.Fatalf("pump IsKeysend flags wrong: %v", got)
	}
	_ = svc.Shutdown()
}

func TestS1KeysendFlagOnStream(t *testing.T) {
	node := newMockNode()
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	pub := &capturePublisher{}
	svc.eventPublisher = pub
	go svc.streamIncoming(svc.ctx)
	time.Sleep(300 * time.Millisecond)

	preimage := make([]byte, 32)
	preimage[0] = 22
	hash := sha256.Sum256(preimage)
	node.keysendCh <- encodeIncomingPaymentForTest(preimage, hash[:], 4242, 5482373484, []byte("app"), "")

	ev := pub.waitForEvent("nwc_lnclient_payment_received", 3*time.Second)
	if ev == nil {
		t.Fatal("expected the keysend event")
	}
	tx := ev.Properties.(*lnclient.Transaction)
	if tx.PaymentHash != hex.EncodeToString(hash[:]) || !tx.IsKeysend {
		t.Fatalf("a streamed keysend must carry IsKeysend, got %+v", tx)
	}
}
