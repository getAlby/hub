package transactions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
	"gorm.io/datatypes"
	"gorm.io/gorm"

	"github.com/getAlby/hub/config"
	"github.com/getAlby/hub/constants"
	"github.com/getAlby/hub/db"
	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/logger"
)

func (svc *transactionsService) PayOfferSync(ctx context.Context, offer string, offerInfo *lnclient.OfferInfo, amountMsat *uint64, payerNote string, metadata map[string]interface{}, lnClient lnclient.LNClient, appId *uint, requestEventId *uint) (*Transaction, error) {
	var metadataBytes []byte
	if metadata != nil {
		var err error
		metadataBytes, err = json.Marshal(metadata)
		if err != nil {
			return nil, err
		}
		if len(metadataBytes) > constants.INVOICE_METADATA_MAX_LENGTH {
			return nil, fmt.Errorf("encoded payment metadata provided is too large. Limit: %d Received: %d", constants.INVOICE_METADATA_MAX_LENGTH, len(metadataBytes))
		}
	}

	paymentAmountMsat := uint64(0)
	if offerInfo.AmountMsat != nil {
		paymentAmountMsat = *offerInfo.AmountMsat
		if amountMsat != nil && *amountMsat != 0 && *amountMsat != paymentAmountMsat {
			return nil, fmt.Errorf("amount %d does not match the offer amount %d", *amountMsat, paymentAmountMsat)
		}
	} else if amountMsat != nil && *amountMsat > 0 {
		paymentAmountMsat = *amountMsat
	} else {
		return nil, errors.New("an amount is required to pay a variable-amount offer")
	}

	var dbTransaction db.Transaction
	err := func() error {
		balanceValidationLock.Lock()
		defer balanceValidationLock.Unlock()
		return svc.db.Transaction(func(tx *gorm.DB) error {
			// offers are reusable, so unlike invoices they can be paid more than
			// once. But only one payment can be pending for an offer at a time:
			// a retry while an earlier payment is still pending could pay twice.
			var existingPendingTransaction db.Transaction
			pendingResult := tx.Limit(1).Find(&existingPendingTransaction, &db.Transaction{
				Type:           constants.TRANSACTION_TYPE_OUTGOING,
				PaymentRequest: strings.ToLower(offer),
				State:          constants.TRANSACTION_STATE_PENDING,
			})
			if pendingResult.Error != nil {
				logger.Logger.WithField("offer", offer).WithError(pendingResult.Error).Error("Failed to check for pending payments for this offer")
				return errors.New("failed to check for existing payments")
			}
			if pendingResult.RowsAffected > 0 {
				logger.Logger.WithField("offer", offer).Debug("this offer already has a pending payment")
				return errors.New("there is already a payment pending for this offer")
			}

			if err := svc.validateCanPay(tx, appId, paymentAmountMsat, offerInfo.Description, false); err != nil {
				return err
			}
			dbTransaction = db.Transaction{
				AppId:          appId,
				RequestEventId: requestEventId,
				Type:           constants.TRANSACTION_TYPE_OUTGOING,
				State:          constants.TRANSACTION_STATE_PENDING,
				FeeReserveMsat: CalculateFeeReserveMsat(paymentAmountMsat),
				AmountMsat:     paymentAmountMsat,
				PaymentRequest: strings.ToLower(offer),
				Description:    offerInfo.Description,
				Metadata:       datatypes.JSON(metadataBytes),
			}
			return tx.Create(&dbTransaction).Error
		})
	}()
	if err != nil {
		logger.Logger.WithField("offer", offer).WithError(err).Error("Failed to create DB transaction")
		return nil, err
	}
	svc.markPayInFlight(dbTransaction.ID)
	defer svc.clearPayInFlight(dbTransaction.ID)

	offerPayer, ok := lnClient.(lnclient.Bolt12OfferPayer)
	if !ok {
		return nil, errors.New("paying BOLT12 offers is not supported by this LN backend")
	}
	payCtx := lnclient.WithOfferPaymentHashCallback(ctx, func(paymentHash string) {
		if updateErr := svc.db.Model(&dbTransaction).Update("payment_hash", paymentHash).Error; updateErr != nil {
			logger.Logger.WithField("offer", offer).WithError(updateErr).Error("Failed to persist pending BOLT12 payment hash before pay")
		} else {
			dbTransaction.PaymentHash = paymentHash
		}
	})
	response, err := offerPayer.PayOfferSync(payCtx, offer, amountMsat, payerNote)
	if err != nil {
		if response != nil && response.PaymentHash != "" {
			if updateErr := svc.db.Model(&dbTransaction).Update("payment_hash", response.PaymentHash).Error; updateErr != nil {
				logger.Logger.WithField("offer", offer).WithError(updateErr).Error("Failed to persist pending BOLT12 payment hash")
			}
		}
		if errors.Is(err, lnclient.ErrPaymentPending) {
			return nil, err
		}
		if _, markFailedErr := svc.markPaymentFailed(&dbTransaction, err.Error()); markFailedErr != nil {
			logger.Logger.WithField("offer", offer).WithError(markFailedErr).Error("Failed to mark BOLT12 payment as failed")
		}
		return nil, err
	}
	if response == nil || response.Preimage == "" || response.PaymentHash == "" {
		err := errors.New("BOLT12 payment returned no payment proof")
		if _, markFailedErr := svc.markPaymentFailed(&dbTransaction, err.Error()); markFailedErr != nil {
			logger.Logger.WithField("offer", offer).WithError(markFailedErr).Error("Failed to mark BOLT12 payment as failed")
		}
		return nil, err
	}

	dbTransaction.PaymentHash = response.PaymentHash
	settledTransaction, err := svc.markTransactionSettled(&dbTransaction, response.Preimage, response.FeeMsat, false)
	if err != nil {
		return nil, err
	}
	return settledTransaction, nil
}

// remapRequestedPaymentHash moves a pending outgoing payment recorded under a
// synthesized keysend payment hash to the hash the backend actually used
// (lnclient.MetadataRequestedPaymentHash), so the sent event finds it.
func (svc *transactionsService) remapRequestedPaymentHash(lnClientTransaction *lnclient.Transaction) {
	if lnClientTransaction == nil || lnClientTransaction.Metadata == nil {
		return
	}
	requested, ok := lnClientTransaction.Metadata[lnclient.MetadataRequestedPaymentHash].(string)
	if !ok || requested == "" || requested == lnClientTransaction.PaymentHash {
		return
	}
	result := svc.db.Model(&db.Transaction{}).
		Where("type = ? AND state = ? AND payment_hash = ?", constants.TRANSACTION_TYPE_OUTGOING, constants.TRANSACTION_STATE_PENDING, requested).
		Updates(map[string]interface{}{"payment_hash": lnClientTransaction.PaymentHash})
	if result.Error != nil {
		logger.Logger.WithError(result.Error).Error("Failed to remap keysend payment hash")
	}
}

// usesGreenlightBackend reports whether this hub is configured to use the
// Greenlight backend. The restored-history date handling only applies to
// Greenlight, which replays its payment history on startup; other backends
// keep the upstream behaviour.
func (svc *transactionsService) usesGreenlightBackend() bool {
	var userConfig db.UserConfig
	if err := svc.db.Where(&db.UserConfig{Key: "LNBackendType"}).Limit(1).Find(&userConfig).Error; err != nil {
		return false
	}
	return userConfig.Value == config.GreenlightBackendType
}

// setNodeTransactionTimes copies the node's own timestamps onto a transaction
// that is imported from a node notification, so payments made before this hub
// database existed (for example after restoring a node from its seed) keep
// their real dates instead of the import time. Nodes that do not report a
// time leave the fields unset, and the database uses the current time.
// It only applies to the Greenlight backend.
func (svc *transactionsService) setNodeTransactionTimes(dbTransaction *db.Transaction, lnClientTransaction *lnclient.Transaction) {
	if !svc.usesGreenlightBackend() {
		return
	}
	if lnClientTransaction.CreatedAt > 0 {
		dbTransaction.CreatedAt = time.Unix(lnClientTransaction.CreatedAt, 0)
	}
	if lnClientTransaction.SettledAt != nil && *lnClientTransaction.SettledAt > 0 {
		settledAt := time.Unix(*lnClientTransaction.SettledAt, 0)
		dbTransaction.SettledAt = &settledAt
	}
	// the transaction list is ordered by, and shows, updated_at, so an
	// imported transaction gets the node's time there as well (GORM keeps a
	// non-zero updated_at on create)
	if updatedAt, ok := nodeHistoryUpdatedAt(lnClientTransaction); ok {
		dbTransaction.UpdatedAt = updatedAt
	}
}

// nodeHistoryUpdatedAt returns the time an imported transaction should carry
// as updated_at: the node's settled time, or the node's created time when the
// node reports no settled time.
func nodeHistoryUpdatedAt(lnClientTransaction *lnclient.Transaction) (time.Time, bool) {
	if lnClientTransaction.SettledAt != nil && *lnClientTransaction.SettledAt > 0 {
		return time.Unix(*lnClientTransaction.SettledAt, 0), true
	}
	if lnClientTransaction.CreatedAt > 0 {
		return time.Unix(lnClientTransaction.CreatedAt, 0), true
	}
	return time.Time{}, false
}

// importedUpdatedAtTolerance is how much later than the settlement a settled
// transaction's updated_at may be before it is treated as the time of a later
// import rather than the settlement itself.
const importedUpdatedAtTolerance = time.Minute

// nodeTimePrecision is the precision of the timestamps reported by the node.
const nodeTimePrecision = time.Second

// correctImportedTransactionTimes fixes the dates of a settled transaction
// that was imported with the import time instead of the node's time. A
// transaction recorded by this hub is always created before (or when) the
// node records the payment, so a stored created_at later than the node's
// created_at means the row was imported afterwards. Only such rows change.
func (svc *transactionsService) correctImportedTransactionTimes(dbTransaction *db.Transaction, lnClientTransaction *lnclient.Transaction) {
	if dbTransaction.ID == 0 || lnClientTransaction.CreatedAt <= 0 {
		return
	}
	if !svc.usesGreenlightBackend() {
		return
	}
	var current db.Transaction
	result := svc.db.Limit(1).Find(&current, dbTransaction.ID)
	if result.Error != nil || result.RowsAffected == 0 || current.State != constants.TRANSACTION_STATE_SETTLED {
		return
	}
	nodeCreatedAt := time.Unix(lnClientTransaction.CreatedAt, 0)
	updates := map[string]interface{}{}
	// node times have one-second precision, while a row recorded by this hub
	// keeps fractions of a second, so allow one second before treating a
	// later created_at as the time of an import
	if current.CreatedAt.After(nodeCreatedAt.Add(nodeTimePrecision)) {
		// imported with the import time: restore the node's dates
		updates["created_at"] = nodeCreatedAt
		if lnClientTransaction.SettledAt != nil && *lnClientTransaction.SettledAt > 0 {
			updates["settled_at"] = time.Unix(*lnClientTransaction.SettledAt, 0)
		}
		if updatedAt, ok := nodeHistoryUpdatedAt(lnClientTransaction); ok {
			updates["updated_at"] = updatedAt
		}
	} else if updatedAt, ok := importedUpdatedAtToCorrect(&current, lnClientTransaction); ok {
		// dates already correct, but updated_at is still the import time
		updates["updated_at"] = updatedAt
	}
	if len(updates) == 0 {
		return
	}
	if err := svc.db.Model(&db.Transaction{}).Where("id = ?", current.ID).UpdateColumns(updates).Error; err != nil {
		logger.Logger.WithField("payment_hash", current.PaymentHash).WithError(err).Error("Failed to correct imported transaction times")
		return
	}
	logger.Logger.WithFields(logrus.Fields{
		"payment_hash": current.PaymentHash,
		"type":         current.Type,
	}).Info("Corrected imported transaction times")
}

// importedUpdatedAtToCorrect returns the node's time for updated_at when a
// settled transaction already has the node's dates but its updated_at is
// still the time it was imported or corrected.
//
// This is safe for transactions recorded by this hub: the hub settles a
// transaction by writing settled_at and updated_at in the same update, both
// with its own clock, even when it learns about the settlement late (for
// example at startup after being offline). Such a row therefore has
// updated_at within moments of settled_at. An imported row keeps the import
// time in updated_at while settled_at holds the node's settlement time, so
// its updated_at is later than both by far more than the tolerance. Rows
// whose updated_at is earlier than the settlement (for example an expired
// invoice settled afterwards without bumping updated_at) are left alone.
func importedUpdatedAtToCorrect(current *db.Transaction, lnClientTransaction *lnclient.Transaction) (time.Time, bool) {
	updatedAt, ok := nodeHistoryUpdatedAt(lnClientTransaction)
	if !ok || current.SettledAt == nil {
		return time.Time{}, false
	}
	if current.UpdatedAt.After(updatedAt.Add(importedUpdatedAtTolerance)) &&
		current.UpdatedAt.After(current.SettledAt.Add(importedUpdatedAtTolerance)) {
		return updatedAt, true
	}
	return time.Time{}, false
}
