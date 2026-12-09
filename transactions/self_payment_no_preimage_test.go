package transactions

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/getAlby/hub/constants"
	"github.com/getAlby/hub/db"
	"github.com/getAlby/hub/tests"
)

// B9 (live testnet, Greenlight): a JIT invoice of this hub has no preimage,
// so paying it internally (e.g. topping up an isolated sub-wallet) cannot
// work. It must fail clearly and release the reserved budget, never hang
// pending.
func TestSendPaymentSync_SelfPaymentWithoutPreimageFailsClearly(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()
	svc.LNClient.(*tests.MockLn).Pubkey = "03cbd788f5b22bd56e2714bff756372d2293504c064e03250ed16a4dd80ad70e2c"

	svc.DB.Create(&db.Transaction{
		State:          constants.TRANSACTION_STATE_PENDING,
		Type:           constants.TRANSACTION_TYPE_INCOMING,
		PaymentRequest: tests.MockInvoice,
		PaymentHash:    tests.MockPaymentHash,
		AmountMsat:     123000,
	})

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	_, err = transactionsService.SendPaymentSync(tests.MockInvoice, nil, nil, svc.LNClient, nil, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot be paid internally")

	var outgoing db.Transaction
	require.NoError(t, svc.DB.Where("type = ?", constants.TRANSACTION_TYPE_OUTGOING).First(&outgoing).Error)
	assert.Equal(t, constants.TRANSACTION_STATE_FAILED, outgoing.State)
}
