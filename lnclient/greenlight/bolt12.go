package greenlight

import (
	"context"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/lnclient/cln/clngrpc"
	"github.com/getAlby/hub/logger"
)

const (
	nodeCommandPayBOLT12Offer = "pay_bolt12_offer"
	// Caddy in front of the hosted test hubs uses a 60s response-header
	// timeout. Fail the invoice request first with a useful error instead of
	// letting the proxy turn it into a 504.
	bolt12FetchInvoiceTimeout = 45 * time.Second
)

// PayOfferSync pays a BOLT12 offer on the hosted CLN node. It deliberately
// does not accept a raw BOLT12 invoice: LDK's pay_bolt12_offer command takes
// an offer, and this command is meant to be the Greenlight equivalent.
//
// CLN's xpay accepts offers directly, but fetching the invoice first gives us
// the payment hash, which is what lets us verify the preimage.
//
// This deliberately does not go through transactions.Service: the Hub's
// payment path is BOLT11-only. Like LDK's pay_bolt12_offer command, this is a
// testing/debug path, not a normal wallet transaction.
func (g *GreenlightService) PayOfferSync(ctx context.Context, offer string, amountMsat uint64, payerNote string) (*lnclient.PayOfferResponse, error) {
	offer = strings.ToLower(strings.TrimSpace(offer))
	if offer == "" {
		return nil, fmt.Errorf("%w: offer is required", ErrInvalidInvoice)
	}
	if amountMsat > maxAmountMsat {
		return nil, fmt.Errorf("%w: amount out of range", ErrInvalidInvoice)
	}

	ctx, cancel := context.WithTimeout(ctx, payRPCTimeout)
	defer cancel()

	invoice := offer
	switch {
	case strings.HasPrefix(offer, "lno1"):
		req := &clngrpc.FetchinvoiceRequest{Offer: offer}
		if amountMsat > 0 {
			req.AmountMsat = &clngrpc.Amount{Msat: amountMsat}
		}
		if payerNote != "" {
			req.PayerNote = &payerNote
		}
		fetchCtx, fetchCancel := context.WithTimeout(ctx, bolt12FetchInvoiceTimeout)
		resp, err := g.client.FetchInvoice(fetchCtx, req)
		fetchCancel()
		if err != nil {
			errText := strings.ToLower(err.Error())
			if strings.Contains(errText, "timeout") || strings.Contains(errText, "deadline exceeded") {
				return nil, fmt.Errorf("offer issuer did not respond to fetchinvoice (timed out); no payment was sent: %w", err)
			}
			return nil, fmt.Errorf("fetchinvoice failed: %w", err)
		}
		if resp == nil || strings.TrimSpace(resp.Invoice) == "" {
			return nil, fmt.Errorf("fetchinvoice returned an empty invoice")
		}
		invoice = strings.ToLower(strings.TrimSpace(resp.Invoice))
	case strings.HasPrefix(offer, "lni1"):
		return nil, fmt.Errorf("%w: raw BOLT12 invoices are not accepted; pass an lno1 offer", ErrInvalidInvoice)
	default:
		return nil, fmt.Errorf("%w: not a BOLT12 offer", ErrInvalidInvoice)
	}

	decoded, err := g.client.Decode(ctx, &clngrpc.DecodeRequest{String_: invoice})
	if err != nil {
		return nil, fmt.Errorf("decode BOLT12 invoice failed: %w", err)
	}
	if decoded == nil || !decoded.Valid || decoded.ItemType != clngrpc.DecodeResponse_BOLT12_INVOICE {
		return nil, fmt.Errorf("%w: fetched string is not a valid BOLT12 invoice", ErrInvalidInvoice)
	}

	paymentHash := decoded.InvoicePaymentHash
	if len(paymentHash) == 0 {
		paymentHash = decoded.PaymentHash
	}
	if len(paymentHash) != 32 {
		return nil, fmt.Errorf("%w: BOLT12 invoice has no payment hash", ErrInvalidInvoice)
	}

	invoiceAmount := uint64(0)
	if decoded.InvoiceAmountMsat != nil {
		invoiceAmount = decoded.InvoiceAmountMsat.Msat
	} else if decoded.AmountMsat != nil {
		invoiceAmount = decoded.AmountMsat.Msat
	}
	if invoiceAmount == 0 {
		invoiceAmount = amountMsat
	}
	if invoiceAmount == 0 || invoiceAmount > maxAmountMsat {
		return nil, fmt.Errorf("%w: BOLT12 invoice amount out of range", ErrInvalidInvoice)
	}
	if amountMsat > 0 && invoiceAmount > amountMsat {
		return nil, fmt.Errorf("%w: BOLT12 invoice amount %d exceeds requested %d", ErrInvalidInvoice, invoiceAmount, amountMsat)
	}

	logger.Logger.WithField("payment_hash", hex.EncodeToString(paymentHash)).
		WithField("amount_msat", invoiceAmount).
		Debug("greenlight: paying BOLT12 offer")

	retryFor := uint32(payRetryForSeconds)
	req := &clngrpc.XpayRequest{
		Invstring: invoice,
		RetryFor:  &retryFor,
	}
	if payerNote != "" {
		req.PayerNote = &payerNote
	}
	resp, err := g.client.Xpay(ctx, req)
	if err != nil {
		tp := &trackedPayment{
			PaymentHash: hex.EncodeToString(paymentHash),
			Invoice:     invoice,
			AmountMsat:  invoiceAmount,
			Started:     time.Now(),
		}
		return nil, g.resolvePayError(err, tp, "xpay(bolt12)")
	}
	if resp == nil || !preimageMatches(paymentHash, resp.PaymentPreimage) {
		tp := &trackedPayment{
			PaymentHash: hex.EncodeToString(paymentHash),
			Invoice:     invoice,
			AmountMsat:  invoiceAmount,
			Started:     time.Now(),
		}
		return nil, g.resolvePayError(errUnverifiedPreimage, tp, "xpay(bolt12)")
	}

	return &lnclient.PayOfferResponse{
		PaymentHash: hex.EncodeToString(paymentHash),
		Preimage:    hex.EncodeToString(resp.PaymentPreimage),
		FeeMsat:     feeOf(resp.AmountSentMsat, resp.AmountMsat),
	}, nil
}
