package transactions

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/getAlby/hub/constants"
	"github.com/getAlby/hub/db"
	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/tests"
)

func TestSendPaymentSync_Bolt12Offer(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	mockLn := svc.LNClient.(*tests.MockLn)
	mockLn.SupportsBolt12 = true
	amountMsat := uint64(123_000)
	mockLn.MockOfferInfo = &lnclient.OfferInfo{
		AmountMsat:  &amountMsat,
		Description: "test offer",
	}
	paymentHash := strings.Repeat("ab", 32)
	mockLn.PayOfferResponses = []*lnclient.PayOfferResponse{
		{
			Preimage:    "123preimage",
			PaymentHash: paymentHash,
			FeeMsat:     1_000,
		},
	}

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	transaction, err := transactionsService.SendPaymentSync("lno1mockoffer", nil, nil, svc.LNClient, nil, nil)

	require.NoError(t, err)
	assert.Equal(t, constants.TRANSACTION_TYPE_OUTGOING, transaction.Type)
	assert.Equal(t, constants.TRANSACTION_STATE_SETTLED, transaction.State)
	assert.Equal(t, amountMsat, transaction.AmountMsat)
	assert.Equal(t, uint64(1_000), transaction.FeeMsat)
	require.NotNil(t, transaction.Preimage)
	assert.Equal(t, "123preimage", *transaction.Preimage)
	assert.Equal(t, paymentHash, transaction.PaymentHash)

	var stored db.Transaction
	require.NoError(t, svc.DB.First(&stored, transaction.ID).Error)
	assert.Equal(t, constants.TRANSACTION_STATE_SETTLED, stored.State)
	assert.Equal(t, paymentHash, stored.PaymentHash)
}

func TestSendPaymentSync_Bolt12OfferPendingPersistsHash(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	mockLn := svc.LNClient.(*tests.MockLn)
	mockLn.SupportsBolt12 = true
	amountMsat := uint64(123_000)
	mockLn.MockOfferInfo = &lnclient.OfferInfo{
		AmountMsat:  &amountMsat,
		Description: "pending offer",
	}
	paymentHash := strings.Repeat("cd", 32)
	mockLn.PayOfferResponses = []*lnclient.PayOfferResponse{
		{PaymentHash: paymentHash},
	}
	mockLn.PayOfferErrors = []error{lnclient.ErrPaymentPending}

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	transaction, err := transactionsService.SendPaymentSync("lno1pendingoffer", nil, nil, svc.LNClient, nil, nil)

	assert.ErrorIs(t, err, lnclient.ErrPaymentPending)
	assert.Nil(t, transaction)

	var stored db.Transaction
	require.NoError(t, svc.DB.First(&stored).Error)
	assert.Equal(t, constants.TRANSACTION_STATE_PENDING, stored.State)
	assert.Equal(t, paymentHash, stored.PaymentHash)
}
