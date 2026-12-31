package greenlight

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/lightningnetwork/lnd/zpay32"

	"github.com/getAlby/hub/lnclient/cln/clngrpc"
)

// LNURL-pay (LUD-06): the lightning-address server asks for an invoice with an
// empty description and only the sha256 of its metadata. The invoice must
// carry exactly that hash (payers verify it) and otherwise be the node's own
// invoice: its route hints, min_final_cltv, expiry, amount, hash and secret.
// Glow (2026-12-11) failed because the hub had replaced the node's hints with
// one chained 2-hop route, real scids and min_final_cltv 34.

var lnurlMetadata = []byte(`[["text/plain","greenlighttest"]]`)

func lnurlHash() (string, [32]byte) {
	h := sha256.Sum256(lnurlMetadata)
	return hex.EncodeToString(h[:]), h
}

func peerKey(n byte) *btcec.PublicKey {
	var b [32]byte
	b[31] = n
	_, pub := btcec.PrivKeyFromBytes(b[:])
	return pub
}

// nodeRoutes is what lightningd put into the mainnet invoices: one
// single-hop route per peer, scid = the peer's alias.
func nodeRoutes() [][]zpay32.HopHint {
	a, _ := parseScid("16000000x0x2183")
	b, _ := parseScid("16000000x0x18649")
	return [][]zpay32.HopHint{
		{{NodeID: peerKey(1), ChannelID: a, FeeBaseMSat: 0, FeeProportionalMillionths: 1000, CLTVExpiryDelta: 144}},
		{{NodeID: peerKey(2), ChannelID: b, FeeBaseMSat: 0, FeeProportionalMillionths: 0, CLTVExpiryDelta: 80}},
	}
}

// twoPrivateChannels mirrors the mainnet node: Megalith (real scid and the
// peer's alias) and Olympus (no alias reported, real scid only).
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

func twoPrivateChannels(t *testing.T) *clngrpc.ListpeerchannelsResponse {
	c1 := privChan(t, hex.EncodeToString(peerKey(1).SerializeCompressed()), "978850x843x0", "7946795x7368010x38358", 97_000_000)
	remote := "16000000x0x2183"
	c1.Alias.Remote = &remote
	c2 := privChan(t, hex.EncodeToString(peerKey(2).SerializeCompressed()), "979032x591x0", "", 195_000_000)
	return &clngrpc.ListpeerchannelsResponse{Channels: []*clngrpc.ListpeerchannelsChannels{c1, c2}}
}

func decodeTest(t *testing.T, s string) *zpay32.Invoice {
	t.Helper()
	inv, err := zpay32.Decode(s, newRealInvoices(nil).params)
	if err != nil {
		t.Fatalf("bolt11 does not decode: %v", err)
	}
	return inv
}

func nodeInvoiceFor(t *testing.T, node *mockNode, paymentHash string) *zpay32.Invoice {
	t.Helper()
	node.mu.Lock()
	rec, ok := node.invoices[paymentHash]
	node.mu.Unlock()
	if !ok || rec.Bolt11 == nil {
		t.Fatalf("node has no invoice for %s", paymentHash)
	}
	return decodeTest(t, *rec.Bolt11)
}

func TestLnurlHashInvoiceEqualsNodeInvoiceExceptDescription(t *testing.T) {
	node := newMockNode()
	node.real = newRealInvoices(nodeRoutes())
	node.channelsOverride = twoPrivateChannels(t)
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	hashHex, hash := lnurlHash()

	tx, err := svc.MakeInvoice(context.Background(), 100_000, "", hashHex, 0, nil)
	if err != nil {
		t.Fatalf("hash-only MakeInvoice must succeed: %v", err)
	}
	got := decodeTest(t, tx.Invoice)
	nodeInv := nodeInvoiceFor(t, node, tx.PaymentHash)

	if nodeInv.Description == nil || *nodeInv.Description != hashOnlyPlaceholderDescription {
		t.Fatal("the node must hold the placeholder registration")
	}
	if got.DescriptionHash == nil || *got.DescriptionHash != hash || got.Description != nil {
		t.Fatal("the payer's invoice must carry exactly the h tag and no d tag")
	}
	if err := sameExceptDescription(nodeInv, got); err != nil {
		t.Fatalf("invoice differs from the node's beyond d->h: %v", err)
	}
	if !got.Destination.IsEqual(node.real.key.PubKey()) {
		t.Fatal("payee must be the node")
	}
	if got.MinFinalCLTVExpiry() != 144 {
		t.Fatalf("min_final_cltv must be the node's 144, got %d", got.MinFinalCLTVExpiry())
	}
	if len(got.RouteHints) != 2 || len(got.RouteHints[0]) != 1 || len(got.RouteHints[1]) != 1 {
		t.Fatalf("want two single-hop routes, got %+v", got.RouteHints)
	}
	if !routesEqual(got.RouteHints, nodeRoutes()) {
		t.Fatal("the node's own hints (alias scids) must be kept unchanged")
	}
	if got.Expiry().Seconds() != 86400 {
		t.Fatalf("expiry 0 must default to 86400 like LDK, got %v", got.Expiry())
	}
	if hex.EncodeToString(got.PaymentHash[:]) != tx.PaymentHash {
		t.Fatal("payment hash mismatch")
	}
	node.mu.Lock()
	defer node.mu.Unlock()
	if len(node.invoices) != 1 || len(node.createdBolt11) != 0 || len(node.signedBolt11) != 1 {
		t.Fatalf("want one registration, one signinvoice, no createinvoice: %d %d %d", len(node.invoices), len(node.createdBolt11), len(node.signedBolt11))
	}
}

func TestLnurlHashOnlyNodeWithoutHintsGivesNoHints(t *testing.T) {
	node := newMockNode()
	node.real = newRealInvoices(nil)
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	hashHex, hash := lnurlHash()
	tx, err := svc.MakeInvoice(context.Background(), 10_000, "", hashHex, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	inv := decodeTest(t, tx.Invoice)
	if inv.DescriptionHash == nil || *inv.DescriptionHash != hash || len(inv.RouteHints) != 0 {
		t.Fatal("expected a hash invoice without hints")
	}
}

func TestLnurlHashOnlyFailsInsteadOfIssuingWrongInvoice(t *testing.T) {
	node := newMockNode()
	node.real = newRealInvoices(nodeRoutes())
	node.signErr = errors.New("signinvoice unavailable")
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	hashHex, _ := lnurlHash()
	if _, err := svc.MakeInvoice(context.Background(), 10_000, "", hashHex, 3600, nil); err == nil {
		t.Fatal("a payer would reject a plain invoice; the request must fail")
	}
	node.mu.Lock()
	defer node.mu.Unlock()
	if len(node.invoices) != 0 {
		t.Fatalf("registered placeholder invoice left behind: %d", len(node.invoices))
	}
}

func TestLnurlHashRejectsSignedInvoiceThatDiffers(t *testing.T) {
	node := newMockNode()
	node.real = newRealInvoices(nodeRoutes())
	node.real.mutate = func(inv *zpay32.Invoice) { zpay32.PaymentAddr([32]byte{7})(inv) }
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	hashHex, _ := lnurlHash()
	_, err := svc.MakeInvoice(context.Background(), 10_000, "", hashHex, 3600, nil)
	if err == nil || !strings.Contains(err.Error(), "secret") {
		t.Fatalf("a secret mismatch would make the node reject the HTLC; must fail: %v", err)
	}
	node.mu.Lock()
	defer node.mu.Unlock()
	if len(node.invoices) != 0 {
		t.Fatal("registration left behind")
	}
}

func TestLnurlHashOnlyRejectsBadInput(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()
	for _, bad := range []string{"zz", "abcd", strings.Repeat("0", 63)} {
		if _, err := svc.MakeInvoice(context.Background(), 10_000, "", bad, 3600, nil); err == nil {
			t.Fatalf("hash %q must be rejected", bad)
		}
	}
	hashHex, _ := lnurlHash()
	through := validPeer
	if _, err := svc.MakeInvoice(context.Background(), 10_000, "", hashHex, 3600, &through); err == nil {
		t.Fatal("through_node_pubkey with a hash-only request must be rejected")
	}
}

func TestLnurlHashOnlyAboveInboundIsRefused(t *testing.T) {
	node := newMockNode()
	small := uint64(1_000)
	node.receivable = &small
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	hashHex, _ := lnurlHash()
	if _, err := svc.MakeInvoice(context.Background(), 5_000_000, "", hashHex, 3600, nil); err == nil {
		t.Fatal("JIT cannot serve a hash-only invoice")
	}
}

// LDK (ldk.go MakeInvoice) puts a non-empty description into the d tag and
// does not use the hash; so does the Greenlight backend.
func TestDescriptionAndHashUsesDescriptionLikeLDK(t *testing.T) {
	node := newMockNode()
	node.real = newRealInvoices(nodeRoutes())
	node.channelsOverride = twoPrivateChannels(t)
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	other := sha256.Sum256([]byte("unrelated"))
	tx, err := svc.MakeInvoice(context.Background(), 3_000_000, "coffee", hex.EncodeToString(other[:]), 3600, nil)
	if err != nil {
		t.Fatal(err)
	}
	inv := decodeTest(t, tx.Invoice)
	if inv.Description == nil || *inv.Description != "coffee" || inv.DescriptionHash != nil {
		t.Fatal("description must win (d tag), as on LDK")
	}
	if !routesEqual(inv.RouteHints, nodeRoutes()) || inv.MinFinalCLTVExpiry() != 144 {
		t.Fatal("the node's invoice must be returned unchanged")
	}
	node.mu.Lock()
	defer node.mu.Unlock()
	if len(node.signedBolt11) != 0 || len(node.createdBolt11) != 0 {
		t.Fatal("a description invoice must not be re-signed")
	}
}

func TestLsps2OpeningFeeOverflowGuard(t *testing.T) {
	// ppm ~1.8e13 wrapped the old guard and produced a 1000 msat fee; the
	// exact fee is 1.8e15 msat (the quote check then refuses it)
	if fee, ok := lsps2OpeningFee(100_000_000, 1000, 18_446_744_073_716); !ok || fee != 1_844_674_407_371_600 {
		t.Fatalf("fee must be exact, not wrapped: %d %v", fee, ok)
	}
	if err := checkJitQuote(100_000_000, 1_844_674_407_371_600, 0, 0); err == nil {
		t.Fatal("the quote check must refuse a fee above the amount")
	}
	if _, ok := lsps2OpeningFee(1<<63, 0, 1<<40); ok {
		t.Fatal("overflow must be rejected")
	}
	if fee, ok := lsps2OpeningFee(100_000_000, 1000, 10_000); !ok || fee != 1_000_000 {
		t.Fatalf("normal fee wrong: %d %v", fee, ok)
	}
	if fee, ok := lsps2OpeningFee(1_000_001, 0, 1); !ok || fee != 2 {
		t.Fatalf("must round up: %d %v", fee, ok)
	}
	if fee, ok := lsps2OpeningFee(5, 7_000, 0); !ok || fee != 7_000 {
		t.Fatalf("min fee: %d %v", fee, ok)
	}
}

func TestJitSettleUsesRememberedAmountForSkimCheck(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()
	const full, fee = uint64(100_000_000), uint64(2_000_000)
	svc.rememberJitInvoice("aa", full, fee)
	// the node's invoice is already reduced by the fee; the LSP skims 1.5x more
	res := svc.verifyJitSettle("aa", full-fee, full-fee-1_500_000, nil)
	if !res.Violation {
		t.Fatal("a skim beyond the advertised fee went unnoticed")
	}
}

func TestJitSettleRevokesLspApproval(t *testing.T) {
	node := newMockNode()
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	svc.rememberJitInvoice("aa", 10_000_000, 1_000_000)
	svc.setJitLsp("aa", "lsp1")
	svc.rememberJitInvoice("bb", 10_000_000, 1_000_000)
	svc.setJitLsp("bb", "lsp1")

	svc.verifyJitSettle("aa", 9_000_000, 9_000_000, nil)
	node.mu.Lock()
	first := append([][]string(nil), node.deletedKeys...)
	node.mu.Unlock()
	if len(first) != 1 || strings.Join(first[0], "/") != "lsps/invoice/aa" {
		t.Fatalf("only the per-invoice record may go while another invoice is pending: %v", first)
	}

	svc.verifyJitSettle("bb", 9_000_000, 9_000_000, nil)
	node.mu.Lock()
	all := node.deletedKeys
	node.mu.Unlock()
	got := make([]string, 0, len(all))
	for _, k := range all {
		got = append(got, strings.Join(k, "/"))
	}
	want := "lsps/invoice/aa lsps/invoice/bb lsps/client/lsp1"
	if strings.Join(got, " ") != want {
		t.Fatalf("deleted %v, want %s", got, want)
	}
}
