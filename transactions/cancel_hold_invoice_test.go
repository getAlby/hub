package transactions

import (
	"context"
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
