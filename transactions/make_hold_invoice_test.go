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

func TestMakeHoldInvoice_ExistingPaymentHash(t *testing.T) {
	ctx := context.TODO()

	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	app, _, err := tests.CreateApp(svc)
	require.NoError(t, err)

	paymentHash := tests.MockLNClientHoldTransaction.PaymentHash
	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)

	holdInvoice, err := transactionsService.MakeHoldInvoice(ctx, 2000, "first", "", 0, paymentHash, nil, nil, svc.LNClient, &app.ID, nil)
	require.NoError(t, err)
	assert.Equal(t, paymentHash, holdInvoice.PaymentHash)

	_, err = transactionsService.MakeHoldInvoice(ctx, 1000, "second", "", 0, paymentHash, nil, nil, svc.LNClient, &app.ID, nil)
	require.Error(t, err)

	_, err = transactionsService.MakeHoldInvoice(ctx, 1000, "third", "", 0, strings.ToUpper(paymentHash), nil, nil, svc.LNClient, &app.ID, nil)
	require.Error(t, err)

	var transactionCount int64
	err = svc.DB.Model(&db.Transaction{}).Where(&db.Transaction{
		Type:        constants.TRANSACTION_TYPE_INCOMING,
		PaymentHash: paymentHash,
	}).Count(&transactionCount).Error
	require.NoError(t, err)
	assert.Equal(t, int64(1), transactionCount)
}
