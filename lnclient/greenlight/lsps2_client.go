package greenlight

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/bits"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/lightningnetwork/lnd/zpay32"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/getAlby/hub/lnclient/cln/clngrpc"
)

// B9: LSPS2 client run by the hub itself.
//
// Greenlight's LspInvoice draws the preimage inside the node, so the hub can
// never know it. Everything LspInvoice does is reachable from the hub though:
//   - LSPS2 JSON-RPC is carried in BOLT8 custom messages (type 37913):
//     SendCustomMsg (cln-grpc) out, /greenlight.Node/StreamCustommsg in.
//   - The node's own lsps plugin is driven only by two datastore records that
//     lsps-lsps2-approve writes: ["lsps","client",<lsp>] allows the LSP's
//     zero-conf channel, ["lsps","invoice",<hash>] lets the htlc_accepted hook
//     take the fee-reduced HTLC. cln-grpc Datastore writes both.
//   - The invoice that lightningd knows has the reduced amount; the payer gets
//     the full amount with a hint to the LSP's JIT scid, signed by the node
//     (SignInvoice), exactly like the plugin.
// The hub chooses the preimage, so the invoice carries it (LDK parity).

const lspsCustomMsgType = 37913

type lspsStreamCodec struct{}

func (lspsStreamCodec) Name() string                  { return "proto" }
func (lspsStreamCodec) Marshal(v any) ([]byte, error) { return *(v.(*[]byte)), nil }
func (lspsStreamCodec) Unmarshal(b []byte, v any) error {
	*(v.(*[]byte)) = append([]byte(nil), b...)
	return nil
}

var lspsReqID atomic.Uint64

// lspsCall sends one LSPS JSON-RPC request to the LSP and waits for its reply.
func (g *GreenlightService) lspsCall(ctx context.Context, lsp []byte, method string, params any, out any) error {
	if g.conn == nil {
		return errors.New("no greenlight connection")
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	stream, err := g.conn.NewStream(cctx, &grpc.StreamDesc{ServerStreams: true}, "/greenlight.Node/StreamCustommsg", grpc.ForceCodec(lspsStreamCodec{}))
	if err != nil {
		return err
	}
	empty := []byte{}
	if err := stream.SendMsg(&empty); err != nil {
		return err
	}
	_ = stream.CloseSend()

	id := fmt.Sprintf("alby-hub-%d-%d", time.Now().UnixNano(), lspsReqID.Add(1))
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		return err
	}
	msg := append([]byte{byte(lspsCustomMsgType >> 8), byte(lspsCustomMsgType & 0xff)}, body...)

	type reply struct {
		raw []byte
		err error
	}
	ch := make(chan reply, 1)
	go func() {
		for {
			var b []byte
			if err := stream.RecvMsg(&b); err != nil {
				ch <- reply{err: err}
				return
			}
			peer, payload := decodeCustommsg(b)
			if hex.EncodeToString(peer) != hex.EncodeToString(lsp) || len(payload) < 2 {
				continue
			}
			var env struct {
				ID    string          `json:"id"`
				Error json.RawMessage `json:"error"`
				Res   json.RawMessage `json:"result"`
			}
			if json.Unmarshal(payload[2:], &env) != nil || env.ID != id {
				continue
			}
			if len(env.Error) > 0 && string(env.Error) != "null" {
				ch <- reply{err: fmt.Errorf("lsp error: %s", env.Error)}
				return
			}
			ch <- reply{raw: env.Res}
			return
		}
	}()
	// give the node a moment to register the stream before the request
	time.Sleep(300 * time.Millisecond)
	if _, err := g.client.SendCustomMsg(cctx, &clngrpc.SendcustommsgRequest{NodeId: lsp, Msg: msg}); err != nil {
		return fmt.Errorf("send to lsp: %w", err)
	}
	select {
	case r := <-ch:
		if r.err != nil {
			return r.err
		}
		return json.Unmarshal(r.raw, out)
	case <-cctx.Done():
		return fmt.Errorf("lsp %s did not answer %s: %w", hex.EncodeToString(lsp)[:8], method, cctx.Err())
	}
}

func decodeCustommsg(b []byte) (peer, payload []byte) {
	for len(b) > 0 {
		num, _, n := protowire.ConsumeTag(b)
		if n < 0 {
			return
		}
		b = b[n:]
		v, m := protowire.ConsumeBytes(b)
		if m < 0 {
			return
		}
		b = b[m:]
		switch num {
		case 1:
			peer = v
		case 2:
			payload = v
		}
	}
	return
}

type lsps2FeeParams struct {
	MinFeeMsat         string `json:"min_fee_msat"`
	Proportional       uint64 `json:"proportional"`
	ValidUntil         string `json:"valid_until"`
	MinPaymentSizeMsat string `json:"min_payment_size_msat"`
	MaxPaymentSizeMsat string `json:"max_payment_size_msat"`
}

// lsps2OpeningFee is the LSPS2 fee: max(min_fee, ceil(amount*ppm/1e6)).
//
// ppm comes from the LSP, so the product is computed in 128 bits: the former
// guard (amount > MaxUint64/ppm - 1e6) wrapped for ppm above ~1.8e13 and
// let amount*ppm overflow to a tiny fee.
func lsps2OpeningFee(amountMsat, minFeeMsat, ppm uint64) (uint64, bool) {
	hi, lo := bits.Mul64(amountMsat, ppm)
	lo, carry := bits.Add64(lo, 999_999, 0)
	hi += carry
	if hi >= 1_000_000 {
		return 0, false // quotient does not fit in 64 bits
	}
	prop, _ := bits.Div64(hi, lo, 1_000_000)
	return max(minFeeMsat, prop), true
}

// lsps2PickParams returns the first unexpired menu entry (LSPS2 lists the
// cheapest first) plus its raw JSON, which buy must echo unchanged.
func lsps2PickParams(menu []json.RawMessage, now time.Time) (*lsps2FeeParams, json.RawMessage, error) {
	for _, raw := range menu {
		var p lsps2FeeParams
		if json.Unmarshal(raw, &p) != nil {
			continue
		}
		until, err := time.Parse(time.RFC3339, p.ValidUntil)
		if err != nil || until.Before(now.Add(time.Minute)) {
			continue
		}
		return &p, raw, nil
	}
	return nil, nil, errors.New("the LSP offered no unexpired opening-fee parameters")
}

type lsps2Invoice struct {
	Bolt11      string
	PaymentHash []byte
	Preimage    []byte
	ExpiresAt   uint32
	FeeMsat     uint64
}

// lsps2ClientInvoice runs get_info, buy, invoice, approve against lspHex.
func (g *GreenlightService) lsps2ClientInvoice(ctx context.Context, lspHex string, amountMsat uint64, description, label string) (*lsps2Invoice, error) {
	lsp, err := hex.DecodeString(lspHex)
	if err != nil || len(lsp) != 33 {
		return nil, fmt.Errorf("invalid LSPS2 LSP node id")
	}
	lspKey, err := btcec.ParsePubKey(lsp)
	if err != nil {
		return nil, fmt.Errorf("invalid LSPS2 LSP node id: %w", err)
	}

	var info struct {
		Menu []json.RawMessage `json:"opening_fee_params_menu"`
	}
	if err := g.lspsCall(ctx, lsp, "lsps2.get_info", map[string]any{}, &info); err != nil {
		return nil, err
	}
	p, rawParams, err := lsps2PickParams(info.Menu, time.Now())
	if err != nil {
		return nil, err
	}
	minFee, _ := strconv.ParseUint(p.MinFeeMsat, 10, 64)
	minPay, _ := strconv.ParseUint(p.MinPaymentSizeMsat, 10, 64)
	maxPay, _ := strconv.ParseUint(p.MaxPaymentSizeMsat, 10, 64)
	if amountMsat < minPay || (maxPay > 0 && amountMsat > maxPay) {
		return nil, fmt.Errorf("the LSP accepts payments of %s to %s", fmtSats(minPay), fmtSats(maxPay))
	}
	fee, ok := lsps2OpeningFee(amountMsat, minFee, p.Proportional)
	if !ok || amountMsat < fee+1000 {
		return nil, fmt.Errorf("amount %s is too small for the LSP opening fee %s", fmtSats(amountMsat), fmtSats(fee))
	}
	if err := checkJitQuote(amountMsat, fee, g.config.JitMaxFeeMsat, g.config.JitMaxFeePercent); err != nil {
		return nil, err
	}
	reduced := amountMsat - fee

	var buy struct {
		Scid      string `json:"jit_channel_scid"`
		CltvDelta uint16 `json:"lsp_cltv_expiry_delta"`
		TrustsLsp bool   `json:"client_trusts_lsp"`
	}
	if err := g.lspsCall(ctx, lsp, "lsps2.buy", map[string]any{
		"opening_fee_params": rawParams,
		"payment_size_msat":  strconv.FormatUint(amountMsat, 10),
	}, &buy); err != nil {
		return nil, err
	}
	scid, okScid := parseScid(buy.Scid)
	if !okScid {
		return nil, fmt.Errorf("the LSP returned an invalid channel id")
	}

	until, _ := time.Parse(time.RFC3339, p.ValidUntil)
	expiry := uint64(time.Until(until).Seconds())
	if expiry < 30 {
		return nil, errors.New("the LSP fee parameters expire too soon")
	}
	if expiry > 3600 {
		expiry = 3600
	}

	preimage, err := GeneratePreimage()
	if err != nil {
		return nil, err
	}
	amt := clngrpc.AmountOrAny{Value: &clngrpc.AmountOrAny_Amount{Amount: &clngrpc.Amount{Msat: reduced}}}
	no := false
	inv, err := g.client.Invoice(ctx, &clngrpc.InvoiceRequest{
		Description: description, Label: label, Preimage: preimage, Expiry: &expiry, Deschashonly: &no, AmountMsat: &amt,
	})
	if err != nil || len(inv.PaymentSecret) != 32 {
		if err == nil {
			g.deleteUnpaid(ctx, label)
			err = errors.New("node returned no payment secret")
		}
		return nil, err
	}
	cleanup := func() { g.deleteUnpaid(ctx, label) }

	var secret, hash [32]byte
	copy(secret[:], inv.PaymentSecret)
	copy(hash[:], inv.PaymentHash)
	hint := zpay32.HopHint{NodeID: lspKey, ChannelID: scid, CLTVExpiryDelta: buy.CltvDelta}
	unsigned, err := buildHintedBolt11(g.chainParams(), hash, secret, amountMsat, description, expiry, []zpay32.HopHint{hint})
	if err != nil {
		cleanup()
		return nil, err
	}
	signed, err := g.client.SignInvoice(ctx, &clngrpc.SigninvoiceRequest{Invstring: unsigned})
	if err != nil || signed.Bolt11 == "" {
		cleanup()
		if err == nil {
			err = errors.New("node returned no signed invoice")
		}
		return nil, fmt.Errorf("signinvoice: %w", err)
	}

	// Approve: the two records lsps-lsps2-approve would write.
	rec, _ := json.Marshal(map[string]any{"jit_channel_scid": buy.Scid, "client_trusts_lsp": buy.TrustsLsp})
	mode := clngrpc.DatastoreRequest_CREATE_OR_REPLACE
	recStr, hashHex := string(rec), hex.EncodeToString(hash[:])
	for _, kv := range []struct {
		key []string
		val string
	}{
		{[]string{"lsps", "client", lspHex}, recStr},
		{[]string{"lsps", "invoice", hashHex}, lspHex},
	} {
		v := kv.val
		if _, err := g.client.Datastore(ctx, &clngrpc.DatastoreRequest{Key: kv.key, String_: &v, Mode: &mode}); err != nil {
			cleanup()
			// a half-written approval would leave the LSP trusted for
			// zero-conf channels with no invoice to justify it
			g.deleteDatastoreKeys([]string{"lsps", "client", lspHex}, []string{"lsps", "invoice", hashHex})
			return nil, fmt.Errorf("approve JIT channel: %w", err)
		}
	}
	return &lsps2Invoice{Bolt11: signed.Bolt11, PaymentHash: hash[:], Preimage: preimage, ExpiresAt: uint32(time.Now().Unix()) + uint32(expiry), FeeMsat: fee}, nil
}
