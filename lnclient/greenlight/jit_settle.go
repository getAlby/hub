package greenlight

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/getAlby/hub/events"
	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/lnclient/cln/clngrpc"
	"github.com/getAlby/hub/logger"
	"github.com/sirupsen/logrus"
)

const (
	lspFeeViolationEvent = "nwc_gl_lsp_fee_violation"
	// alert surfaced in GetNodeStatus InternalNodeStatus
	lspFeeViolationAlert = "lsp_opening_fee_exceeded"
)

// jitInvoiceRecord remembers the LSPS2 opening fee advertised when a JIT
// invoice was minted, so settle-time verification can detect over-skimming.
type jitInvoiceRecord struct {
	InvoiceAmountMsat uint64
	AdvertisedFeeMsat uint64
	CreatedAt         time.Time
	// LspHex is set for hub-side LSPS2 invoices, which write datastore
	// approval records that must be revoked once the invoice is settled.
	LspHex string
}

// jitSettleResult is the outcome of comparing received amount against the
// invoice amount minus the advertised opening fee.
type jitSettleResult struct {
	InvoiceAmountMsat    uint64
	AdvertisedFeeMsat    uint64
	ReceivedAmountMsat   uint64
	ExpectedReceivedMsat uint64
	ActualFeeMsat        uint64
	SkimExcessMsat       uint64
	Violation            bool
	HadAdvertisedFee     bool // false when we have no remembered quote
}

// checkJitOpeningFee compares what the node actually received against what
// the LSP promised (invoice − advertised opening fee). Credit always uses
// the received amount (caller already does that); this only flags over-skim.
//
// If advertisedFee > invoiceAmount, expected received is 0 (saturating).
// A received amount above expected is fine (LSP took less than advertised).
func checkJitOpeningFee(invoiceAmount, advertisedFee, received uint64) jitSettleResult {
	expected := invoiceAmount
	if advertisedFee < invoiceAmount {
		expected = invoiceAmount - advertisedFee
	} else {
		expected = 0
	}
	actualFee := uint64(0)
	if received < invoiceAmount {
		actualFee = invoiceAmount - received
	}
	res := jitSettleResult{
		InvoiceAmountMsat:    invoiceAmount,
		AdvertisedFeeMsat:    advertisedFee,
		ReceivedAmountMsat:   received,
		ExpectedReceivedMsat: expected,
		ActualFeeMsat:        actualFee,
		HadAdvertisedFee:     true,
	}
	if received < expected {
		res.Violation = true
		res.SkimExcessMsat = expected - received
	}
	return res
}

func (g *GreenlightService) rememberJitInvoice(paymentHashHex string, invoiceAmountMsat, advertisedFeeMsat uint64) {
	if paymentHashHex == "" {
		return
	}
	g.jitMtx.Lock()
	defer g.jitMtx.Unlock()
	if g.jitPending == nil {
		g.jitPending = make(map[string]jitInvoiceRecord)
	}
	g.jitPending[paymentHashHex] = jitInvoiceRecord{
		InvoiceAmountMsat: invoiceAmountMsat,
		AdvertisedFeeMsat: advertisedFeeMsat,
		CreatedAt:         time.Now(),
	}
	g.saveJitPendingLocked()
}

const jitPendingFile = "jit_pending.json"
const jitPendingMaxAge = 48 * time.Hour

// The quote must survive a hub restart between minting a JIT invoice and its
// payment: without it the settle check is skipped and the payment is recorded
// at the fee-reduced amount.
func (g *GreenlightService) saveJitPendingLocked() {
	if g.workDir == "" {
		return
	}
	data, err := json.Marshal(g.jitPending)
	if err != nil {
		return
	}
	p := filepath.Join(g.workDir, jitPendingFile)
	if os.WriteFile(p+".tmp", data, 0o600) == nil && os.Rename(p+".tmp", p) == nil {
		return
	}
	logger.Logger.Warn("greenlight: failed to persist JIT quotes")
}

func (g *GreenlightService) loadJitPending() {
	if g.workDir == "" {
		return
	}
	data, err := os.ReadFile(filepath.Join(g.workDir, jitPendingFile))
	if err != nil {
		return
	}
	var m map[string]jitInvoiceRecord
	if json.Unmarshal(data, &m) != nil {
		return
	}
	g.jitMtx.Lock()
	defer g.jitMtx.Unlock()
	for h, r := range m {
		if time.Since(r.CreatedAt) < jitPendingMaxAge {
			g.jitPending[h] = r
		}
	}
}

func (g *GreenlightService) takeJitInvoice(paymentHashHex string) (jitInvoiceRecord, bool) {
	g.jitMtx.Lock()
	defer g.jitMtx.Unlock()
	rec, ok := g.jitPending[paymentHashHex]
	if ok {
		delete(g.jitPending, paymentHashHex)
		g.saveJitPendingLocked()
	}
	return rec, ok
}

func (g *GreenlightService) isJitRefused() bool {
	g.jitMtx.RLock()
	defer g.jitMtx.RUnlock()
	return g.jitRefused
}

func (g *GreenlightService) lspFeeViolationCount() int {
	g.jitMtx.RLock()
	defer g.jitMtx.RUnlock()
	return g.jitViolations
}

func (g *GreenlightService) lspFeeAlerts() []string {
	g.jitMtx.RLock()
	defer g.jitMtx.RUnlock()
	if g.jitViolations == 0 {
		return nil
	}
	return []string{lspFeeViolationAlert}
}

// verifyJitSettle checks a paid invoice against a remembered LSPS2 quote.
// When there is no remembered quote, it is a no-op (restart / non-JIT).
// On violation: logs (no secrets), publishes an event, increments alert
// counters, and optionally refuses further JIT invoices.
func (g *GreenlightService) verifyJitSettle(paymentHashHex string, invoiceAmountMsat, receivedAmountMsat uint64, metadata lnclient.Metadata) jitSettleResult {
	rec, ok := g.takeJitInvoice(paymentHashHex)
	if !ok {
		return jitSettleResult{HadAdvertisedFee: false}
	}
	if rec.LspHex != "" {
		g.revokeLspApproval(paymentHashHex, rec.LspHex)
	}
	// The remembered amount is the one the payer was asked to send. The
	// node's invoice amount is already reduced by the fee on the hub-side
	// LSPS2 path, so using it would subtract the fee twice and hide a skim of
	// up to twice the advertised fee.
	invAmt := rec.InvoiceAmountMsat
	if invAmt == 0 {
		invAmt = invoiceAmountMsat
	}
	res := checkJitOpeningFee(invAmt, rec.AdvertisedFeeMsat, receivedAmountMsat)
	if metadata != nil {
		metadata["jit_advertised_fee_msat"] = res.AdvertisedFeeMsat
		metadata["jit_expected_received_msat"] = res.ExpectedReceivedMsat
		if res.Violation {
			metadata["jit_fee_violation"] = true
			metadata["jit_skim_excess_msat"] = res.SkimExcessMsat
		}
	}
	if !res.Violation {
		return res
	}

	logger.Logger.WithFields(logrus.Fields{
		"payment_hash":           paymentHashHex,
		"invoice_amount_msat":    res.InvoiceAmountMsat,
		"advertised_fee_msat":    res.AdvertisedFeeMsat,
		"received_amount_msat":   res.ReceivedAmountMsat,
		"expected_received_msat": res.ExpectedReceivedMsat,
		"skim_excess_msat":       res.SkimExcessMsat,
		"actual_fee_msat":        res.ActualFeeMsat,
	}).Warn("greenlight LSPS2 opening fee exceeded advertised quote; crediting received amount only")

	g.jitMtx.Lock()
	g.jitViolations++
	if g.config.RefuseJitAfterLspViolation {
		g.jitRefused = true
	}
	violations := g.jitViolations
	refused := g.jitRefused
	g.jitMtx.Unlock()

	if g.eventPublisher != nil {
		g.eventPublisher.Publish(&events.Event{
			Event: lspFeeViolationEvent,
			Properties: map[string]interface{}{
				"payment_hash":           paymentHashHex,
				"invoice_amount_msat":    res.InvoiceAmountMsat,
				"advertised_fee_msat":    res.AdvertisedFeeMsat,
				"received_amount_msat":   res.ReceivedAmountMsat,
				"expected_received_msat": res.ExpectedReceivedMsat,
				"skim_excess_msat":       res.SkimExcessMsat,
				"jit_refused":            refused,
				"violation_count":        violations,
			},
		})
	}
	return res
}

// setJitLsp records which LSP's approval records belong to a pending JIT invoice.
func (g *GreenlightService) setJitLsp(paymentHashHex, lspHex string) {
	g.jitMtx.Lock()
	defer g.jitMtx.Unlock()
	if rec, ok := g.jitPending[paymentHashHex]; ok {
		rec.LspHex = lspHex
		g.jitPending[paymentHashHex] = rec
		g.saveJitPendingLocked()
	}
}

// lspDatastoreTimeout bounds the datastore cleanup calls.
const lspDatastoreTimeout = 5 * time.Second

// revokeLspApproval deletes the datastore records lsps2ClientInvoice wrote to
// let the LSP open a zero-conf channel for one invoice. The per-invoice record
// goes at once. The per-LSP record (the zero-conf trust for every future
// channel from that LSP) goes when no other JIT invoice for the same LSP is
// still pending; the next JIT invoice writes it again.
func (g *GreenlightService) revokeLspApproval(paymentHashHex, lspHex string) {
	keys := [][]string{{"lsps", "invoice", paymentHashHex}}
	g.jitMtx.RLock()
	othersPending := false
	for h, r := range g.jitPending {
		if h != paymentHashHex && r.LspHex == lspHex {
			othersPending = true
			break
		}
	}
	g.jitMtx.RUnlock()
	if !othersPending {
		keys = append(keys, []string{"lsps", "client", lspHex})
	}
	g.deleteDatastoreKeys(keys...)
}

func (g *GreenlightService) deleteDatastoreKeys(keys ...[]string) {
	if g.client == nil {
		return
	}
	parent := g.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, lspDatastoreTimeout)
	defer cancel()
	for _, key := range keys {
		if _, err := g.client.DelDatastore(ctx, &clngrpc.DeldatastoreRequest{Key: key}); err != nil {
			logger.Logger.WithError(err).WithField("key", strings.Join(key, "/")).Warn("greenlight: failed to delete LSPS2 approval record")
		}
	}
}
