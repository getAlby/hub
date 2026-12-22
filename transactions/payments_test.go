package transactions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	decodepay "github.com/nbd-wtf/ln-decodepay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/getAlby/hub/constants"
	"github.com/getAlby/hub/db"
	"github.com/getAlby/hub/events"
	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/tests"
)

func TestSendPaymentSync_NoApp(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	metadata := map[string]interface{}{
		"a": 123,
	}

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	transaction, err := transactionsService.SendPaymentSync(tests.MockLNClientTransaction.Invoice, nil, metadata, svc.LNClient, nil, nil)

	assert.NoError(t, err)
	assert.Equal(t, uint64(123000), transaction.AmountMsat)
	assert.Equal(t, constants.TRANSACTION_STATE_SETTLED, transaction.State)
	assert.Zero(t, transaction.FeeReserveMsat)
	assert.Equal(t, "123preimage", *transaction.Preimage)

	paymentRequest, err := decodepay.Decodepay(tests.MockLNClientTransaction.Invoice)
	require.NoError(t, err)
	assert.Equal(t, int64(paymentRequest.CreatedAt+paymentRequest.Expiry), transaction.ExpiresAt.Unix())

	type dummyMetadata struct {
		A int `json:"a"`
	}
	var decodedMetadata dummyMetadata
	err = json.Unmarshal(transaction.Metadata, &decodedMetadata)
	assert.NoError(t, err)
	assert.Equal(t, 123, decodedMetadata.A)
}

func TestSendPaymentSync_ZeroAmount(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	metadata := map[string]interface{}{
		"a": 123,
	}

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	amount := uint64(1234)
	transaction, err := transactionsService.SendPaymentSync(tests.MockZeroAmountInvoice, &amount, metadata, svc.LNClient, nil, nil)

	assert.NoError(t, err)
	assert.Equal(t, amount, transaction.AmountMsat)
	assert.Equal(t, constants.TRANSACTION_STATE_SETTLED, transaction.State)
	assert.Zero(t, transaction.FeeReserveMsat)
	assert.Equal(t, "123preimage", *transaction.Preimage)
}

func TestSendPaymentSync_AmountOnNonZeroAmountInvoice(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	metadata := map[string]interface{}{
		"a": 123,
	}

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	amount := uint64(1234)
	transaction, err := transactionsService.SendPaymentSync(tests.MockInvoice, &amount, metadata, svc.LNClient, nil, nil)

	assert.EqualError(t, err, "amount cannot be specified for an invoice that already has an amount")
	assert.Nil(t, transaction)

	var count int64
	require.NoError(t, svc.DB.Model(&db.Transaction{}).Count(&count).Error)
	assert.Zero(t, count)
}

func TestSendPaymentSync_MatchingAmountOnNonZeroAmountInvoice(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	amount := uint64(123_000)
	transaction, err := transactionsService.SendPaymentSync(tests.MockInvoice, &amount, nil, svc.LNClient, nil, nil)

	assert.NoError(t, err)
	assert.Equal(t, uint64(123_000), transaction.AmountMsat)
	assert.Equal(t, constants.TRANSACTION_STATE_SETTLED, transaction.State)
	assert.Zero(t, transaction.FeeReserveMsat)
	assert.Equal(t, "123preimage", *transaction.Preimage)
}

func TestSendPaymentSync_MetadataTooLarge(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	metadata := make(map[string]interface{})
	metadata["randomkey"] = strings.Repeat("a", constants.INVOICE_METADATA_MAX_LENGTH-15) // json encoding adds 16 characters

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	transaction, err := transactionsService.SendPaymentSync(tests.MockLNClientTransaction.Invoice, nil, metadata, svc.LNClient, nil, nil)

	assert.Error(t, err)
	assert.Equal(t, fmt.Sprintf("encoded payment metadata provided is too large. Limit: %d Received: %d", constants.INVOICE_METADATA_MAX_LENGTH, constants.INVOICE_METADATA_MAX_LENGTH+1), err.Error())
	assert.Nil(t, transaction)
}

func TestSendPaymentSync_Duplicate_AlreadyPaid(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	svc.DB.Create(&db.Transaction{
		State:          constants.TRANSACTION_STATE_SETTLED,
		Type:           constants.TRANSACTION_TYPE_OUTGOING,
		PaymentRequest: tests.MockLNClientTransaction.Invoice,
		PaymentHash:    tests.MockLNClientTransaction.PaymentHash,
		AmountMsat:     123000,
	})

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	transaction, err := transactionsService.SendPaymentSync(tests.MockLNClientTransaction.Invoice, nil, nil, svc.LNClient, nil, nil)

	assert.Error(t, err)
	assert.Equal(t, "this invoice has already been paid", err.Error())
	assert.Nil(t, transaction)
}

func TestSendPaymentSync_Duplicate_Pending(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	svc.DB.Create(&db.Transaction{
		State:          constants.TRANSACTION_STATE_PENDING,
		Type:           constants.TRANSACTION_TYPE_OUTGOING,
		PaymentHash:    tests.MockLNClientTransaction.PaymentHash,
		PaymentRequest: tests.MockLNClientTransaction.Invoice,
		AmountMsat:     123000,
	})

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	transaction, err := transactionsService.SendPaymentSync(tests.MockLNClientTransaction.Invoice, nil, nil, svc.LNClient, nil, nil)

	assert.Error(t, err)
	assert.Equal(t, "there is already a payment pending for this invoice", err.Error())
	assert.Nil(t, transaction)
}

func TestSendPaymentSync_FailedPaymentCanBeRetriedAfterDelay(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	svc.DB.Create(&db.Transaction{
		State:          constants.TRANSACTION_STATE_FAILED,
		Type:           constants.TRANSACTION_TYPE_OUTGOING,
		PaymentHash:    tests.MockLNClientTransaction.PaymentHash,
		PaymentRequest: tests.MockLNClientTransaction.Invoice,
		AmountMsat:     123000,
		UpdatedAt:      time.Now().Add(-failedPaymentRetryDelay - time.Second),
	})

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	_, err = transactionsService.SendPaymentSync(tests.MockLNClientTransaction.Invoice, nil, nil, svc.LNClient, nil, nil)

	assert.NoError(t, err)
}

func TestSendPaymentSync_FailedPaymentCannotBeRetriedImmediately(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	svc.DB.Create(&db.Transaction{
		State:          constants.TRANSACTION_STATE_FAILED,
		Type:           constants.TRANSACTION_TYPE_OUTGOING,
		PaymentHash:    tests.MockLNClientTransaction.PaymentHash,
		PaymentRequest: tests.MockLNClientTransaction.Invoice,
		AmountMsat:     123000,
	})

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	transaction, err := transactionsService.SendPaymentSync(tests.MockLNClientTransaction.Invoice, nil, nil, svc.LNClient, nil, nil)

	assert.Error(t, err)
	assert.Equal(t, "this payment failed recently, please try again in a few seconds", err.Error())
	assert.Nil(t, transaction)
}

func TestSendPaymentSync_Duplicate_SameHashDifferentInvoice(t *testing.T) {
	states := []string{
		constants.TRANSACTION_STATE_PENDING,
		constants.TRANSACTION_STATE_SETTLED,
		constants.TRANSACTION_STATE_FAILED,
	}
	for _, state := range states {
		t.Run(state, func(t *testing.T) {
			svc, err := tests.CreateTestService(t)
			require.NoError(t, err)
			defer svc.Remove()

			svc.DB.Create(&db.Transaction{
				State:          state,
				Type:           constants.TRANSACTION_TYPE_OUTGOING,
				PaymentHash:    tests.MockLNClientTransaction.PaymentHash,
				PaymentRequest: "lnbcrt1another-invoice-with-the-same-hash",
				AmountMsat:     1000,
				UpdatedAt:      time.Now().Add(-failedPaymentRetryDelay - time.Second),
			})

			transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
			transaction, err := transactionsService.SendPaymentSync(tests.MockLNClientTransaction.Invoice, nil, nil, svc.LNClient, nil, nil)

			assert.Error(t, err)
			assert.Equal(t, "payment hash is already in use", err.Error())
			assert.Nil(t, transaction)
		})
	}
}

func TestSendPaymentSync_Duplicate_SameHashKeysend(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	// an earlier keysend payment (no payment request) with the same payment hash
	svc.DB.Create(&db.Transaction{
		State:       constants.TRANSACTION_STATE_FAILED,
		Type:        constants.TRANSACTION_TYPE_OUTGOING,
		PaymentHash: tests.MockLNClientTransaction.PaymentHash,
		AmountMsat:  1000,
		UpdatedAt:   time.Now().Add(-failedPaymentRetryDelay - time.Second),
	})

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	transaction, err := transactionsService.SendPaymentSync(tests.MockLNClientTransaction.Invoice, nil, nil, svc.LNClient, nil, nil)

	assert.Error(t, err)
	assert.Equal(t, "payment hash is already in use", err.Error())
	assert.Nil(t, transaction)
}

func TestMarkSettled_Sent(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	dbTransaction := db.Transaction{
		State:       constants.TRANSACTION_STATE_PENDING,
		Type:        constants.TRANSACTION_TYPE_OUTGOING,
		PaymentHash: tests.MockLNClientTransaction.PaymentHash,
		AmountMsat:  123000,
	}
	svc.DB.Create(&dbTransaction)

	mockEventConsumer := tests.NewMockEventConsumer()
	svc.EventPublisher.RegisterSubscriber(mockEventConsumer)
	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	_, err = transactionsService.markTransactionSettled(&dbTransaction, "test", 0, false)

	assert.NoError(t, err)
	assert.Equal(t, constants.TRANSACTION_STATE_SETTLED, dbTransaction.State)
	consumedEvents := mockEventConsumer.WaitForConsumedEvents(1)
	assert.Equal(t, 1, len(consumedEvents))
	assert.Equal(t, "nwc_payment_sent", consumedEvents[0].Event)
	settledTransaction := consumedEvents[0].Properties.(*db.Transaction)
	assert.Equal(t, &dbTransaction, settledTransaction)
}

func TestMarkSettled_Twice(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	dbTransaction := db.Transaction{
		State:       constants.TRANSACTION_STATE_PENDING,
		Type:        constants.TRANSACTION_TYPE_OUTGOING,
		PaymentHash: tests.MockLNClientTransaction.PaymentHash,
		AmountMsat:  123000,
	}
	svc.DB.Create(&dbTransaction)

	mockEventConsumer := tests.NewMockEventConsumer()
	svc.EventPublisher.RegisterSubscriber(mockEventConsumer)
	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	var wg sync.WaitGroup
	n := 10
	markErrors := make([]error, n)
	wg.Add(n)
	for i := range n {
		go func() {
			defer wg.Done()
			// load an independent copy so goroutines don't share the struct
			var transactionCopy db.Transaction
			if err := svc.DB.First(&transactionCopy, dbTransaction.ID).Error; err != nil {
				markErrors[i] = err
				return
			}
			_, markErrors[i] = transactionsService.markTransactionSettled(&transactionCopy, "test", 0, false)
		}()
	}
	wg.Wait()

	for _, markError := range markErrors {
		assert.NoError(t, markError)
	}

	// ensure we only mark transaction settled once and only fire
	// settled notifications once
	var reloadedTransaction db.Transaction
	require.NoError(t, svc.DB.First(&reloadedTransaction, dbTransaction.ID).Error)
	assert.Equal(t, constants.TRANSACTION_STATE_SETTLED, reloadedTransaction.State)
	consumedEvents := mockEventConsumer.WaitForConsumedEvents(1)
	assert.Equal(t, 1, len(consumedEvents))
	assert.Equal(t, "nwc_payment_sent", consumedEvents[0].Event)
	settledTransaction := consumedEvents[0].Properties.(*db.Transaction)
	assert.Equal(t, constants.TRANSACTION_STATE_SETTLED, settledTransaction.State)
	assert.Equal(t, dbTransaction.PaymentHash, settledTransaction.PaymentHash)
}

func TestMarkSettled_Received(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	dbTransaction := db.Transaction{
		State:       constants.TRANSACTION_STATE_PENDING,
		Type:        constants.TRANSACTION_TYPE_INCOMING,
		PaymentHash: tests.MockLNClientTransaction.PaymentHash,
		AmountMsat:  123000,
	}
	svc.DB.Create(&dbTransaction)

	mockEventConsumer := tests.NewMockEventConsumer()
	svc.EventPublisher.RegisterSubscriber(mockEventConsumer)
	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	_, err = transactionsService.markTransactionSettled(&dbTransaction, "test", 0, false)

	assert.NoError(t, err)
	assert.Equal(t, constants.TRANSACTION_STATE_SETTLED, dbTransaction.State)
	consumedEvents := mockEventConsumer.WaitForConsumedEvents(1)
	assert.Equal(t, 1, len(consumedEvents))
	assert.Equal(t, "nwc_payment_received", consumedEvents[0].Event)
	settledTransaction := consumedEvents[0].Properties.(*db.Transaction)
	assert.Equal(t, &dbTransaction, settledTransaction)
}

func TestDoNotMarkSettledTwice(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	settledAt := time.Now().Add(time.Duration(-1) * time.Minute)
	dbTransaction := db.Transaction{
		State:       constants.TRANSACTION_STATE_SETTLED,
		Type:        constants.TRANSACTION_TYPE_OUTGOING,
		PaymentHash: tests.MockLNClientTransaction.PaymentHash,
		AmountMsat:  123000,
		SettledAt:   &settledAt,
	}
	svc.DB.Create(&dbTransaction)

	mockEventConsumer := tests.NewMockEventConsumer()
	svc.EventPublisher.RegisterSubscriber(mockEventConsumer)
	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	_, err = transactionsService.markTransactionSettled(&dbTransaction, "test", 0, false)

	assert.NoError(t, err)
	assert.Zero(t, len(mockEventConsumer.GetConsumedEvents()))
}

func TestMarkFailed(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	dbTransaction := db.Transaction{
		State:       constants.TRANSACTION_STATE_PENDING,
		Type:        constants.TRANSACTION_TYPE_OUTGOING,
		PaymentHash: tests.MockLNClientTransaction.PaymentHash,
		AmountMsat:  123000,
	}
	svc.DB.Create(&dbTransaction)

	mockEventConsumer := tests.NewMockEventConsumer()
	svc.EventPublisher.RegisterSubscriber(mockEventConsumer)
	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	markedFailed, err := transactionsService.markPaymentFailed(&dbTransaction, "some routing error")

	assert.NoError(t, err)
	assert.True(t, markedFailed)
	assert.Equal(t, constants.TRANSACTION_STATE_FAILED, dbTransaction.State)
	consumedEvents := mockEventConsumer.WaitForConsumedEvents(1)
	assert.Equal(t, 1, len(consumedEvents))
	assert.Equal(t, "nwc_payment_failed", consumedEvents[0].Event)
	settledTransaction := consumedEvents[0].Properties.(*db.Transaction)
	assert.Equal(t, &dbTransaction, settledTransaction)
	assert.Equal(t, "some routing error", settledTransaction.FailureReason)
}

func TestDoNotMarkFailedTwice(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	updatedAt := time.Now().Add(time.Duration(-1) * time.Minute)
	dbTransaction := db.Transaction{
		State:       constants.TRANSACTION_STATE_FAILED,
		Type:        constants.TRANSACTION_TYPE_OUTGOING,
		PaymentHash: tests.MockLNClientTransaction.PaymentHash,
		AmountMsat:  123000,
		UpdatedAt:   updatedAt,
	}
	svc.DB.Create(&dbTransaction)

	mockEventConsumer := tests.NewMockEventConsumer()
	svc.EventPublisher.RegisterSubscriber(mockEventConsumer)
	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	markedFailed, err := transactionsService.markPaymentFailed(&dbTransaction, "some routing error")

	assert.NoError(t, err)
	assert.False(t, markedFailed)
	assert.Equal(t, updatedAt, dbTransaction.UpdatedAt)
	assert.Zero(t, len(mockEventConsumer.GetConsumedEvents()))
}

func TestDoNotMarkSettledPaymentFailed(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	settledAt := time.Now()
	dbTransaction := db.Transaction{
		State:       constants.TRANSACTION_STATE_SETTLED,
		Type:        constants.TRANSACTION_TYPE_OUTGOING,
		PaymentHash: tests.MockLNClientTransaction.PaymentHash,
		AmountMsat:  123000,
		SettledAt:   &settledAt,
	}
	svc.DB.Create(&dbTransaction)

	mockEventConsumer := tests.NewMockEventConsumer()
	svc.EventPublisher.RegisterSubscriber(mockEventConsumer)
	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	markedFailed, err := transactionsService.markPaymentFailed(&dbTransaction, "some routing error")

	assert.Error(t, err)
	assert.False(t, markedFailed)

	var reloadedTransaction db.Transaction
	require.NoError(t, svc.DB.First(&reloadedTransaction, dbTransaction.ID).Error)
	assert.Equal(t, constants.TRANSACTION_STATE_SETTLED, reloadedTransaction.State)
	assert.Zero(t, len(mockEventConsumer.GetConsumedEvents()))
}

func TestSendPaymentSync_FailedRemovesFeeReserve(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	svc.LNClient.(*tests.MockLn).PayInvoiceErrors = append(svc.LNClient.(*tests.MockLn).PayInvoiceErrors, errors.New("Some error"))
	svc.LNClient.(*tests.MockLn).PayInvoiceResponses = append(svc.LNClient.(*tests.MockLn).PayInvoiceResponses, nil)

	mockEventConsumer := tests.NewMockEventConsumer()
	svc.EventPublisher.RegisterSubscriber(mockEventConsumer)

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	transaction, err := transactionsService.SendPaymentSync(tests.MockLNClientTransaction.Invoice, nil, nil, svc.LNClient, nil, nil)

	assert.Error(t, err)
	assert.Nil(t, transaction)

	transactionType := constants.TRANSACTION_TYPE_OUTGOING
	transaction, err = transactionsService.LookupTransaction(context.TODO(), tests.MockLNClientTransaction.PaymentHash, &transactionType, svc.LNClient, nil)
	assert.NoError(t, err)

	assert.Equal(t, uint64(123000), transaction.AmountMsat)
	assert.Equal(t, constants.TRANSACTION_STATE_FAILED, transaction.State)
	assert.Zero(t, transaction.FeeReserveMsat)
	assert.Nil(t, transaction.Preimage)

	consumedEvents := mockEventConsumer.WaitForConsumedEvents(1)
	assert.Equal(t, 1, len(consumedEvents))
	assert.Equal(t, "nwc_payment_failed", consumedEvents[0].Event)
}

func TestSendPaymentSync_PendingHasFeeReserve(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	// fake a delay to ensure the payment is still pending
	delay := 10 * time.Second
	svc.LNClient.(*tests.MockLn).PaymentDelay = &delay

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	go func() {
		transactionsService.SendPaymentSync(tests.MockLNClientTransaction.Invoice, nil, nil, svc.LNClient, nil, nil)
	}()
	// ensure the goroutine above runs first
	time.Sleep(10 * time.Millisecond)

	transactionType := constants.TRANSACTION_TYPE_OUTGOING
	transaction, err := transactionsService.LookupTransaction(context.TODO(), tests.MockLNClientTransaction.PaymentHash, &transactionType, svc.LNClient, nil)
	assert.NoError(t, err)

	assert.Equal(t, uint64(123000), transaction.AmountMsat)
	assert.Equal(t, constants.TRANSACTION_STATE_PENDING, transaction.State)
	assert.Equal(t, uint64(10000), transaction.FeeReserveMsat)
	assert.Nil(t, transaction.Preimage)
}

func TestConsumeEvent_FailedMarkedAsSuccessful(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)

	svc.LNClient.(*tests.MockLn).PayInvoiceErrors = append(svc.LNClient.(*tests.MockLn).PayInvoiceErrors, errors.New("some error"))
	svc.LNClient.(*tests.MockLn).PayInvoiceResponses = append(svc.LNClient.(*tests.MockLn).PayInvoiceResponses, nil)

	transaction, err := transactionsService.SendPaymentSync(tests.MockLNClientTransaction.Invoice, nil, nil, svc.LNClient, nil, nil)

	assert.Error(t, err)
	assert.Nil(t, transaction)

	var transactions []db.Transaction
	result := svc.DB.Find(&transactions, &db.Transaction{
		Type:        constants.TRANSACTION_TYPE_OUTGOING,
		PaymentHash: tests.MockLNClientTransaction.PaymentHash,
	})
	assert.NoError(t, result.Error)
	assert.Equal(t, 1, len(transactions))

	transaction = &transactions[0]
	assert.Equal(t, constants.TRANSACTION_STATE_FAILED, transaction.State)

	// Now that we have a failed transaction, we submit a "nwc_lnclient_payment_sent" event.
	// This should be marked as successful as long as there are no pending payments for the
	// same payment hash

	transactionsService.ConsumeEvent(context.TODO(), &events.Event{
		Event: "nwc_lnclient_payment_sent",
		Properties: &lnclient.Transaction{
			Type:            tests.MockLNClientTransaction.Type,
			Invoice:         tests.MockLNClientTransaction.Invoice,
			Description:     tests.MockLNClientTransaction.Description,
			DescriptionHash: tests.MockLNClientTransaction.DescriptionHash,
			Preimage:        tests.MockLNClientTransaction.Preimage,
			PaymentHash:     tests.MockLNClientTransaction.PaymentHash,
			AmountMsat:      tests.MockLNClientTransaction.AmountMsat,
			FeesPaidMsat:    tests.MockLNClientTransaction.FeesPaidMsat,
		},
	}, nil)

	// Re-read transactions and ensure that the single returned transaction
	// is now settled.
	result = svc.DB.Find(&transactions, &db.Transaction{
		Type:        constants.TRANSACTION_TYPE_OUTGOING,
		PaymentHash: tests.MockLNClientTransaction.PaymentHash,
	})
	assert.NoError(t, result.Error)
	assert.Equal(t, 1, len(transactions))

	transaction = &transactions[0]
	assert.Equal(t, constants.TRANSACTION_STATE_SETTLED, transaction.State)
}
