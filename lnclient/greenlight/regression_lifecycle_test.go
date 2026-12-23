package greenlight

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/lnclient/cln/clngrpc"
)

// encodeRealKeysend mirrors what gl-plugin really sends (lib.rs
// on_invoice_payment): the label of the "keysend-*" invoice and its bolt11
// (always present: bolt11 is unwrap()ed from the invoice record).
func encodeRealKeysend(label string, preimage, hash []byte, amountMsat, tlvType uint64, tlvValue []byte, bolt11 string) []byte {
	off := protowire.AppendTag(nil, 1, protowire.BytesType)
	off = protowire.AppendString(off, label)
	off = protowire.AppendTag(off, 2, protowire.BytesType)
	off = protowire.AppendBytes(off, preimage)
	amt := protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), amountMsat)
	off = protowire.AppendBytes(protowire.AppendTag(off, 3, protowire.BytesType), amt)
	tf := protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), tlvType)
	tf = protowire.AppendBytes(protowire.AppendTag(tf, 2, protowire.BytesType), tlvValue)
	off = protowire.AppendBytes(protowire.AppendTag(off, 4, protowire.BytesType), tf)
	off = protowire.AppendBytes(protowire.AppendTag(off, 5, protowire.BytesType), hash)
	off = protowire.AppendString(protowire.AppendTag(off, 6, protowire.BytesType), bolt11)
	return protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), off)
}

func addPaidKeysendInvoice(m *mockNode, label string, preimage []byte, amountMsat uint64, paidAt time.Time) string {
	hash := sha256.Sum256(preimage)
	h := hex.EncodeToString(hash[:])
	bolt11 := "lnbc1keysend" + h
	desc := "keysend"
	m.mu.Lock()
	m.invoices[h] = &clngrpc.ListinvoicesInvoices{Label: label, Description: &desc, PaymentHash: hash[:],
		Status: clngrpc.ListinvoicesInvoices_UNPAID, AmountMsat: &clngrpc.Amount{Msat: amountMsat}, Bolt11: &bolt11}
	m.preimages[h] = preimage
	m.mu.Unlock()
	m.markPaid(h)
	p := uint64(paidAt.Unix())
	m.mu.Lock()
	m.invoices[h].PaidAt = &p
	m.mu.Unlock()
	return h
}

func receivedEvents(pub *capturePublisher) []*lnclient.Transaction {
	pub.mu.Lock()
	defer pub.mu.Unlock()
	var out []*lnclient.Transaction
	for _, e := range pub.events {
		if e.Event == "nwc_lnclient_payment_received" {
			out = append(out, e.Properties.(*lnclient.Transaction))
		}
	}
	return out
}

// Regression K1 (found in gl-plugin source): every StreamIncoming message
// carries a bolt11, keysends included, so streamIncoming dropped every
// keysend and its TLV records; the pump then credited it without TLVs
// (no boostagram, isolated sub-wallet keysends credited to the main wallet).
func TestK1LiveKeysendPublishedOnceWithTLVs(t *testing.T) {
	node := newMockNode()
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	pub := &capturePublisher{}
	svc.eventPublisher = pub
	svc.pumpRetryDelay = 50 * time.Millisecond
	svc.goBackground(svc.ctx, "stream", svc.streamIncoming)
	time.Sleep(300 * time.Millisecond)

	pre := make([]byte, 32)
	pre[0] = 7
	label := "keysend-1764720000.123456789"
	h := addPaidKeysendInvoice(node, label, pre, 4242, time.Now())
	hb, _ := hex.DecodeString(h)
	svc.goBackground(svc.ctx, "pump", svc.waitForInvoices)
	time.Sleep(500 * time.Millisecond) // pump has seen the invoice and is waiting
	node.keysendCh <- encodeRealKeysend(label, pre, hb, 4242, 5482373484, []byte("app-pubkey"), "lnbc1keysend"+h)

	time.Sleep(keysendStreamGrace + time.Second)
	evs := receivedEvents(pub)
	if len(evs) != 1 {
		t.Fatalf("want exactly one payment_received, got %d", len(evs))
	}
	recs, _ := evs[0].Metadata["tlv_records"].([]lnclient.TLVRecord)
	if len(recs) != 1 || recs[0].Type != 5482373484 {
		t.Fatalf("TLV records must be kept, got %#v", evs[0].Metadata)
	}
	_ = svc.Shutdown()
}

// A keysend received while the hub was down is never replayed by the
// stream: the pump must still credit it, without waiting.
func TestK1OfflineKeysendCreditedByPump(t *testing.T) {
	node := newMockNode()
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	pub := &capturePublisher{}
	svc.eventPublisher = pub
	pre := make([]byte, 32)
	pre[0] = 9
	h := addPaidKeysendInvoice(node, "keysend-1.2", pre, 1000, time.Now().Add(-time.Hour))
	start := time.Now()
	svc.goBackground(svc.ctx, "pump", svc.waitForInvoices)
	ev := pub.waitForEvent("nwc_lnclient_payment_received", 2*time.Second)
	if ev == nil || ev.Properties.(*lnclient.Transaction).PaymentHash != h {
		t.Fatal("offline keysend must be credited by the pump")
	}
	if time.Since(start) > keysendStreamGrace {
		t.Fatal("catch-up must not wait for the stream")
	}
	_ = svc.Shutdown()
}

// Background lifecycle: Shutdown waits for every goroutine, is idempotent,
// and no event is published after it returns.
func TestLifecycleShutdownWaitsAndIsIdempotent(t *testing.T) {
	node := newMockNode()
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	svc.eventPublisher = &capturePublisher{}
	svc.goBackground(svc.ctx, "pump", svc.waitForInvoices)
	svc.goBackground(svc.ctx, "stream", svc.streamIncoming)
	svc.goBackground(svc.ctx, "reconciler", svc.runReconciler)
	svc.startHealthWatchdog(svc.ctx)
	time.Sleep(200 * time.Millisecond)
	start := time.Now()
	if err := svc.Shutdown(); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > shutdownWaitTimeout {
		t.Fatal("shutdown did not finish in time")
	}
	if !waitGroupTimeout(&svc.bg, 10*time.Millisecond) {
		t.Fatal("goroutines still running after Shutdown")
	}
	_ = svc.Shutdown() // second call must be a no-op
}

func TestLifecyclePanicRestartsLoop(t *testing.T) {
	svc := &GreenlightService{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls atomic.Int32
	done := make(chan struct{})
	svc.goBackground(ctx, "panicky", func(ctx context.Context) {
		if calls.Add(1) == 1 {
			panic("hostile node data")
		}
		close(done)
	})
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("loop was not restarted after a panic")
	}
	if !waitGroupTimeout(&svc.bg, time.Second) {
		t.Fatal("goroutine leaked")
	}
}

func TestBackoffIsCappedAndResets(t *testing.T) {
	b := newBackoff(100*time.Millisecond, time.Second)
	var last time.Duration
	for i := 0; i < 10; i++ {
		last = b.next()
	}
	if last > time.Second+time.Second/4 {
		t.Fatalf("backoff not capped: %s", last)
	}
	b.reset()
	if d := b.next(); d > 150*time.Millisecond {
		t.Fatalf("reset must restart from base, got %s", d)
	}
}

func TestPumpTimeoutIsNotAnError(t *testing.T) {
	for _, e := range []error{errors.New("Error code 904: Timed out"), errors.New("waitanyinvoice timed out")} {
		if !isWaitTimeout(e) {
			t.Errorf("%v must be a normal timeout", e)
		}
	}
	if isWaitTimeout(errors.New("connection refused")) || isWaitTimeout(nil) {
		t.Error("real errors are not timeouts")
	}
}

// Degraded boot (node unreachable at startup) left GetPubkey() empty for
// the hub's lifetime; the first successful health probe now fills it.
func TestPubkeyFilledAfterDegradedBoot(t *testing.T) {
	node := newMockNode()
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	svc.pubkey = ""
	if _, err := svc.runHealthCheck(svc.ctx); err != nil {
		t.Fatal(err)
	}
	if svc.GetPubkey() == "" {
		t.Fatal("pubkey must be set after the node becomes reachable")
	}
}
