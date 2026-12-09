package greenlight

import (
	"context"
	"crypto/sha256"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/ecdsa"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/lightningnetwork/lnd/lnwire"
	"github.com/lightningnetwork/lnd/zpay32"

	"github.com/getAlby/hub/events"
	"github.com/getAlby/hub/lnclient/cln/clngrpc"
	"github.com/getAlby/hub/logger"
)

// Route hints for private channels (live testnet B12).
//
// Every Greenlight channel is private. lightningd's invoice RPC adds an `r`
// route hint only for channels it rates as useful incoming routes, and it
// classifies a channel to a peer that has no public channels (an unannounced
// peer, like the LSP or SATLOOT) as a dead end: no hint, even when
// exposeprivatechannels names the channel. A payer without gossip for the
// peer then fails with "Unknown destination node", although the payer may
// well be able to reach the peer (a direct channel, or the peer's own hint).
//
// A hint is only a statement "to reach me, forward via <peer> over <scid>
// with <fee/cltv>". The dead-end rule is lightningd's judgement of
// usefulness, not a correctness requirement, so the hub states the hint
// itself. lightningd still creates, stores and signs the invoice:
//  1. `invoice` registers it and returns the payment_secret lightningd will
//     later demand on the incoming HTLC (it cannot be chosen freely),
//  2. the unpaid invoice is deleted,
//  3. `createinvoice` registers the same hash and secret from a bolt11
//     carrying the hints; lightningd replaces our throwaway signature with
//     the node's (verified live: payee = node id, secret preserved).
// Any failure falls back to the plain invoice, so a hint problem can never
// prevent receiving.

const (
	maxRouteHints       = 3 // BOLT 11 readers handle few; each hint is ~51 bytes
	hintedMinFinalCltv  = 34
	unreachableWarnGap  = 10 * time.Minute
	unreachableWarnName = "nwc_gl_invoice_may_be_unreachable"
)

// parseScid converts "BxTxO" (block x tx x output) to the BOLT 7 uint64.

// hintScid is the channel id to put in a route hint.
func hintScid(c *clngrpc.ListpeerchannelsChannels) string {
	if c.ShortChannelId != nil && *c.ShortChannelId != "" {
		return *c.ShortChannelId
	}
	if c.Alias != nil {
		if c.Alias.Remote != nil && *c.Alias.Remote != "" {
			return *c.Alias.Remote
		}
		if c.Alias.Local != nil {
			return *c.Alias.Local
		}
	}
	return ""
}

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

// privateChannelHints builds hop hints from usable private channels with
// enough inbound for amountMsat (0 = any). usable reports whether any
// usable private channel exists at all (to tell "no hint needed" from
// "hint impossible").
func privateChannelHints(channels []*clngrpc.ListpeerchannelsChannels, amountMsat uint64) (hints []zpay32.HopHint, usable bool) {
	type cand struct {
		hop        zpay32.HopHint
		receivable uint64
	}
	var cands []cand
	for _, c := range channels {
		if c == nil || c.State != clngrpc.ChannelState_ChanneldNormal || !c.PeerConnected || !c.GetPrivate() {
			continue
		}
		usable = true
		recv := msatU(c.ReceivableMsat)
		if amountMsat > 0 && recv < amountMsat {
			continue
		}
		// The scid in the hint is looked up by the forwarding peer, so
		// it must be an id that peer has in its channel map:
		// the confirmed short_channel_id first, else the alias the peer
		// itself assigned (alias.remote). alias.local is what we sent
		// them; live testnet (B12): SATLOOT returned unknown_next_peer
		// for it and the payment failed.
		scidStr := hintScid(c)
		scid, ok := parseScid(scidStr)
		if !ok {
			continue
		}
		// fee and cltv the peer charges to forward to us: their update
		if c.Updates == nil || c.Updates.Remote == nil || c.Updates.Remote.CltvExpiryDelta == 0 {
			continue
		}
		peer, err := btcec.ParsePubKey(c.PeerId)
		if err != nil {
			continue
		}
		u := c.Updates.Remote
		cands = append(cands, cand{zpay32.HopHint{
			NodeID: peer, ChannelID: scid,
			FeeBaseMSat:               uint32(min(msatU(u.FeeBaseMsat), 1<<32-1)),
			FeeProportionalMillionths: u.FeeProportionalMillionths,
			CLTVExpiryDelta:           uint16(min(u.CltvExpiryDelta, 1<<16-1)),
		}, recv})
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].receivable > cands[j].receivable })
	for i := 0; i < len(cands) && i < maxRouteHints; i++ {
		hints = append(hints, cands[i].hop)
	}
	return hints, usable
}

func msatU(a *clngrpc.Amount) uint64 {
	if a == nil {
		return 0
	}
	return a.Msat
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

type hintState struct {
	mu       sync.Mutex
	lastWarn time.Time
}

func (g *GreenlightService) warnMayBeUnreachable(reason string) {
	g.hintWarn.mu.Lock()
	due := time.Since(g.hintWarn.lastWarn) > unreachableWarnGap
	if due {
		g.hintWarn.lastWarn = time.Now()
	}
	g.hintWarn.mu.Unlock()
	logger.Logger.WithField("reason", reason).Warn("greenlight invoice has no route hint for the private channel; payers without gossip for the peer may fail with 'Unknown destination node'")
	if due {
		g.publish(&events.Event{Event: unreachableWarnName, Properties: map[string]interface{}{"reason": reason, "node_type": "GREENLIGHT"}})
	}
}

// invoiceWithHints creates the invoice with route hints. ok=false means the
// caller must create a plain invoice (nothing was left registered).
func (g *GreenlightService) invoiceWithHints(ctx context.Context, req *clngrpc.InvoiceRequest, amountMsat uint64, description string, hints []zpay32.HopHint) (*clngrpc.InvoiceResponse, bool) {
	first, err := g.client.Invoice(ctx, req)
	if err != nil || len(first.PaymentSecret) != 32 {
		// Invoice itself failed (or gave no secret): let the plain path
		// report/handle it. Nothing hinted exists.
		if err == nil {
			g.deleteUnpaid(ctx, req.Label)
		}
		return nil, false
	}
	var secret, hash [32]byte
	copy(secret[:], first.PaymentSecret)
	copy(hash[:], first.PaymentHash)
	if _, err := g.client.DelInvoice(ctx, &clngrpc.DelinvoiceRequest{Label: req.Label, Status: clngrpc.DelinvoiceRequest_UNPAID}); err != nil {
		// still registered unhinted: keep it as the result of the plain
		// path would be a duplicate-label error, so tell the caller to
		// reuse it
		logger.Logger.WithError(err).Warn("greenlight: cannot swap invoice for hinted one; keeping the plain invoice")
		return first, true
	}
	expiry := uint64(3600)
	if req.Expiry != nil {
		expiry = *req.Expiry
	}
	str, err := buildHintedBolt11(g.chainParams(), hash, secret, amountMsat, description, expiry, hints)
	if err == nil {
		var resp *clngrpc.CreateinvoiceResponse
		resp, err = g.client.CreateInvoice(ctx, &clngrpc.CreateinvoiceRequest{Invstring: str, Label: req.Label, Preimage: req.Preimage})
		if err == nil && resp.Bolt11 != nil && *resp.Bolt11 != "" {
			return &clngrpc.InvoiceResponse{Bolt11: *resp.Bolt11, PaymentHash: resp.PaymentHash, ExpiresAt: resp.ExpiresAt, PaymentSecret: first.PaymentSecret}, true
		}
		if err == nil {
			err = fmt.Errorf("createinvoice returned no bolt11")
			g.deleteUnpaid(ctx, req.Label)
		}
	}
	logger.Logger.WithError(err).Warn("greenlight: hinted invoice failed, falling back to a plain invoice")
	return nil, false
}

func (g *GreenlightService) deleteUnpaid(ctx context.Context, label string) {
	_, _ = g.client.DelInvoice(ctx, &clngrpc.DelinvoiceRequest{Label: label, Status: clngrpc.DelinvoiceRequest_UNPAID})
}

// tryHintedInvoice returns a hinted invoice, or nil when the plain path
// should run (no private channel, or hints impossible/failed).
func (g *GreenlightService) tryHintedInvoice(ctx context.Context, req *clngrpc.InvoiceRequest, amountMsat uint64, description string) *clngrpc.InvoiceResponse {
	lpc, err := g.client.ListPeerChannels(ctx, &clngrpc.ListpeerchannelsRequest{})
	if err != nil {
		return nil
	}
	hints, usable := privateChannelHints(lpc.Channels, amountMsat)
	if !usable {
		return nil
	}
	if len(hints) == 0 {
		g.warnMayBeUnreachable("a private channel exists but the peer's fee/cltv update is not known yet")
		return nil
	}
	resp, ok := g.invoiceWithHints(ctx, req, amountMsat, description, hints)
	if !ok {
		g.warnMayBeUnreachable("hinted invoice creation failed")
		return nil
	}
	return resp
}

func (g *GreenlightService) warnMayBeUnreachableIfPrivate(ctx context.Context, reason string) {
	if lpc, err := g.client.ListPeerChannels(ctx, &clngrpc.ListpeerchannelsRequest{}); err == nil {
		if _, usable := privateChannelHints(lpc.Channels, 0); usable {
			g.warnMayBeUnreachable(reason)
		}
	}
}
