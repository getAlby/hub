package greenlight

import (
	"context"
	"crypto/sha256"
	"errors"
	"testing"

	"github.com/btcsuite/btcd/chaincfg"
	"github.com/lightningnetwork/lnd/zpay32"

	"github.com/getAlby/hub/lnclient/cln/clngrpc"
)

// B12 (live testnet): invoices of a node whose only channel is private to an
// unannounced peer carried no route hint (lightningd treats the peer as a
// dead end; exposeprivatechannels is ignored), so payers without gossip got
// "Unknown destination node". The hub now builds the hint itself from
// listpeerchannels. Fixture shaped after the live finding: one private,
// NORMAL, connected channel to an unannounced peer, remote policy known.

const satlootLike = "039e7672a2c1e1a1a1f0dd4b0b33f5b0a6e61b7e8f0b4f4d6a1d9e9f0a9c8b7f3"

func privChan(t *testing.T, peerHex string, scid, aliasLocal string, recv uint64) *clngrpc.ListpeerchannelsChannels {
	t.Helper()
	priv := true
	c := monChan(5, 5, clngrpc.ChannelState_ChanneldNormal)
	// a real curve point for the peer
	c.PeerId = mustHex(peerHex)
	c.Private = &priv
	c.PeerConnected = true
	c.ShortChannelId = &scid
	if aliasLocal != "" {
		c.Alias = &clngrpc.ListpeerchannelsChannelsAlias{Local: &aliasLocal}
	}
	c.ReceivableMsat = &clngrpc.Amount{Msat: recv}
	c.Updates = &clngrpc.ListpeerchannelsChannelsUpdates{Remote: &clngrpc.ListpeerchannelsChannelsUpdatesRemote{
		FeeBaseMsat: &clngrpc.Amount{Msat: 1000}, FeeProportionalMillionths: 10, CltvExpiryDelta: 34}}
	return c
}

const validPeer = "02f1d2e5f1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d"

func decodeCreated(t *testing.T, node *mockNode) *zpay32.Invoice {
	t.Helper()
	node.mu.Lock()
	defer node.mu.Unlock()
	if len(node.createdBolt11) != 1 {
		t.Fatalf("expected one hinted createinvoice, got %d", len(node.createdBolt11))
	}
	inv, err := zpay32.Decode(node.createdBolt11[0], &chaincfg.TestNet3Params)
	if err != nil {
		t.Fatalf("hinted bolt11 does not decode: %v", err)
	}
	return inv
}

func TestB12_PrivateChannelInvoiceCarriesRouteHint(t *testing.T) {
	node := newMockNode()
	node.channelsOverride = &clngrpc.ListpeerchannelsResponse{Channels: []*clngrpc.ListpeerchannelsChannels{
		privChan(t, validPeer, "5395494x7x0", "16000000x1x2", 40_000_000)}}
	svc, cleanup := newTestService(t, node)
	defer cleanup()

	tx, err := svc.MakeInvoice(context.Background(), 3_000_000, "test", "", 3600, nil)
	if err != nil {
		t.Fatal(err)
	}
	inv := decodeCreated(t, node)
	if len(inv.RouteHints) != 1 || len(inv.RouteHints[0]) != 1 {
		t.Fatalf("no route hint: %+v", inv.RouteHints)
	}
	h := inv.RouteHints[0][0]
	want, _ := parseScid("5395494x7x0") // confirmed scid, not alias.local (live: alias.local -> unknown_next_peer)
	if h.ChannelID != want || h.FeeBaseMSat != 1000 || h.FeeProportionalMillionths != 10 || h.CLTVExpiryDelta != 34 {
		t.Fatalf("wrong hint %+v", h)
	}
	if hex := h.NodeID.SerializeCompressed(); string(hex) != string(mustHex(validPeer)) {
		t.Fatal("hint is not for the channel peer")
	}
	// the payment secret must be the one lightningd issued, the hash the
	// invoice's, and the amount/description kept
	sec := sha256.Sum256(append([]byte("secret"), mustHash(tx.PaymentHash)...))
	if inv.PaymentAddr.UnwrapOr([32]byte{}) != sec {
		t.Fatal("payment secret differs from the one lightningd issued: payments would be rejected")
	}
	if uint64(*inv.MilliSat) != 3_000_000 || *inv.Description != "test" {
		t.Fatal("amount or description lost")
	}
	if tx.Invoice != node.createdBolt11[0] {
		t.Fatal("returned invoice is not the hinted one")
	}
	// the earlier plain invoice was removed: exactly one live invoice
	node.mu.Lock()
	n := len(node.invoices)
	node.mu.Unlock()
	if n != 1 {
		t.Fatalf("expected 1 registered invoice, got %d", n)
	}
}

func mustHash(h string) []byte { return mustHex(h) }

func TestB12_FallsBackToPlainInvoiceOnFailure(t *testing.T) {
	node := newMockNode()
	node.channelsOverride = &clngrpc.ListpeerchannelsResponse{Channels: []*clngrpc.ListpeerchannelsChannels{
		privChan(t, validPeer, "5395494x7x0", "", 40_000_000)}}
	node.createErr = errors.New("createinvoice unavailable")
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	pub := &capturePublisher{}
	svc.eventPublisher = pub

	tx, err := svc.MakeInvoice(context.Background(), 3_000_000, "test", "", 3600, nil)
	if err != nil || tx.Invoice == "" {
		t.Fatalf("receiving must never fail because of hints: %v", err)
	}
	node.mu.Lock()
	n := len(node.invoices)
	node.mu.Unlock()
	if n != 1 {
		t.Fatalf("expected exactly 1 invoice after fallback, got %d", n)
	}
	if countEvents(pub, unreachableWarnName) != 1 {
		t.Fatal("the user is not warned that the invoice may be unreachable")
	}
}

func TestB12_NoHintWithoutPeerPolicyWarns(t *testing.T) {
	node := newMockNode()
	c := privChan(t, validPeer, "5395494x7x0", "", 40_000_000)
	c.Updates = nil // peer's channel_update not received yet
	node.channelsOverride = &clngrpc.ListpeerchannelsResponse{Channels: []*clngrpc.ListpeerchannelsChannels{c}}
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	pub := &capturePublisher{}
	svc.eventPublisher = pub
	if _, err := svc.MakeInvoice(context.Background(), 3_000_000, "test", "", 3600, nil); err != nil {
		t.Fatal(err)
	}
	if len(node.createdBolt11) != 0 || countEvents(pub, unreachableWarnName) != 1 {
		t.Fatal("expected plain invoice plus a warning")
	}
}

func TestB12_PublicChannelAndInsufficientInboundGetNoHint(t *testing.T) {
	node := newMockNode() // default mock channel is public
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	if _, err := svc.MakeInvoice(context.Background(), 3_000_000, "test", "", 3600, nil); err != nil {
		t.Fatal(err)
	}
	if len(node.createdBolt11) != 0 {
		t.Fatal("public channel must keep the plain path")
	}
	hints, usable := privateChannelHints([]*clngrpc.ListpeerchannelsChannels{privChan(t, validPeer, "1x2x3", "", 1_000)}, 3_000_000)
	if len(hints) != 0 || !usable {
		t.Fatalf("channel without enough inbound hinted: %v %v", hints, usable)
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

func TestB12_HintScidPrefersRealThenRemoteAlias(t *testing.T) {
	c := privChan(t, validPeer, "5395580x1x0", "4768803x9718166x50952", 40_000_000)
	if got := hintScid(c); got != "5395580x1x0" {
		t.Fatalf("confirmed channel: got %s, want real scid", got)
	}
	c.ShortChannelId = nil
	remote := "16000000x2x1"
	c.Alias.Remote = &remote
	if got := hintScid(c); got != remote {
		t.Fatalf("unconfirmed: got %s, want alias.remote (the peer's alias)", got)
	}
	c.Alias.Remote = nil
	if got := hintScid(c); got != "4768803x9718166x50952" {
		t.Fatalf("fallback to alias.local: got %s", got)
	}
}
