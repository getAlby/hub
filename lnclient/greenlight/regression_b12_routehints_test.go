package greenlight

import (
	"context"
	"testing"
)

// Route hints come from the node (lightningd v26.06gl1 adds single-hop hints
// with the peer's alias and its own min_final_cltv, like LDK). The hub returns
// the node's invoice unchanged. Earlier hub-built hints (B12) put every
// channel into one chained route with real scids and min_final_cltv 34, which
// made invoices unpayable (Glow, 2026-12-11).

const validPeer = "02f1d2e5f1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d"

func TestB12_NodeHintsAreKeptUnchanged(t *testing.T) {
	node := newMockNode()
	node.real = newRealInvoices(nodeRoutes())
	node.channelsOverride = twoPrivateChannels(t)
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	tx, err := svc.MakeInvoice(context.Background(), 3_000_000, "test", "", 3600, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := nodeInvoiceFor(t, node, tx.PaymentHash); !routesEqual(got.RouteHints, nodeRoutes()) {
		t.Fatal("node invoice changed")
	}
	node.mu.Lock()
	reg := *node.invoices[tx.PaymentHash].Bolt11
	created := len(node.createdBolt11)
	node.mu.Unlock()
	if tx.Invoice != reg || created != 0 {
		t.Fatal("the node's hinted invoice must be returned unchanged")
	}
}

func TestB12_NodeInvoiceWithoutHintsGetsSingleHopHints(t *testing.T) {
	// Testnet (CLN v26.06gl1): peers report no remote scid alias, so the
	// node adds no hints and payers fail with "Unknown destination node".
	node := newMockNode()
	node.real = newRealInvoices(nil) // node adds no hints
	node.channelsOverride = twoPrivateChannels(t)
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	for _, desc := range []string{"test", ""} {
		tx, err := svc.MakeInvoice(context.Background(), 3_000_000, desc, "", 3600, nil)
		if err != nil {
			t.Fatal(err)
		}
		got := decodeTest(t, tx.Invoice)
		orig := nodeInvoiceFor(t, node, tx.PaymentHash)
		if len(got.RouteHints) != 2 {
			t.Fatalf("description %q: got %d route hints, want 2", desc, len(got.RouteHints))
		}
		alias, _ := parseScid("16000000x0x2183")
		real2, _ := parseScid("979032x591x0")
		want := map[string]uint64{
			string(peerKey(1).SerializeCompressed()): alias,
			string(peerKey(2).SerializeCompressed()): real2,
		}
		for _, r := range got.RouteHints {
			if len(r) != 1 {
				t.Fatalf("hint has %d hops, want a single hop", len(r))
			}
			k := string(r[0].NodeID.SerializeCompressed())
			if want[k] != r[0].ChannelID {
				t.Fatalf("hint for %x uses scid %d, want %d", r[0].NodeID.SerializeCompressed()[:4], r[0].ChannelID, want[k])
			}
			if r[0].FeeBaseMSat != 1000 || r[0].FeeProportionalMillionths != 10 || r[0].CLTVExpiryDelta != 34 {
				t.Fatalf("hint fees/cltv = %d/%d/%d, want the peer's 1000/10/34", r[0].FeeBaseMSat, r[0].FeeProportionalMillionths, r[0].CLTVExpiryDelta)
			}
		}
		if got.MinFinalCLTVExpiry() != orig.MinFinalCLTVExpiry() || *got.PaymentHash != *orig.PaymentHash {
			t.Fatal("min_final_cltv or payment hash changed")
		}
	}
}

func TestB12_ParseScid(t *testing.T) {
	if v, ok := parseScid("5395494x7x0"); !ok || v != 5395494<<40|7<<16 {
		t.Fatal("bad scid parse")
	}
	for _, bad := range []string{"", "1x2", "ax1x1", "99999999x1x1", "1x1x70000"} {
		if _, ok := parseScid(bad); ok {
			t.Fatalf("accepted %q", bad)
		}
	}
}
