package greenlight

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
	pumpStateFile                 = "pump_state.json"
	waitAnyInvoiceTimeout         = uint64(30) // seconds; GL serves the Wait family on cln.Node
	waitAnyInvoiceTimeoutDuration = time.Duration(waitAnyInvoiceTimeout) * time.Second
	defaultPumpRetryDelay         = 10 * time.Second
)

type pumpState struct {
	LastPayIndex uint64 `json:"last_pay_index"`
}

// waitForInvoices is the push tier: it waits for the next settled invoice
// (pay_index > last seen), publishes nwc_lnclient_payment_received so the
// hub's transactions service records and notifies, and persists the index so
// a restart catches up from where it left off instead of missing payments.
//
// This is what makes advertising payment_received in
// GetSupportedNIP47NotificationTypes safe: the hub's reconcile safety net
// turns off the moment that notification type is advertised, so the pump
// must be able to replay anything that happened while it was down.
func (g *GreenlightService) waitForInvoices(ctx context.Context) {
	retryDelay := g.pumpRetryDelay
	if retryDelay == 0 {
		retryDelay = defaultPumpRetryDelay
	}

	lastPayIndex, err := g.loadPumpState()
	if err != nil {
		logger.Logger.WithError(err).Warn("Failed to load pump state, starting from pay_index 0")
		lastPayIndex = 0
	} else {
		logger.Logger.WithField("last_pay_index", lastPayIndex).Info("Resuming invoice pump from persisted pay index")
	}

	errBackoff := newBackoff(retryDelay, max(retryDelay, maxReconnectBackoff))
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		timeout := waitAnyInvoiceTimeout
		req := &clngrpc.WaitanyinvoiceRequest{
			LastpayIndex: &lastPayIndex,
			Timeout:      &timeout,
		}
		// mark the pump call for the health watchdog (health.go): a call
		// outstanding well past the server timeout means the node stopped
		// processing (wedged/frozen).
		g.markPumpCallStart()
		resp, err := g.client.WaitAnyInvoice(ctx, req)
		g.markPumpCallDone()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if isWaitTimeout(err) {
				// normal end of the long-poll: re-poll at once. A fixed
				// sleep here added up to 10 s to every incoming-payment
				// notification.
				errBackoff.reset()
				continue
			}
			if !errors.Is(err, context.Canceled) {
				logger.Logger.WithError(err).Debug("waitanyinvoice failed, retrying with backoff")
			}
			if !sleepOrDone(ctx, errBackoff.next()) {
				return
			}
			continue
		}
		errBackoff.reset()
		if resp == nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(retryDelay):
			}
			continue
		}

		// any path that does not advance lastPayIndex must back off, or
		// the next WaitAnyinvoice returns the same record immediately
		backoff := func() bool {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(retryDelay):
				return true
			}
		}

		if resp.Status == clngrpc.WaitanyinvoiceResponse_EXPIRED {
			// fast-forward past expired invoices so they never block the pump
			if resp.PayIndex != nil {
				lastPayIndex = *resp.PayIndex
				if err := g.savePumpState(lastPayIndex); err != nil {
					logger.Logger.WithError(err).Error("Failed to persist pump state")
				}
			} else if !backoff() {
				return
			}
			continue
		}

		if resp.Status != clngrpc.WaitanyinvoiceResponse_PAID {
			logger.Logger.WithField("status", resp.Status).Warn("Unexpected waitanyinvoice status")
			if !backoff() {
				return
			}
			continue
		}
		if resp.PayIndex == nil {
			logger.Logger.WithField("payment_hash", hex.EncodeToString(resp.PaymentHash)).Warn("paid invoice without pay_index, skipping")
			if !backoff() {
				return
			}
			continue
		}

		// Publish FIRST, persist the cursor only after a successful
		// publish: a crash or lookup failure must replay the invoice (the
		// hub's payment_received handling is idempotent by payment hash),
		// never silently skip it.
		tx := g.paidInvoiceTransaction(ctx, resp)
		if tx == nil {
			// lookup and fallback both failed: do not advance; retry
			if !backoff() {
				return
			}
			continue
		}

		logger.Logger.WithFields(logrus.Fields{
			"payment_hash": tx.PaymentHash,
			"amount_msat":  tx.AmountMsat,
		}).Info("Invoice paid")

		if isKeysendLabel(resp.Label) && g.waitKeysendFromStream(ctx, tx.PaymentHash, resp.PaidAt) {
			// streamIncoming already published it with its TLV records
			// (boostagrams, sub-wallet routing); a second, TLV-less publish
			// is not needed.
		} else if validIncomingPreimage(tx) {
			g.publish(&events.Event{
				Event:      "nwc_lnclient_payment_received",
				Properties: tx,
			})
		} else {
			logger.Logger.WithField("payment_hash", tx.PaymentHash).Error("Hosted node reported incoming invoice with mismatched preimage; not crediting")
		}

		// Advance the cursor even on a rejected preimage: replaying will not
		// change the node's claim, and we must not stall the pump.
		lastPayIndex = *resp.PayIndex
		if err := g.savePumpState(lastPayIndex); err != nil {
			logger.Logger.WithError(err).Error("Failed to persist pump state")
		}
	}
}

func (g *GreenlightService) loadPumpState() (uint64, error) {
	data, err := os.ReadFile(filepath.Join(g.workDir, pumpStateFile))
	if err != nil {
		return 0, err
	}
	state := pumpState{}
	if err := json.Unmarshal(data, &state); err != nil {
		return 0, fmt.Errorf("failed to parse pump state: %w", err)
	}
	return state.LastPayIndex, nil
}

func (g *GreenlightService) savePumpState(lastPayIndex uint64) error {
	if err := os.MkdirAll(g.workDir, 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(pumpState{LastPayIndex: lastPayIndex})
	if err != nil {
		return err
	}
	tmp := filepath.Join(g.workDir, pumpStateFile+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(g.workDir, pumpStateFile))
}

// paidInvoiceTransaction maps a paid waitanyinvoice result to a transaction,
// retrying the full-fidelity lookup and falling back to the fields carried
// by the waitanyinvoice response itself (keysend invoices have no bolt11 and
// cannot be decoded, but must still be credited).
func (g *GreenlightService) paidInvoiceTransaction(ctx context.Context, resp *clngrpc.WaitanyinvoiceResponse) *lnclient.Transaction {
	hash := hex.EncodeToString(resp.PaymentHash)
	for attempt := 0; attempt < 3; attempt++ {
		tx, err := g.LookupInvoice(ctx, hash)
		if err == nil {
			waitPreimage := hex.EncodeToString(resp.PaymentPreimage)
			if !validPreimage(hash, tx.Preimage) && validPreimage(hash, waitPreimage) {
				logger.Logger.WithField("payment_hash", hash).Warn("LookupInvoice returned an invalid preimage; using the WaitAnyInvoice proof")
				tx.Preimage = waitPreimage
			}
			if !validPreimage(hash, tx.Preimage) {
				// Neither proof is valid. Do not let the caller advance
				// the cursor and lose the payment; retry the lookup.
				g.incomingPreimageMissing.Store(true)
				logger.Logger.WithField("payment_hash", hash).Error("Hosted node reported a paid invoice without a valid preimage; not crediting, will retry")
				return nil
			}
			g.incomingPreimageMissing.Store(false)
			return tx
		}
		logger.Logger.WithError(err).WithField("payment_hash", hash).Warn("Failed to look up paid invoice, retrying")
		if !sleepOrDone(ctx, time.Duration(attempt+1)*time.Second) {
			return nil
		}
	}
	if len(resp.PaymentHash) == 0 || len(resp.PaymentPreimage) == 0 || resp.AmountReceivedMsat == nil {
		return nil
	}
	if !validPreimage(hash, hex.EncodeToString(resp.PaymentPreimage)) {
		logger.Logger.WithField("payment_hash", hash).Error("WaitAnyInvoice returned an invalid preimage; not crediting")
		return nil
	}
	now := time.Now().Unix()
	settledAt := now
	if resp.PaidAt != nil {
		settledAt = int64(*resp.PaidAt)
	}
	tx := &lnclient.Transaction{
		Type:        "incoming",
		IsKeysend:   isKeysendLabel(resp.Label),
		PaymentHash: hash,
		Preimage:    hex.EncodeToString(resp.PaymentPreimage),
		AmountMsat:  i64(resp.AmountReceivedMsat.Msat),
		CreatedAt:   settledAt,
		SettledAt:   &settledAt,
		Metadata:    lnclient.Metadata{},
	}
	if resp.Bolt11 != nil {
		tx.Invoice = *resp.Bolt11
	} else if resp.Bolt12 != nil {
		tx.Invoice = *resp.Bolt12
	}
	if resp.Description != nil {
		tx.Description = *resp.Description
	}
	if resp.AmountMsat != nil && resp.AmountReceivedMsat.Msat < resp.AmountMsat.Msat {
		tx.FeesPaidMsat = i64(resp.AmountMsat.Msat - resp.AmountReceivedMsat.Msat)
	}
	return tx
}

const incomingPreimageMissingAlert = "incoming_preimage_missing"

func (g *GreenlightService) incomingAlerts() []string {
	if g.incomingPreimageMissing.Load() {
		return []string{incomingPreimageMissingAlert}
	}
	return nil
}

// CLN's keysend plugin creates an invoice labelled "keysend-<time>" for each
// received keysend, so keysends reach both the pump and StreamIncoming.
func isKeysendLabel(label string) bool { return strings.HasPrefix(label, "keysend-") }

const keysendStreamGrace = 3 * time.Second

func (g *GreenlightService) markKeysendSeen(hash string) {
	g.keysendMtx.Lock()
	defer g.keysendMtx.Unlock()
	if g.keysendSeen == nil {
		g.keysendSeen = map[string]time.Time{}
	}
	now := time.Now()
	for h, t := range g.keysendSeen {
		if now.Sub(t) > 10*time.Minute {
			delete(g.keysendSeen, h)
		}
	}
	g.keysendSeen[hash] = now
}

func (g *GreenlightService) keysendWasSeen(hash string) bool {
	g.keysendMtx.Lock()
	defer g.keysendMtx.Unlock()
	_, ok := g.keysendSeen[hash]
	return ok
}

// waitKeysendFromStream gives the live stream (which carries the TLV
// records) a short head start for a recent keysend. Old keysends (paid while
// the hub was down; the stream never replays them) are published by the
// pump at once so catch-up is never lost or slowed.
func (g *GreenlightService) waitKeysendFromStream(ctx context.Context, hash string, paidAt *uint64) bool {
	if paidAt != nil && time.Since(time.Unix(int64(*paidAt), 0)) > 2*time.Minute { // #nosec G115 -- unix time
		return g.keysendWasSeen(hash)
	}
	deadline := time.Now().Add(keysendStreamGrace)
	for {
		if g.keysendWasSeen(hash) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		if !sleepOrDone(ctx, 100*time.Millisecond) {
			return false
		}
	}
}

// replayPaidInvoices publishes nwc_lnclient_payment_received for every paid
// invoice on the node. On a fresh hub database (for example after restoring
// the node from its seed) this imports the received payments together with
// their real dates; for payments the hub already knows it lets the hub
// correct dates that were imported with the restore time. The hub handles
// payment_received idempotently by payment hash.
func (g *GreenlightService) replayPaidInvoices(ctx context.Context) {
	resp, err := g.client.ListInvoices(ctx, &clngrpc.ListinvoicesRequest{})
	if err != nil {
		logger.Logger.WithError(err).Warn("greenlight: startup invoice history replay failed")
		return
	}
	for _, inv := range resp.Invoices {
		if ctx.Err() != nil {
			return
		}
		if inv == nil || inv.Status != clngrpc.ListinvoicesInvoices_PAID {
			continue
		}
		tx, err := g.clnInvoiceToTransaction(ctx, inv)
		if err != nil {
			logger.Logger.WithError(err).WithField("payment_hash", hex.EncodeToString(inv.PaymentHash)).
				Debug("greenlight: skipping paid invoice during history replay")
			continue
		}
		if !validIncomingPreimage(tx) {
			logger.Logger.WithField("payment_hash", tx.PaymentHash).
				Error("Hosted node reported paid invoice with a missing or mismatched preimage; not crediting")
			continue
		}
		g.publish(&events.Event{
			Event:      "nwc_lnclient_payment_received",
			Properties: tx,
		})
	}
}
