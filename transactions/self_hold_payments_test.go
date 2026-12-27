package transactions

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/getAlby/hub/constants"
	"github.com/getAlby/hub/db"
	"github.com/getAlby/hub/db/queries"
	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/tests"
)

// waitForHoldInvoiceAccepted blocks until the self payment running in another
// goroutine has marked the hold invoice as accepted.
func waitForHoldInvoiceAccepted(t *testing.T, svc *tests.TestService, paymentHash string) {
	t.Helper()
	require.Eventually(t, func() bool {
		var count int64
		err := svc.DB.Model(&db.Transaction{}).Where(&db.Transaction{
			Type:        constants.TRANSACTION_TYPE_INCOMING,
			State:       constants.TRANSACTION_STATE_ACCEPTED,
			PaymentHash: paymentHash,
		}).Count(&count).Error
		return err == nil && count == 1
	}, 10*time.Second, 5*time.Millisecond, "hold invoice was not accepted")
}

func TestSelfHoldPaymentSettled(t *testing.T) {
	ctx := context.TODO()

	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	preimage := tests.MockLNClientHoldTransaction.Preimage
	paymentHash := tests.MockLNClientHoldTransaction.PaymentHash

	app, _, err := tests.CreateApp(svc)
	require.NoError(t, err)

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	transaction, err := transactionsService.MakeHoldInvoice(ctx, 1000, "Hold payment test", "", 0, paymentHash, nil, nil, svc.LNClient, &app.ID, nil)
	require.NoError(t, err)
	assert.True(t, transaction.Hold)
	// use the pubkey from the decoded tests.MockLNClientHoldTransaction invoice
	svc.LNClient.(*tests.MockLn).Pubkey = "038a73de75fdc3c7ec951a5e0b0fa95c5cd353bd7ca72df2086aa228c1f92819a5"

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		result, err := transactionsService.SendPaymentSync(transaction.PaymentRequest, nil, nil, svc.LNClient, nil, nil)
		assert.NoError(t, err)
		require.NotNil(t, result)
		assert.Equal(t, constants.TRANSACTION_STATE_SETTLED, result.State)
		assert.Equal(t, true, result.SelfPayment)
		assert.Equal(t, false, result.Hold)
	}()

	waitForHoldInvoiceAccepted(t, svc, paymentHash)
	settledTransaction, err := transactionsService.SettleHoldInvoice(ctx, preimage, svc.LNClient, app.ID)
	assert.NoError(t, err)
	require.NotNil(t, settledTransaction)
	assert.Equal(t, constants.TRANSACTION_STATE_SETTLED, settledTransaction.State)
	assert.Equal(t, true, settledTransaction.SelfPayment)
	assert.Equal(t, true, settledTransaction.Hold)
	wg.Wait()
}
func TestSelfHoldPaymentCanceled(t *testing.T) {
	ctx := context.TODO()

	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	paymentHash := tests.MockLNClientHoldTransaction.PaymentHash

	app, _, err := tests.CreateApp(svc)
	require.NoError(t, err)

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	transaction, err := transactionsService.MakeHoldInvoice(ctx, 1000, "Hold payment test", "", 0, paymentHash, nil, nil, svc.LNClient, &app.ID, nil)
	require.NoError(t, err)
	assert.True(t, transaction.Hold)
	// use the pubkey from the decoded tests.MockLNClientHoldTransaction invoice
	svc.LNClient.(*tests.MockLn).Pubkey = "038a73de75fdc3c7ec951a5e0b0fa95c5cd353bd7ca72df2086aa228c1f92819a5"

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		result, err := transactionsService.SendPaymentSync(transaction.PaymentRequest, nil, nil, svc.LNClient, nil, nil)
		assert.ErrorIs(t, err, lnclient.NewHoldInvoiceCanceledError())
		assert.Nil(t, result)

		outgoingTransactionType := constants.TRANSACTION_TYPE_OUTGOING
		failedOutgoingTransaction, err := transactionsService.LookupTransaction(ctx, paymentHash, &outgoingTransactionType, svc.LNClient, nil)
		assert.Nil(t, err)
		require.NotNil(t, failedOutgoingTransaction)
		assert.Equal(t, constants.TRANSACTION_STATE_FAILED, failedOutgoingTransaction.State)
		assert.Equal(t, true, failedOutgoingTransaction.SelfPayment)
		assert.Equal(t, false, failedOutgoingTransaction.Hold)
	}()

	waitForHoldInvoiceAccepted(t, svc, paymentHash)
	err = transactionsService.CancelHoldInvoice(ctx, paymentHash, svc.LNClient, app.ID)
	assert.NoError(t, err)

	incomingTransactionType := constants.TRANSACTION_TYPE_INCOMING
	updatedHoldTransaction, err := transactionsService.LookupTransaction(ctx, paymentHash, &incomingTransactionType, svc.LNClient, nil)
	assert.Nil(t, err)
	assert.Equal(t, constants.TRANSACTION_STATE_FAILED, updatedHoldTransaction.State)
	assert.Equal(t, true, updatedHoldTransaction.SelfPayment)
	assert.Equal(t, true, updatedHoldTransaction.Hold)
	wg.Wait()
}

func TestSelfHoldPaymentCanceledBeforeSettleCommits(t *testing.T) {
	ctx := context.TODO()

	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	preimage := tests.MockLNClientHoldTransaction.Preimage
	paymentHash := tests.MockLNClientHoldTransaction.PaymentHash

	app, _, err := tests.CreateApp(svc)
	require.NoError(t, err)

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	transaction, err := transactionsService.MakeHoldInvoice(ctx, 1000, "Hold payment test", "", 0, paymentHash, nil, nil, svc.LNClient, &app.ID, nil)
	require.NoError(t, err)
	// use the pubkey from the decoded tests.MockLNClientHoldTransaction invoice
	svc.LNClient.(*tests.MockLn).Pubkey = "038a73de75fdc3c7ec951a5e0b0fa95c5cd353bd7ca72df2086aa228c1f92819a5"

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = transactionsService.SendPaymentSync(transaction.PaymentRequest, nil, nil, svc.LNClient, nil, nil)
	}()

	waitForHoldInvoiceAccepted(t, svc, paymentHash)

	// settle reads the invoice while it is still accepted...
	var acceptedTransaction db.Transaction
	result := svc.DB.Limit(1).Find(&acceptedTransaction, &db.Transaction{
		Type:        constants.TRANSACTION_TYPE_INCOMING,
		State:       constants.TRANSACTION_STATE_ACCEPTED,
		PaymentHash: paymentHash,
	})
	require.NoError(t, result.Error)
	require.Equal(t, int64(1), result.RowsAffected)

	// ...but the cancellation commits first
	err = transactionsService.CancelHoldInvoice(ctx, paymentHash, svc.LNClient, app.ID)
	require.NoError(t, err)
	wg.Wait()

	_, err = transactionsService.markTransactionSettled(&acceptedTransaction, preimage, 0, true)
	assert.ErrorIs(t, err, lnclient.NewHoldInvoiceCanceledError())

	incomingTransactionType := constants.TRANSACTION_TYPE_INCOMING
	incomingTransaction, err := transactionsService.LookupTransaction(ctx, paymentHash, &incomingTransactionType, svc.LNClient, nil)
	require.NoError(t, err)
	assert.Equal(t, constants.TRANSACTION_STATE_FAILED, incomingTransaction.State)

	outgoingTransactionType := constants.TRANSACTION_TYPE_OUTGOING
	outgoingTransaction, err := transactionsService.LookupTransaction(ctx, paymentHash, &outgoingTransactionType, svc.LNClient, nil)
	require.NoError(t, err)
	assert.Equal(t, constants.TRANSACTION_STATE_FAILED, outgoingTransaction.State)
}

func TestSelfHoldPaymentCanceledCannotBePaidAgain(t *testing.T) {
	ctx := context.TODO()

	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	paymentHash := tests.MockLNClientHoldTransaction.PaymentHash

	app, _, err := tests.CreateApp(svc)
	require.NoError(t, err)

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	transaction, err := transactionsService.MakeHoldInvoice(ctx, 1000, "Hold payment test", "", 0, paymentHash, nil, nil, svc.LNClient, &app.ID, nil)
	require.NoError(t, err)
	// use the pubkey from the decoded tests.MockLNClientHoldTransaction invoice
	svc.LNClient.(*tests.MockLn).Pubkey = "038a73de75fdc3c7ec951a5e0b0fa95c5cd353bd7ca72df2086aa228c1f92819a5"

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = transactionsService.SendPaymentSync(transaction.PaymentRequest, nil, nil, svc.LNClient, nil, nil)
	}()

	waitForHoldInvoiceAccepted(t, svc, paymentHash)
	err = transactionsService.CancelHoldInvoice(ctx, paymentHash, svc.LNClient, app.ID)
	require.NoError(t, err)
	wg.Wait()

	// a failed payment cannot be retried immediately
	err = svc.DB.Model(&db.Transaction{}).
		Where("type = ? AND payment_hash = ?", constants.TRANSACTION_TYPE_OUTGOING, paymentHash).
		UpdateColumn("updated_at", time.Now().Add(-failedPaymentRetryDelay-time.Second)).Error
	require.NoError(t, err)

	result, err := transactionsService.SendPaymentSync(transaction.PaymentRequest, nil, nil, svc.LNClient, nil, nil)
	assert.ErrorIs(t, err, NewNotFoundError())
	assert.Nil(t, result)

	incomingTransactionType := constants.TRANSACTION_TYPE_INCOMING
	incomingTransaction, err := transactionsService.LookupTransaction(ctx, paymentHash, &incomingTransactionType, svc.LNClient, nil)
	require.NoError(t, err)
	assert.Equal(t, constants.TRANSACTION_STATE_FAILED, incomingTransaction.State)

	var outgoingTransactions []db.Transaction
	err = svc.DB.Find(&outgoingTransactions, &db.Transaction{
		Type:        constants.TRANSACTION_TYPE_OUTGOING,
		PaymentHash: paymentHash,
	}).Error
	require.NoError(t, err)
	require.Len(t, outgoingTransactions, 2)
	for _, outgoingTransaction := range outgoingTransactions {
		assert.Equal(t, constants.TRANSACTION_STATE_FAILED, outgoingTransaction.State)
	}
}

// createHeldSelfPayment creates the state a hub restart leaves behind while an
// isolated app pays a hold invoice of the same hub: the invoice is accepted and
// the payment is pending, but nothing waits for its result anymore.
func createHeldSelfPayment(t *testing.T, svc *tests.TestService, transactionsService *transactionsService) (payer *db.App, payee *db.App) {
	t.Helper()

	payee, _, err := tests.CreateApp(svc)
	require.NoError(t, err)
	payer, _, err = tests.CreateApp(svc)
	require.NoError(t, err)
	require.NoError(t, svc.DB.Model(payer).Update("isolated", true).Error)
	require.NoError(t, svc.DB.Create(&db.Transaction{
		AppId:      &payer.ID,
		Type:       constants.TRANSACTION_TYPE_INCOMING,
		State:      constants.TRANSACTION_STATE_SETTLED,
		AmountMsat: 1_000_000,
	}).Error)

	paymentHash := tests.MockLNClientHoldTransaction.PaymentHash
	invoice, err := transactionsService.MakeHoldInvoice(context.TODO(), 1000, "Hold payment test", "", 0, paymentHash, nil, nil, svc.LNClient, &payee.ID, nil)
	require.NoError(t, err)
	require.NoError(t, svc.DB.Create(&db.Transaction{
		AppId:          &payer.ID,
		Type:           constants.TRANSACTION_TYPE_OUTGOING,
		State:          constants.TRANSACTION_STATE_PENDING,
		AmountMsat:     invoice.AmountMsat,
		FeeReserveMsat: CalculateFeeReserveMsat(invoice.AmountMsat),
		PaymentRequest: invoice.PaymentRequest,
		PaymentHash:    paymentHash,
		SelfPayment:    true,
	}).Error)
	transactionsService.markHoldInvoiceAccepted(invoice.PaymentRequest, paymentHash, 100, true)

	return payer, payee
}

func TestSelfHoldPaymentCanceledAfterRestart(t *testing.T) {
	ctx := context.TODO()

	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	payer, payee := createHeldSelfPayment(t, svc, transactionsService)

	paymentHash := tests.MockLNClientHoldTransaction.PaymentHash
	require.NoError(t, transactionsService.CancelHoldInvoice(ctx, paymentHash, svc.LNClient, payee.ID))

	outgoingTransactionType := constants.TRANSACTION_TYPE_OUTGOING
	outgoingTransaction, err := transactionsService.LookupTransaction(ctx, paymentHash, &outgoingTransactionType, svc.LNClient, nil)
	require.NoError(t, err)
	assert.Equal(t, constants.TRANSACTION_STATE_FAILED, outgoingTransaction.State)

	balanceMsat, err := queries.GetIsolatedBalanceMsat(svc.DB, payer.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(1_000_000), balanceMsat)
}

func TestSelfHoldPaymentSettledAfterRestart(t *testing.T) {
	ctx := context.TODO()

	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	payer, payee := createHeldSelfPayment(t, svc, transactionsService)

	preimage := tests.MockLNClientHoldTransaction.Preimage
	paymentHash := tests.MockLNClientHoldTransaction.PaymentHash
	settledTransaction, err := transactionsService.SettleHoldInvoice(ctx, preimage, svc.LNClient, payee.ID)
	require.NoError(t, err)

	outgoingTransactionType := constants.TRANSACTION_TYPE_OUTGOING
	outgoingTransaction, err := transactionsService.LookupTransaction(ctx, paymentHash, &outgoingTransactionType, svc.LNClient, nil)
	require.NoError(t, err)
	assert.Equal(t, constants.TRANSACTION_STATE_SETTLED, outgoingTransaction.State)
	require.NotNil(t, outgoingTransaction.Preimage)
	assert.Equal(t, preimage, *outgoingTransaction.Preimage)

	balanceMsat, err := queries.GetIsolatedBalanceMsat(svc.DB, payer.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(1_000_000-settledTransaction.AmountMsat), balanceMsat)
}

func TestSelfHoldPaymentCanBeRetriedAfterDatabaseError(t *testing.T) {
	ctx := context.TODO()
	preimage := tests.MockLNClientHoldTransaction.Preimage
	paymentHash := tests.MockLNClientHoldTransaction.PaymentHash

	for _, tt := range []struct {
		name          string
		finish        func(transactionsService *transactionsService, svc *tests.TestService, payee *db.App) error
		expectedState string
	}{
		{"settle", func(transactionsService *transactionsService, svc *tests.TestService, payee *db.App) error {
			_, err := transactionsService.SettleHoldInvoice(ctx, preimage, svc.LNClient, payee.ID)
			return err
		}, constants.TRANSACTION_STATE_SETTLED},
		{"cancel", func(transactionsService *transactionsService, svc *tests.TestService, payee *db.App) error {
			return transactionsService.CancelHoldInvoice(ctx, paymentHash, svc.LNClient, payee.ID)
		}, constants.TRANSACTION_STATE_FAILED},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc, err := tests.CreateTestService(t)
			require.NoError(t, err)
			defer svc.Remove()

			transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
			_, payee := createHeldSelfPayment(t, svc, transactionsService)
			mockEventConsumer := tests.NewMockEventConsumer()
			svc.EventPublisher.RegisterSubscriber(mockEventConsumer)

			getState := func(transactionType string) string {
				var transaction db.Transaction
				require.NoError(t, svc.DB.Take(&transaction, &db.Transaction{Type: transactionType, PaymentHash: paymentHash}).Error)
				return transaction.State
			}

			// fail to update the outgoing payment
			const callbackName = "test:fail_outgoing_update"
			require.NoError(t, svc.DB.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
				if transaction, ok := tx.Statement.Model.(*db.Transaction); ok && transaction.Type == constants.TRANSACTION_TYPE_OUTGOING {
					_ = tx.AddError(errors.New("database error"))
				}
			}))
			require.ErrorContains(t, tt.finish(transactionsService, svc, payee), "database error")
			assert.Equal(t, constants.TRANSACTION_STATE_ACCEPTED, getState(constants.TRANSACTION_TYPE_INCOMING))
			assert.Equal(t, constants.TRANSACTION_STATE_PENDING, getState(constants.TRANSACTION_TYPE_OUTGOING))
			assert.Empty(t, mockEventConsumer.GetConsumedEvents())

			require.NoError(t, svc.DB.Callback().Update().Remove(callbackName))
			require.NoError(t, tt.finish(transactionsService, svc, payee))
			assert.Equal(t, tt.expectedState, getState(constants.TRANSACTION_TYPE_INCOMING))
			assert.Equal(t, tt.expectedState, getState(constants.TRANSACTION_TYPE_OUTGOING))
		})
	}
}
