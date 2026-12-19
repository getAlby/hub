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

func TestB12_NodeInvoiceWithoutHintsIsReturnedUnchanged(t *testing.T) {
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
		node.mu.Lock()
		reg := *node.invoices[tx.PaymentHash].Bolt11
		node.mu.Unlock()
		if tx.Invoice != reg {
			t.Fatalf("description %q: the node's invoice must be returned unchanged", desc)
		}
	}
	node.mu.Lock()
	defer node.mu.Unlock()
	if len(node.createdBolt11) != 0 || len(node.signedBolt11) != 0 {
		t.Fatal("the hub must not build or re-sign invoices")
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
