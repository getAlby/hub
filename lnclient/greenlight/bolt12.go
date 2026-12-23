package greenlight

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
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

func greenlightChainToNetwork(chainID []byte) string {
	for _, network := range []string{"bitcoin", "mainnet", "testnet", "testnet3", "testnet4", "signet", "regtest", "mutinynet"} {
		chainHash := sha256.Sum256([]byte(network))
		if bytes.Equal(chainHash[:], chainID) {
			return network
		}
	}
	return ""
}

func greenlightOfferSupportsNetwork(chains []string, nodeNetwork string) bool {
	if len(chains) == 0 {
		return true
	}
	for _, chain := range chains {
		if strings.EqualFold(chain, nodeNetwork) {
			return true
		}
	}
	return false
}

// DecodeOffer decodes a BOLT12 offer and returns the fields needed to validate
// a payment. It rejects BOLT11 and raw BOLT12 invoices.
func (g *GreenlightService) DecodeOffer(ctx context.Context, offer string) (*lnclient.OfferInfo, error) {
	offer = strings.ToLower(strings.TrimSpace(offer))
	if offer == "" {
		return nil, fmt.Errorf("%w: offer is required", ErrInvalidInvoice)
	}

	resp, err := g.client.Decode(ctx, &clngrpc.DecodeRequest{String_: offer})
	if err != nil {
		return nil, fmt.Errorf("%w: decode failed: %v", ErrInvalidInvoice, err)
	}
	if resp == nil || !resp.Valid {
		return nil, fmt.Errorf("%w: invalid offer", ErrInvalidInvoice)
	}
	if resp.ItemType != clngrpc.DecodeResponse_BOLT12_OFFER {
		return nil, fmt.Errorf("%w: payment instruction is not a BOLT12 offer", ErrInvalidInvoice)
	}

	info := &lnclient.OfferInfo{}
	if amount := resp.GetOfferAmountMsat(); amount != nil {
		v := amount.Msat
		info.AmountMsat = &v
	} else if amount := resp.GetInvoiceAmountMsat(); amount != nil {
		v := amount.Msat
		info.AmountMsat = &v
	}
	if resp.OfferAbsoluteExpiry != nil {
		info.Expired = time.Now().Unix() > int64(*resp.OfferAbsoluteExpiry)
	}
	for _, chain := range resp.OfferChains {
		if network := greenlightChainToNetwork(chain); network != "" {
			info.Chains = append(info.Chains, network)
		}
	}
	info.Description = resp.GetOfferDescription()
	return info, nil
}

// PayOfferSync pays a BOLT12 offer on the hosted CLN node. It fetches the
// invoice first so the payment hash is known before spending and the preimage
// can be verified, then pays with xpay.
//
// If xpay's outcome is ambiguous, a non-nil response carrying the payment hash
// is returned together with lnclient.ErrPaymentPending. The transaction service
// uses that hash to keep the pending row matchable by the reconciler.
func (g *GreenlightService) PayOfferSync(ctx context.Context, offer string, amountMsat *uint64, payerNote string) (*lnclient.PayOfferResponse, error) {
	if amountMsat != nil && *amountMsat > maxAmountMsat {
		return nil, fmt.Errorf("%w: amount out of range", ErrInvalidInvoice)
	}

	offerInfo, err := g.DecodeOffer(ctx, offer)
	if err != nil {
		return nil, err
	}
	if offerInfo.Expired {
		return nil, fmt.Errorf("%w: offer has expired", ErrInvalidInvoice)
	}
	if !greenlightOfferSupportsNetwork(offerInfo.Chains, g.config.Network) {
		return nil, lnclient.ErrOfferWrongNetwork
	}

	requestedAmount := uint64(0)
	if offerInfo.AmountMsat == nil {
		if amountMsat == nil || *amountMsat == 0 {
			return nil, fmt.Errorf("%w: an amount is required to pay a variable-amount offer", ErrInvalidInvoice)
		}
		requestedAmount = *amountMsat
	} else {
		if amountMsat != nil && *amountMsat != *offerInfo.AmountMsat {
			return nil, fmt.Errorf("%w: amount %d does not match the offer amount %d", ErrInvalidInvoice, *amountMsat, *offerInfo.AmountMsat)
		}
		requestedAmount = *offerInfo.AmountMsat
	}

	ctx, cancel := context.WithTimeout(ctx, payRPCTimeout)
	defer cancel()

	fetchReq := &clngrpc.FetchinvoiceRequest{Offer: offer}
	if offerInfo.AmountMsat == nil {
		fetchReq.AmountMsat = &clngrpc.Amount{Msat: requestedAmount}
	}
	if payerNote != "" {
		fetchReq.PayerNote = &payerNote
	}

	fetchCtx, fetchCancel := context.WithTimeout(ctx, bolt12FetchInvoiceTimeout)
	fetchResp, err := g.client.FetchInvoice(fetchCtx, fetchReq)
	fetchCancel()
	if err != nil {
		errText := strings.ToLower(err.Error())
		if strings.Contains(errText, "timeout") || strings.Contains(errText, "deadline exceeded") {
			return nil, fmt.Errorf("offer issuer did not respond to fetchinvoice (timed out); no payment was sent: %w", err)
		}
		return nil, fmt.Errorf("fetchinvoice failed: %w", err)
	}
	if fetchResp == nil || strings.TrimSpace(fetchResp.Invoice) == "" {
		return nil, fmt.Errorf("fetchinvoice returned an empty invoice")
	}
	invoice := strings.ToLower(strings.TrimSpace(fetchResp.Invoice))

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
		invoiceAmount = requestedAmount
	}
	if invoiceAmount == 0 || invoiceAmount > maxAmountMsat {
		return nil, fmt.Errorf("%w: BOLT12 invoice amount out of range", ErrInvalidInvoice)
	}
	if requestedAmount > 0 && invoiceAmount != requestedAmount {
		return nil, fmt.Errorf("%w: BOLT12 invoice amount %d does not match requested %d", ErrInvalidInvoice, invoiceAmount, requestedAmount)
	}

	paymentHashHex := hex.EncodeToString(paymentHash)
	logger.Logger.WithField("payment_hash", paymentHashHex).
		WithField("amount_msat", invoiceAmount).
		Debug("greenlight: paying BOLT12 offer")

	retryFor := uint32(payRetryForSeconds)
	xpayReq := &clngrpc.XpayRequest{
		Invstring: invoice,
		RetryFor:  &retryFor,
	}
	if payerNote != "" {
		xpayReq.PayerNote = &payerNote
	}
	lnclient.NotifyOfferPaymentHash(ctx, paymentHashHex)
	xpayResp, err := g.client.Xpay(ctx, xpayReq)
	if err != nil {
		tp := &trackedPayment{
			PaymentHash: paymentHashHex,
			Invoice:     invoice,
			AmountMsat:  invoiceAmount,
			Started:     time.Now(),
		}
		err = g.resolvePayError(err, tp, "xpay(bolt12)")
		if errors.Is(err, lnclient.ErrPaymentPending) {
			return &lnclient.PayOfferResponse{PaymentHash: paymentHashHex}, err
		}
		return nil, err
	}
	if xpayResp == nil || !preimageMatches(paymentHash, xpayResp.PaymentPreimage) {
		tp := &trackedPayment{
			PaymentHash: paymentHashHex,
			Invoice:     invoice,
			AmountMsat:  invoiceAmount,
			Started:     time.Now(),
		}
		err = g.resolvePayError(errUnverifiedPreimage, tp, "xpay(bolt12)")
		if errors.Is(err, lnclient.ErrPaymentPending) {
			return &lnclient.PayOfferResponse{PaymentHash: paymentHashHex}, err
		}
		return nil, err
	}

	return &lnclient.PayOfferResponse{
		PaymentHash: paymentHashHex,
		Preimage:    hex.EncodeToString(xpayResp.PaymentPreimage),
		FeeMsat:     feeOf(xpayResp.AmountSentMsat, xpayResp.AmountMsat),
	}, nil
}
