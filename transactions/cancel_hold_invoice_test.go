package transactions

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/getAlby/hub/constants"
	"github.com/getAlby/hub/db"
	"github.com/getAlby/hub/tests"
)

func TestCancelHoldInvoice_EmptyPaymentHash(t *testing.T) {
	ctx := context.TODO()

	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	app, _, err := tests.CreateApp(svc)
	require.NoError(t, err)

	holdInvoice := &db.Transaction{
		AppId:       &app.ID,
		PaymentHash: tests.MockLNClientHoldTransaction.PaymentHash,
		Type:        constants.TRANSACTION_TYPE_INCOMING,
		State:       constants.TRANSACTION_STATE_ACCEPTED,
		AmountMsat:  1000,
	}
	err = svc.DB.Create(holdInvoice).Error
	require.NoError(t, err)

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	err = transactionsService.CancelHoldInvoice(ctx, "", svc.LNClient, app.ID)
	require.Error(t, err)

	var transaction db.Transaction
	err = svc.DB.First(&transaction, holdInvoice.ID).Error
	require.NoError(t, err)
	assert.Equal(t, constants.TRANSACTION_STATE_ACCEPTED, transaction.State)
}

func TestHoldInvoice_UppercasePaymentHash(t *testing.T) {
	ctx := context.TODO()

	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	app, _, err := tests.CreateApp(svc)
	require.NoError(t, err)

	holdInvoice := &db.Transaction{
		AppId:       &app.ID,
		PaymentHash: tests.MockLNClientHoldTransaction.PaymentHash,
		Type:        constants.TRANSACTION_TYPE_INCOMING,
		State:       constants.TRANSACTION_STATE_ACCEPTED,
		AmountMsat:  1000,
	}
	err = svc.DB.Create(holdInvoice).Error
	require.NoError(t, err)

	uppercasePaymentHash := strings.ToUpper(holdInvoice.PaymentHash)
	require.NotEqual(t, holdInvoice.PaymentHash, uppercasePaymentHash)
	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)

	transaction, err := transactionsService.LookupTransaction(ctx, uppercasePaymentHash, nil, svc.LNClient, &app.ID)
	assert.NoError(t, err)
	if assert.NotNil(t, transaction) {
		assert.Equal(t, holdInvoice.ID, transaction.ID)
	}

	err = transactionsService.CancelHoldInvoice(ctx, uppercasePaymentHash, svc.LNClient, app.ID)
	require.NoError(t, err)

	var canceledTransaction db.Transaction
	err = svc.DB.First(&canceledTransaction, holdInvoice.ID).Error
	require.NoError(t, err)
	assert.Equal(t, constants.TRANSACTION_STATE_FAILED, canceledTransaction.State)
}

func TestSettleHoldInvoice_UppercasePreimage(t *testing.T) {
	ctx := context.TODO()

	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	app, _, err := tests.CreateApp(svc)
	require.NoError(t, err)

	holdInvoice := &db.Transaction{
		AppId:       &app.ID,
		PaymentHash: tests.MockLNClientHoldTransaction.PaymentHash,
		Type:        constants.TRANSACTION_TYPE_INCOMING,
		State:       constants.TRANSACTION_STATE_ACCEPTED,
		AmountMsat:  1000,
	}
	err = svc.DB.Create(holdInvoice).Error
	require.NoError(t, err)

	preimage := tests.MockLNClientHoldTransaction.Preimage
	uppercasePreimage := strings.ToUpper(preimage)
	require.NotEqual(t, preimage, uppercasePreimage)
	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)

	settledTransaction, err := transactionsService.SettleHoldInvoice(ctx, uppercasePreimage, svc.LNClient, app.ID)
	require.NoError(t, err)
	require.NotNil(t, settledTransaction)
	assert.Equal(t, constants.TRANSACTION_STATE_SETTLED, settledTransaction.State)
	require.NotNil(t, settledTransaction.Preimage)
	assert.Equal(t, preimage, *settledTransaction.Preimage)
}
