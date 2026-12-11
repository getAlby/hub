package greenlight

import (
	"context"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/getAlby/hub/events"
	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/logger"
	"github.com/sirupsen/logrus"
)

// receiveAboveInbound handles an invoice larger than current inbound
// liquidity. LDK equivalent: ReceiveViaJitChannel. Greenlight's gl-plugin
// negotiates LSPS2 in LspInvoice; the advertised opening fee is remembered
// and verified on settle (jit_settle.go).
func (g *GreenlightService) receiveAboveInbound(ctx context.Context, amountMsat, inbound int64, description, descriptionHash, label string) (*lnclient.Transaction, error) {
	if g.isJitRefused() {
		return nil, fmt.Errorf("cannot receive %s: JIT invoices refused after an LSP opening-fee violation (inbound %s)",
			fmtSats(amountMsat), fmtSats(inbound))
	}
	if g.config.Lsps2LspNodeId != "" {
		if tx, err := g.receiveViaOwnLsps2(ctx, amountMsat, inbound, description, descriptionHash, label); err == nil {
			return tx, nil
		} else {
			logger.Logger.WithError(err).Warn("greenlight: hub-side LSPS2 invoice failed, falling back to LspInvoice")
		}
	}
	jit, jitErr := g.lspInvoice(ctx, uint64(amountMsat), description, label)
	if jitErr == nil {
		if err := checkJitQuote(uint64(amountMsat), jit.OpeningFeeMsat, g.config.JitMaxFeeMsat, g.config.JitMaxFeePercent); err != nil {
			// The invoice exists on the node but is never handed out, so
			// nobody can pay it and no channel is opened.
			logger.Logger.WithFields(logrus.Fields{
				"opening_fee_msat": jit.OpeningFeeMsat,
				"amount_msat":      amountMsat,
				"max_fee_msat":     g.config.JitMaxFeeMsat,
			}).Warn("greenlight JIT invoice refused: LSP opening fee too high")
			return nil, err
		}
		expiresAt := int64(jit.ExpiresAt)
		paymentHash := hex.EncodeToString(jit.PaymentHash)
		g.rememberJitInvoice(paymentHash, uint64(amountMsat), jit.OpeningFeeMsat)
		logger.Logger.WithFields(logrus.Fields{
			"opening_fee_msat": jit.OpeningFeeMsat,
			"inbound_msat":     inbound,
			"amount_msat":      amountMsat,
		}).Info("greenlight JIT invoice via LspInvoice")
		return &lnclient.Transaction{
			Type:            "incoming",
			Invoice:         jit.Bolt11,
			Description:     description,
			DescriptionHash: descriptionHash,
			Preimage:        "",
			PaymentHash:     paymentHash,
			AmountMsat:      amountMsat,
			FeesPaidMsat:    i64(jit.OpeningFeeMsat),
			CreatedAt:       time.Now().Unix(),
			ExpiresAt:       &expiresAt,
			SettledAt:       nil,
			Metadata: lnclient.Metadata{
				"jit_advertised_fee_msat": jit.OpeningFeeMsat,
			},
			SettleDeadline: nil,
		}, nil
	}
	logJitFallback(jitErr, amountMsat, inbound)
	// Node unreachable: say so instead of blaming liquidity
	// (inbound reads as 0 when ListPeerChannels itself failed).
	if isNodeUnreachable(jitErr) {
		return nil, fmt.Errorf("greenlight node unreachable, cannot create invoice: %w", jitErr)
	}
	if g.eventPublisher != nil {
		g.eventPublisher.Publish(&events.Event{
			Event: "nwc_incoming_liquidity_required",
			Properties: map[string]interface{}{
				"node_type": "GREENLIGHT",
			},
		})
	}
	// A regular invoice above inbound capacity is unpayable: fail
	// clearly instead of handing the payer a dead invoice.
	return nil, fmt.Errorf("cannot receive %s: inbound liquidity is %s and the LSP could not open a channel (%s)",
		fmtSats(amountMsat), fmtSats(inbound), lspErrorReason(jitErr))
}

func lspErrorReason(err error) string {
	if err == nil {
		return "unknown"
	}
	msg := err.Error()
	if i := strings.LastIndex(msg, "Error code"); i >= 0 {
		msg = msg[i:]
	}
	// the LSP formats amounts as "1000_msatmsat" (live testnet)
	msg = strings.ReplaceAll(msg, "_msatmsat", " msat")
	if len(msg) > 200 {
		msg = msg[:200]
	}
	return msg
}

// checkJitQuote refuses a JIT invoice whose advertised LSPS2 opening
// fee would leave the user with nothing (fee >= amount) or exceeds the
// operator's optional cap (maxFeeMsat > 0).
// LDK accepts the smaller of the LSP's menu fee and an absolute ceiling of
// max(5,000 sats, 10% of the payment). Greenlight does not expose a fee menu,
// but the quote returned by LspInvoice is the menu-derived fee for that
// amount, so refusing quotes above this ceiling gives the same effective bound.
const (
	jitMaxOpeningFeeBaseMsat   = 5_000_000
	jitMaxOpeningFeePercentile = 10
)

func jitMaxAcceptableOpeningFeeMsat(amountMsat uint64) uint64 {
	return max(jitMaxOpeningFeeBaseMsat, amountMsat/100*jitMaxOpeningFeePercentile)
}

// defaultJitMaxFeePercent: live testnet B10 - a 3,000 sat JIT invoice
// carried a 2,500 sat opening fee (83%), allowed by LDK's absolute ceiling
// max(5,000 sats, 10%), which only bites above 5,000 sats. The user would
// receive 500 sats of 3,000. Refuse quotes above a quarter of the amount
// unless the operator opts into more (GREENLIGHT_JIT_MAX_FEE_PERCENT).
const defaultJitMaxFeePercent = 25

func checkJitQuote(amountMsat, feeMsat, maxFeeMsat, maxFeePercent uint64) error {
	if feeMsat >= amountMsat {
		return fmt.Errorf("cannot receive %s: the LSP channel-opening fee (%s) is not below the amount",
			fmtSats(amountMsat), fmtSats(feeMsat))
	}
	if maxFeePercent == 0 {
		maxFeePercent = defaultJitMaxFeePercent
	}
	if maxFeePercent < 100 && feeMsat > amountMsat/100*maxFeePercent+amountMsat%100*maxFeePercent/100 {
		minAmount := feeMsat * 100 / maxFeePercent
		return fmt.Errorf("cannot receive %s: the LSP channel-opening fee (%s) is more than %d%% of the amount; receive at least %s, or open a channel first",
			fmtSats(amountMsat), fmtSats(feeMsat), maxFeePercent, fmtSats(minAmount))
	}
	if ceiling := jitMaxAcceptableOpeningFeeMsat(amountMsat); feeMsat > ceiling {
		return fmt.Errorf("cannot receive %s: the LSP channel-opening fee (%s) is above the allowed maximum (%s)",
			fmtSats(amountMsat), fmtSats(feeMsat), fmtSats(ceiling))
	}
	if maxFeeMsat > 0 && feeMsat > maxFeeMsat {
		return fmt.Errorf("cannot receive %s: the LSP channel-opening fee (%s) is above the configured maximum (%s, GREENLIGHT_JIT_MAX_FEE_SAT)",
			fmtSats(amountMsat), fmtSats(feeMsat), fmtSats(maxFeeMsat))
	}
	return nil
}

// fmtSats renders msat as sats without truncation: 1500 msat is "1.5 sats",
// not "1 sats" (live testnet B8).
func fmtSats[T int64 | uint64](msat T) string {
	neg := ""
	var m uint64
	if msat < 0 {
		neg, m = "-", uint64(-int64(msat)) // #nosec G115 -- sign handled
	} else {
		m = uint64(msat) // #nosec G115 -- non-negative
	}
	if m%1000 == 0 {
		return fmt.Sprintf("%s%d sats", neg, m/1000)
	}
	frac := strings.TrimRight(fmt.Sprintf("%03d", m%1000), "0")
	return fmt.Sprintf("%s%d.%s sats", neg, m/1000, frac)
}

// receiveViaOwnLsps2 is the B9 path: the hub negotiates LSPS2 itself, so the
// invoice carries a hub-chosen preimage like LDK's.
func (g *GreenlightService) receiveViaOwnLsps2(ctx context.Context, amountMsat, inbound int64, description, descriptionHash, label string) (*lnclient.Transaction, error) {
	res, err := g.lsps2ClientInvoice(ctx, g.config.Lsps2LspNodeId, uint64(amountMsat), description, label)
	if err != nil {
		return nil, err
	}
	paymentHash := hex.EncodeToString(res.PaymentHash)
	g.rememberJitInvoice(paymentHash, uint64(amountMsat), res.FeeMsat)
	g.setJitLsp(paymentHash, g.config.Lsps2LspNodeId)
	expiresAt := int64(res.ExpiresAt)
	logger.Logger.WithFields(logrus.Fields{
		"opening_fee_msat": res.FeeMsat, "inbound_msat": inbound, "amount_msat": amountMsat,
	}).Info("greenlight JIT invoice via hub-side LSPS2")
	return &lnclient.Transaction{
		Type:            "incoming",
		Invoice:         res.Bolt11,
		Description:     description,
		DescriptionHash: descriptionHash,
		Preimage:        hex.EncodeToString(res.Preimage),
		PaymentHash:     paymentHash,
		AmountMsat:      amountMsat,
		FeesPaidMsat:    i64(res.FeeMsat),
		CreatedAt:       time.Now().Unix(),
		ExpiresAt:       &expiresAt,
		Metadata:        lnclient.Metadata{"jit_advertised_fee_msat": res.FeeMsat},
	}, nil
}
