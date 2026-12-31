package greenlight

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/ecdsa"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/lightningnetwork/lnd/lnwire"
	"github.com/lightningnetwork/lnd/zpay32"

	"github.com/getAlby/hub/lnclient/cln/clngrpc"
	"github.com/getAlby/hub/logger"
)

// Route hints come from the node, as with LDK: lightningd adds a single-hop
// r hint per usable private channel (MakeInvoice names them in
// exposeprivatechannels), using the peer's scid alias and the node's own
// min_final_cltv, which it also enforces. Every node-issued mainnet invoice
// so far carried such hints. The hub only builds an invoice itself for an
// LSPS2 JIT channel (buildHintedBolt11) and re-encodes the node's invoice
// for a description_hash-only request (hashedInvoice).

const hintedMinFinalCltv = 34 // LSPS2 JIT invoice only

// addMissingRouteHints adds route hints when lightningd issued none. On
// testnet the peers report no remote scid alias, and lightningd then leaves
// private channels out of the invoice even when exposeprivatechannels names
// them, so the payer fails with "Unknown destination node". The hub adds one
// single-hop hint per connected private channel with inbound capacity: the
// peer's remote alias if known, otherwise the real scid (verified live on
// testnet), with the peer's own forwarding fees and cltv delta. The node's
// other fields, including min_final_cltv, are kept and the node re-signs.
// Invoices that already carry hints are returned unchanged.
func (g *GreenlightService) addMissingRouteHints(ctx context.Context, bolt11 string, throughNodePubkey *string) string {
	inv, err := zpay32.Decode(bolt11, g.chainParams())
	if err != nil || inv.PaymentHash == nil {
		return bolt11
	}
	lpc, err := g.client.ListPeerChannels(ctx, &clngrpc.ListpeerchannelsRequest{})
	if err != nil {
		return bolt11
	}
	// Keep the node's own hints; add one for each receivable private
	// channel the node left out (testnet: the node hints the 1ML channel,
	// which has no inbound, but not the coinbin channel, which has).
	hints := append([][]zpay32.HopHint{}, inv.RouteHints...)
	present := map[string]bool{}
	for _, r := range inv.RouteHints {
		for _, hop := range r {
			if hop.NodeID != nil {
				present[string(hop.NodeID.SerializeCompressed())] = true
			}
		}
	}
	added := false
	for _, ch := range lpc.Channels {
		if ch == nil || ch.State != clngrpc.ChannelState_ChanneldNormal || !ch.PeerConnected || !ch.GetPrivate() {
			continue
		}
		if throughNodePubkey != nil && hex.EncodeToString(ch.PeerId) != strings.ToLower(*throughNodePubkey) {
			continue
		}
		if ch.GetReceivableMsat().GetMsat() == 0 || ch.GetUpdates().GetRemote() == nil {
			continue
		}
		scidStr := ch.GetShortChannelId()
		if remote := ch.GetAlias().GetRemote(); remote != "" {
			scidStr = remote
		}
		scid, ok := parseScid(scidStr)
		pk, perr := btcec.ParsePubKey(ch.PeerId)
		if !ok || perr != nil {
			continue
		}
		if present[string(pk.SerializeCompressed())] {
			continue
		}
		present[string(pk.SerializeCompressed())] = true
		added = true
		ru := ch.GetUpdates().GetRemote()
		hints = append(hints, []zpay32.HopHint{{
			NodeID:                    pk,
			ChannelID:                 scid,
			FeeBaseMSat:               uint32(ru.GetFeeBaseMsat().GetMsat()),
			FeeProportionalMillionths: ru.GetFeeProportionalMillionths(),
			CLTVExpiryDelta:           uint16(ru.GetCltvExpiryDelta()),
		}})
	}
	if !added {
		return bolt11
	}
	unsigned, err := withRouteHints(g.chainParams(), inv, hints)
	if err != nil {
		return bolt11
	}
	signed, err := g.client.SignInvoice(ctx, &clngrpc.SigninvoiceRequest{Invstring: unsigned})
	if err != nil {
		return bolt11
	}
	got, err := zpay32.Decode(signed.Bolt11, g.chainParams())
	if err != nil || !routesEqual(got.RouteHints, hints) {
		return bolt11
	}
	if err := sameExceptHints(inv, got); err != nil {
		logger.Logger.WithError(err).Warn("greenlight: hinted invoice differs from the node's, keeping the node's invoice")
		return bolt11
	}
	return signed.Bolt11
}

// withRouteHints re-encodes the node's invoice field for field, adding hints.
func withRouteHints(params *chaincfg.Params, node *zpay32.Invoice, hints [][]zpay32.HopHint) (string, error) {
	opts := []func(*zpay32.Invoice){
		zpay32.Expiry(node.Expiry()),
		zpay32.CLTVExpiry(node.MinFinalCLTVExpiry()),
	}
	if node.Description != nil {
		opts = append(opts, zpay32.Description(*node.Description))
	} else if node.DescriptionHash != nil {
		opts = append(opts, zpay32.DescriptionHash(*node.DescriptionHash))
	}
	if node.PaymentAddr.IsSome() {
		opts = append(opts, zpay32.PaymentAddr(node.PaymentAddr.UnsafeFromSome()))
	}
	if node.Features != nil {
		opts = append(opts, zpay32.Features(node.Features))
	}
	if node.MilliSat != nil {
		opts = append(opts, zpay32.Amount(*node.MilliSat))
	}
	if node.FallbackAddr != nil {
		opts = append(opts, zpay32.FallbackAddr(node.FallbackAddr))
	}
	if len(node.Metadata) > 0 {
		opts = append(opts, zpay32.Metadata(node.Metadata))
	}
	for _, r := range hints {
		opts = append(opts, zpay32.RouteHint(r))
	}
	inv, err := zpay32.NewInvoice(params, *node.PaymentHash, node.Timestamp, opts...)
	if err != nil {
		return "", err
	}
	k, err := btcec.NewPrivateKey()
	if err != nil {
		return "", err
	}
	return inv.Encode(zpay32.MessageSigner{SignCompact: func(msg []byte) ([]byte, error) {
		h := sha256.Sum256(msg)
		return ecdsa.SignCompact(k, h[:], true), nil
	}})
}

// sameExceptHints checks that got is the node's invoice with only route hints added.
func sameExceptHints(node, got *zpay32.Invoice) error {
	switch {
	case got.Destination == nil || node.Destination == nil || !got.Destination.IsEqual(node.Destination):
		return errors.New("payee differs from the node")
	case got.PaymentHash == nil || *got.PaymentHash != *node.PaymentHash:
		return errors.New("payment hash differs from the node's invoice")
	case got.PaymentAddr.UnwrapOr([32]byte{}) != node.PaymentAddr.UnwrapOr([32]byte{}):
		return errors.New("payment secret differs from the node's invoice")
	case (got.MilliSat == nil) != (node.MilliSat == nil) || (got.MilliSat != nil && *got.MilliSat != *node.MilliSat):
		return errors.New("amount differs from the node's invoice")
	case !got.Timestamp.Equal(node.Timestamp) || got.Expiry() != node.Expiry():
		return errors.New("timestamp or expiry differs from the node's invoice")
	case got.MinFinalCLTVExpiry() != node.MinFinalCLTVExpiry():
		return errors.New("min_final_cltv differs from the node's invoice")
	case !featuresEqual(got.Features, node.Features):
		return errors.New("features differ from the node's invoice")
	case (got.Description == nil) != (node.Description == nil) || (got.Description != nil && *got.Description != *node.Description):
		return errors.New("description differs from the node's invoice")
	case (got.DescriptionHash == nil) != (node.DescriptionHash == nil) || (got.DescriptionHash != nil && *got.DescriptionHash != *node.DescriptionHash):
		return errors.New("description hash differs from the node's invoice")
	}
	return nil
}

// parseScid converts "BxTxO" (block x tx x output) to the BOLT 7 uint64.
func parseScid(s string) (uint64, bool) {
	p := strings.Split(s, "x")
	if len(p) != 3 {
		return 0, false
	}
	b, e1 := strconv.ParseUint(p[0], 10, 32)
	t, e2 := strconv.ParseUint(p[1], 10, 32)
	o, e3 := strconv.ParseUint(p[2], 10, 16)
	if e1 != nil || e2 != nil || e3 != nil || b >= 1<<24 || t >= 1<<24 {
		return 0, false
	}
	return b<<40 | t<<16 | o, true
}

// buildHintedBolt11 encodes the invoice with hints. The signature is a
// throwaway: createinvoice re-signs with the node key.
func buildHintedBolt11(params *chaincfg.Params, hash [32]byte, secret [32]byte, amountMsat uint64,
	description string, expirySec uint64, hints []zpay32.HopHint) (string, error) {
	fv := lnwire.NewRawFeatureVector(lnwire.TLVOnionPayloadRequired, lnwire.PaymentAddrRequired, lnwire.MPPOptional)
	opts := []func(*zpay32.Invoice){
		zpay32.Description(description),
		zpay32.PaymentAddr(secret),
		zpay32.Features(lnwire.NewFeatureVector(fv, lnwire.Features)),
		zpay32.Expiry(time.Duration(expirySec) * time.Second),
		zpay32.CLTVExpiry(hintedMinFinalCltv),
	}
	if amountMsat > 0 {
		opts = append(opts, zpay32.Amount(lnwire.MilliSatoshi(amountMsat)))
	}
	if len(hints) > 0 {
		opts = append(opts, zpay32.RouteHint(hints))
	}
	inv, err := zpay32.NewInvoice(params, hash, time.Now(), opts...)
	if err != nil {
		return "", err
	}
	k, err := btcec.NewPrivateKey()
	if err != nil {
		return "", err
	}
	return inv.Encode(zpay32.MessageSigner{SignCompact: func(msg []byte) ([]byte, error) {
		h := sha256.Sum256(msg)
		return ecdsa.SignCompact(k, h[:], true), nil
	}})
}

func (g *GreenlightService) chainParams() *chaincfg.Params {
	switch g.config.Network {
	case "bitcoin", "mainnet":
		return &chaincfg.MainNetParams
	case "regtest":
		return &chaincfg.RegressionNetParams
	default:
		return &chaincfg.TestNet3Params
	}
}

func (g *GreenlightService) deleteUnpaid(ctx context.Context, label string) {
	_, _ = g.client.DelInvoice(ctx, &clngrpc.DelinvoiceRequest{Label: label, Status: clngrpc.DelinvoiceRequest_UNPAID})
}

// hashOnlyPlaceholderDescription is registered with the node for a hash-only
// invoice. lightningd requires a description, but the invoice handed to the
// payer carries only the description hash.
const hashOnlyPlaceholderDescription = "LNURL-pay invoice (description hash)"

// hashedInvoice serves a description_hash-only request (LNURL-pay, LUD-06),
// like LDK's Bolt11InvoiceDescription::Hash. lightningd cannot issue an h-tag
// invoice for an arbitrary hash, so:
//  1. invoice registers the payment with a placeholder description,
//  2. the node's invoice is re-encoded unchanged except d -> h,
//  3. signinvoice signs it with the node key,
//  4. the signed invoice is checked against the node's (sameExceptDescription).
//
// Any failure deletes the registration and returns an error: the node's
// invoice itself carries a description that does not hash to dh, so the payer
// would reject it.
func (g *GreenlightService) hashedInvoice(ctx context.Context, req *clngrpc.InvoiceRequest, dh [32]byte) (*clngrpc.InvoiceResponse, error) {
	no := false
	registered := &clngrpc.InvoiceRequest{
		Description:           hashOnlyPlaceholderDescription,
		Label:                 req.Label,
		Preimage:              req.Preimage,
		Expiry:                req.Expiry,
		AmountMsat:            req.AmountMsat,
		Deschashonly:          &no,
		Exposeprivatechannels: req.Exposeprivatechannels,
	}
	first, err := g.client.Invoice(ctx, registered)
	if err != nil {
		return nil, fmt.Errorf("invoice failed: %w", err)
	}
	fail := func(cause error) (*clngrpc.InvoiceResponse, error) {
		g.deleteUnpaid(ctx, req.Label)
		return nil, cause
	}
	nodeInv, err := zpay32.Decode(first.Bolt11, g.chainParams())
	if err != nil {
		return fail(fmt.Errorf("decode node invoice: %w", err))
	}
	if nodeInv.PaymentHash == nil || !bytes.Equal(nodeInv.PaymentHash[:], first.PaymentHash) ||
		len(first.PaymentSecret) != 32 || nodeInv.PaymentAddr.UnwrapOr([32]byte{}) != [32]byte(first.PaymentSecret) {
		return fail(errors.New("node invoice hash or secret differs from the registration"))
	}
	unsigned, err := withDescriptionHash(g.chainParams(), nodeInv, dh)
	if err != nil {
		return fail(fmt.Errorf("build invoice: %w", err))
	}
	signed, err := g.client.SignInvoice(ctx, &clngrpc.SigninvoiceRequest{Invstring: unsigned})
	if err != nil {
		return fail(fmt.Errorf("signinvoice: %w", err))
	}
	got, err := zpay32.Decode(signed.Bolt11, g.chainParams())
	if err != nil {
		return fail(fmt.Errorf("decode signed invoice: %w", err))
	}
	if got.DescriptionHash == nil || *got.DescriptionHash != dh || got.Description != nil {
		return fail(errors.New("signed invoice does not carry exactly the description hash"))
	}
	if err := sameExceptDescription(nodeInv, got); err != nil {
		return fail(err)
	}
	return &clngrpc.InvoiceResponse{Bolt11: signed.Bolt11, PaymentHash: first.PaymentHash, ExpiresAt: first.ExpiresAt, PaymentSecret: first.PaymentSecret}, nil
}

// withDescriptionHash re-encodes the node's invoice field for field (hash,
// secret, amount, timestamp, expiry, min_final_cltv, features, route hints,
// fallback, metadata) with an h tag instead of the d tag. The signature is a
// throwaway; signinvoice re-signs it.
func withDescriptionHash(params *chaincfg.Params, node *zpay32.Invoice, dh [32]byte) (string, error) {
	if node.PaymentHash == nil {
		return "", errors.New("node invoice has no payment hash")
	}
	opts := []func(*zpay32.Invoice){
		zpay32.DescriptionHash(dh),
		zpay32.Expiry(node.Expiry()),
		zpay32.CLTVExpiry(node.MinFinalCLTVExpiry()),
	}
	if node.PaymentAddr.IsSome() {
		opts = append(opts, zpay32.PaymentAddr(node.PaymentAddr.UnsafeFromSome()))
	}
	if node.Features != nil {
		opts = append(opts, zpay32.Features(node.Features))
	}
	if node.MilliSat != nil {
		opts = append(opts, zpay32.Amount(*node.MilliSat))
	}
	if node.FallbackAddr != nil {
		opts = append(opts, zpay32.FallbackAddr(node.FallbackAddr))
	}
	if len(node.Metadata) > 0 {
		opts = append(opts, zpay32.Metadata(node.Metadata))
	}
	for _, r := range node.RouteHints {
		opts = append(opts, zpay32.RouteHint(r))
	}
	inv, err := zpay32.NewInvoice(params, *node.PaymentHash, node.Timestamp, opts...)
	if err != nil {
		return "", err
	}
	k, err := btcec.NewPrivateKey()
	if err != nil {
		return "", err
	}
	return inv.Encode(zpay32.MessageSigner{SignCompact: func(msg []byte) ([]byte, error) {
		h := sha256.Sum256(msg)
		return ecdsa.SignCompact(k, h[:], true), nil
	}})
}

// sameExceptDescription checks that got is the node's invoice with only the
// description tag replaced. A different hash or secret would make the node
// reject the HTLC (incorrect_or_unknown_payment_details).
func sameExceptDescription(node, got *zpay32.Invoice) error {
	switch {
	case got.Destination == nil || node.Destination == nil || !got.Destination.IsEqual(node.Destination):
		return errors.New("payee differs from the node")
	case got.PaymentHash == nil || *got.PaymentHash != *node.PaymentHash:
		return errors.New("payment hash differs from the node's invoice")
	case got.PaymentAddr.UnwrapOr([32]byte{}) != node.PaymentAddr.UnwrapOr([32]byte{}):
		return errors.New("payment secret differs from the node's invoice")
	case (got.MilliSat == nil) != (node.MilliSat == nil) || (got.MilliSat != nil && *got.MilliSat != *node.MilliSat):
		return errors.New("amount differs from the node's invoice")
	case !got.Timestamp.Equal(node.Timestamp) || got.Expiry() != node.Expiry():
		return errors.New("timestamp or expiry differs from the node's invoice")
	case got.MinFinalCLTVExpiry() != node.MinFinalCLTVExpiry():
		return errors.New("min_final_cltv differs from the node's invoice")
	case !featuresEqual(got.Features, node.Features):
		return errors.New("features differ from the node's invoice")
	case !routesEqual(got.RouteHints, node.RouteHints):
		return errors.New("route hints differ from the node's invoice")
	}
	return nil
}

func routesEqual(a, b [][]zpay32.HopHint) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if len(a[i]) != len(b[i]) {
			return false
		}
		for j := range a[i] {
			x, y := a[i][j], b[i][j]
			if x.NodeID == nil || y.NodeID == nil || !x.NodeID.IsEqual(y.NodeID) || x.ChannelID != y.ChannelID ||
				x.FeeBaseMSat != y.FeeBaseMSat || x.FeeProportionalMillionths != y.FeeProportionalMillionths ||
				x.CLTVExpiryDelta != y.CLTVExpiryDelta {
				return false
			}
		}
	}
	return true
}

func featuresEqual(a, b *lnwire.FeatureVector) bool {
	if a == nil || b == nil {
		return a == b
	}
	var ba, bb bytes.Buffer
	if a.RawFeatureVector.Encode(&ba) != nil || b.RawFeatureVector.Encode(&bb) != nil {
		return false
	}
	return bytes.Equal(ba.Bytes(), bb.Bytes())
}
