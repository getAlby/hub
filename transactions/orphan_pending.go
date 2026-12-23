package transactions

import (
	"strings"
	"time"

	"github.com/getAlby/hub/constants"
	"github.com/getAlby/hub/db"
	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/logger"
)

// orphanNoRecordGrace is how long a pending outgoing row must have existed,
// and how long this process must have been running, before a row the node
// has no record of is failed. It matches the Greenlight reconciler's own
// no-record timeout.
const orphanNoRecordGrace = 10 * time.Minute

// orphanFailedFinalAfter mirrors the Greenlight reconciler: an all-failed
// node record is final only this long after the newest attempt.
const orphanFailedFinalAfter = 3 * time.Minute

func (svc *transactionsService) markPayInFlight(id uint) {
	svc.inFlightMu.Lock()
	if svc.inFlightPays == nil {
		svc.inFlightPays = map[uint]struct{}{}
	}
	svc.inFlightPays[id] = struct{}{}
	svc.inFlightMu.Unlock()
}

func (svc *transactionsService) clearPayInFlight(id uint) {
	svc.inFlightMu.Lock()
	delete(svc.inFlightPays, id)
	svc.inFlightMu.Unlock()
}

func (svc *transactionsService) isPayInFlight(id uint) bool {
	svc.inFlightMu.Lock()
	defer svc.inFlightMu.Unlock()
	_, ok := svc.inFlightPays[id]
	return ok
}

// handleNodePaysSnapshot fails pending outgoing payments that a previous
// hub process left behind and that the node has no record of (for example
// a BOLT12 offer payment interrupted after fetchinvoice but before xpay),
// or whose node attempts all failed and are final. Without this such rows
// stay pending forever, keep their budget reserved and block paying the
// same offer again.
//
// It is safe because a row is only failed when:
//   - this hub runs Greenlight,
//   - no pay call of this process is still running for it,
//   - it was created before the node listing started,
//   - it is older than the grace period and this process has been running
//     longer than the grace period,
//   - the node listing has no record of it, or only final failed attempts.
//
// A payment the node reports as pending or complete is never failed here.
func (svc *transactionsService) handleNodePaysSnapshot(snap *lnclient.NodePaysSnapshot) {
	if snap == nil || !svc.usesGreenlightBackend() {
		return
	}
	now := time.Now()
	if now.Sub(svc.startedAt) < orphanNoRecordGrace {
		return
	}
	var rows []db.Transaction
	if err := svc.db.Where("type = ? AND state = ?", constants.TRANSACTION_TYPE_OUTGOING, constants.TRANSACTION_STATE_PENDING).Find(&rows).Error; err != nil {
		logger.Logger.WithError(err).Error("orphan pending check: failed to list pending outgoing transactions")
		return
	}
	for i := range rows {
		row := &rows[i]
		if svc.isPayInFlight(row.ID) {
			continue
		}
		if !row.CreatedAt.Before(snap.ListStartedAt) {
			continue
		}
		if now.Sub(row.CreatedAt) < orphanNoRecordGrace {
			continue
		}
		reason := ""
		if row.PaymentHash == "" {
			// A BOLT12 offer row learns its hash before xpay is sent, so a
			// row without a hash was never sent.
			reason = "payment was interrupted before it was sent"
		} else {
			switch classifyNodeRecords(snap, row.PaymentHash, now) {
			case nodeNoRecord:
				reason = "payment never reached the node"
			case nodeFailedFinal:
				reason = "payment failed (reconciled from node)"
			}
		}
		if reason == "" {
			continue
		}
		// re-check: the row may have settled or a pay call may have started
		var current db.Transaction
		if err := svc.db.Limit(1).Find(&current, &db.Transaction{ID: row.ID}).Error; err != nil || current.ID != row.ID {
			continue
		}
		if current.State != constants.TRANSACTION_STATE_PENDING || svc.isPayInFlight(row.ID) {
			continue
		}
		logger.Logger.WithField("transaction_id", row.ID).WithField("payment_hash", row.PaymentHash).
			Info("Marking orphan pending payment as failed: " + reason)
		if _, err := svc.markPaymentFailed(&current, reason); err != nil {
			logger.Logger.WithError(err).Error("orphan pending check: failed to mark payment as failed")
		}
	}
}

type nodeRecordVerdict int

const (
	nodeKeep nodeRecordVerdict = iota
	nodeNoRecord
	nodeFailedFinal
)

func classifyNodeRecords(snap *lnclient.NodePaysSnapshot, hash string, now time.Time) nodeRecordVerdict {
	prefix := "AlbyHub-keysend-" + hash + "-"
	found := false
	failed := false
	var newest time.Time
	for _, p := range snap.Pays {
		if !strings.EqualFold(p.PaymentHash, hash) && !strings.HasPrefix(p.Label, prefix) {
			continue
		}
		found = true
		switch p.Status {
		case "complete", "pending":
			return nodeKeep
		default:
			failed = true
		}
		if p.CreatedAt.After(newest) {
			newest = p.CreatedAt
		}
		if p.CompletedAt != nil && p.CompletedAt.After(newest) {
			newest = *p.CompletedAt
		}
	}
	if !found {
		return nodeNoRecord
	}
	if failed && now.Sub(newest) > orphanFailedFinalAfter {
		return nodeFailedFinal
	}
	return nodeKeep
}
