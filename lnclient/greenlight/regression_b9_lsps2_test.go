package greenlight

import (
	"encoding/json"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
)

// B9: the hub-side LSPS2 client must price exactly like the LSP and the CLN
// plugin (ceil of the proportional part, min fee floor) and only use an
// unexpired menu entry, echoing it unchanged.
func TestB9_LSPS2FeeMatchesSpec(t *testing.T) {
	for _, c := range []struct{ amt, min, ppm, want uint64 }{
		{10_000_000, 2_500_000, 20564, 2_500_000}, // min fee floor
		{1_000_000_000, 2_500_000, 20564, 20_564_000},
		{1_000_001, 0, 1, 2}, // rounds up
	} {
		if got, ok := lsps2OpeningFee(c.amt, c.min, c.ppm); !ok || got != c.want {
			t.Fatalf("fee(%d,%d,%d)=%d,%v want %d", c.amt, c.min, c.ppm, got, ok, c.want)
		}
	}
	if _, ok := lsps2OpeningFee(1<<63, 0, 1<<40); ok {
		t.Fatal("overflow must be rejected")
	}
}

func TestB9_LSPS2PickParamsSkipsExpired(t *testing.T) {
	now := time.Date(2026, 12, 3, 7, 0, 0, 0, time.UTC)
	old := json.RawMessage(`{"min_fee_msat":"1","proportional":1,"valid_until":"2026-12-03T07:00:30.000Z","promise":"a","extra":1}`)
	good := json.RawMessage(`{"min_fee_msat":"2500000","proportional":20564,"valid_until":"2026-12-03T07:30:00.000Z","promise":"b","extra":2}`)
	p, raw, err := lsps2PickParams([]json.RawMessage{old, good}, now)
	if err != nil || p.MinFeeMsat != "2500000" || string(raw) != string(good) {
		t.Fatalf("picked %+v %s %v", p, raw, err)
	}
	if _, _, err := lsps2PickParams([]json.RawMessage{old}, now); err == nil {
		t.Fatal("expired menu accepted")
	}
}

func TestB9_DecodeCustommsg(t *testing.T) {
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.BytesType)
	b = protowire.AppendBytes(b, []byte{1, 2, 3})
	b = protowire.AppendTag(b, 2, protowire.BytesType)
	b = protowire.AppendBytes(b, []byte("hi"))
	peer, payload := decodeCustommsg(b)
	if string(peer) != "\x01\x02\x03" || string(payload) != "hi" {
		t.Fatalf("%x %q", peer, payload)
	}
}

// A JIT quote must survive a restart between minting and payment.
func TestB9_JitQuoteSurvivesRestart(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()
	svc.workDir = t.TempDir()
	svc.rememberJitInvoice("aa", 10_000_000, 2_500_000)
	svc.jitMtx.Lock()
	svc.jitPending = map[string]jitInvoiceRecord{}
	svc.jitMtx.Unlock()
	svc.loadJitPending()
	rec, ok := svc.takeJitInvoice("aa")
	if !ok || rec.AdvertisedFeeMsat != 2_500_000 || rec.InvoiceAmountMsat != 10_000_000 {
		t.Fatalf("quote lost: %+v %v", rec, ok)
	}
	svc.jitMtx.Lock()
	svc.jitPending = map[string]jitInvoiceRecord{}
	svc.jitMtx.Unlock()
	svc.loadJitPending()
	if _, ok := svc.takeJitInvoice("aa"); ok {
		t.Fatal("settled quote reloaded")
	}
}
