package transactions

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/getAlby/hub/constants"
	"github.com/getAlby/hub/db"
	"github.com/getAlby/hub/events"
	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/tests"
)

func TestReceiveKeysend_ValidBoostagram(t *testing.T) {
	ctx := context.TODO()

	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)

	tlv := []lnclient.TLVRecord{
		{
			Type:  7629169,
			Value: hex.EncodeToString([]byte("{\"app_name\": \"Castamatic\"}")),
		},
	}
	tx := lnclient.Transaction{
		Type:         "incoming",
		Description:  "mock invoice 1",
		Preimage:     "9f59b18f80a77c2930deb8be5ff1143eacdd1891c63c23d61bc9f99c64e57325",
		PaymentHash:  "ae4277b7be3ca1420cafd24c143866190f52b996856b0e4164763f936e61ea1b",
		AmountMsat:   1000,
		FeesPaidMsat: 50,
		SettledAt:    &tests.MockTimeUnix,
		Metadata: map[string]interface{}{
			"tlv_records": tlv,
		},
	}

	event := events.Event{
		Event:      "nwc_lnclient_payment_received",
		Properties: &tx,
	}
	transactionsService.ConsumeEvent(ctx, &event, map[string]interface{}{})

	transaction, err := transactionsService.LookupTransaction(ctx, tx.PaymentHash, nil, svc.LNClient, nil)
	require.NoError(t, err)
	var txBoostagram Boostagram
	err = json.Unmarshal(transaction.Boostagram, &txBoostagram)
	require.NoError(t, err)
	assert.Equal(t, "Castamatic", txBoostagram.AppName)
}
func TestReceiveKeysend_InvalidBoostagram(t *testing.T) {
	ctx := context.TODO()

	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)

	tlv := []lnclient.TLVRecord{
		{
			Type:  7629169,
			Value: hex.EncodeToString([]byte("asdf")),
		},
	}
	tx := lnclient.Transaction{
		Type:         "incoming",
		Description:  "mock invoice 1",
		Preimage:     "9f59b18f80a77c2930deb8be5ff1143eacdd1891c63c23d61bc9f99c64e57325",
		PaymentHash:  "ae4277b7be3ca1420cafd24c143866190f52b996856b0e4164763f936e61ea1b",
		AmountMsat:   1000,
		FeesPaidMsat: 50,
		SettledAt:    &tests.MockTimeUnix,
		Metadata: map[string]interface{}{
			"tlv_records": tlv,
		},
	}

	event := events.Event{
		Event:      "nwc_lnclient_payment_received",
		Properties: &tx,
	}
	transactionsService.ConsumeEvent(ctx, &event, map[string]interface{}{})

	transaction, err := transactionsService.LookupTransaction(ctx, tx.PaymentHash, nil, svc.LNClient, nil)
	require.NoError(t, err)
	assert.Nil(t, transaction.Boostagram)
}

func TestReceiveKeysendWithCustomKey(t *testing.T) {
	ctx := context.TODO()

	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	app, _, err := tests.CreateApp(svc)
	assert.NoError(t, err)

	// just to have another app in this test
	_, _, err = tests.CreateApp(svc)

	assert.NoError(t, err)

	tlv := []lnclient.TLVRecord{
		{
			Type:  696969,
			Value: hex.EncodeToString([]byte(strconv.FormatUint(uint64(app.ID), 10))),
		},
	}
	tx := lnclient.Transaction{
		Type:         "incoming",
		Description:  "mock invoice 1",
		Preimage:     "9f59b18f80a77c2930deb8be5ff1143eacdd1891c63c23d61bc9f99c64e57325",
		PaymentHash:  "ae4277b7be3ca1420cafd24c143866190f52b996856b0e4164763f936e61ea1b",
		AmountMsat:   1000,
		FeesPaidMsat: 50,
		SettledAt:    &tests.MockTimeUnix,
		Metadata: map[string]interface{}{
			"tlv_records": tlv,
		},
	}

	event := events.Event{
		Event:      "nwc_lnclient_payment_received",
		Properties: &tx,
	}
	transactionsService.ConsumeEvent(ctx, &event, map[string]interface{}{})

	transaction, err := transactionsService.LookupTransaction(ctx, tx.PaymentHash, nil, svc.LNClient, nil)
	require.NoError(t, err)
	assert.Equal(t, app.ID, *transaction.AppId)
	assert.Equal(t, uint(1), app.ID)
}

func TestReceiveKeysendWithCustomKeyZero(t *testing.T) {
	ctx := context.TODO()

	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	_, _, err = tests.CreateApp(svc)
	require.NoError(t, err)

	// there is no app with ID 0, so the payment should not be assigned to any app
	tlv := []lnclient.TLVRecord{
		{
			Type:  696969,
			Value: hex.EncodeToString([]byte("0")),
		},
	}
	tx := lnclient.Transaction{
		Type:         "incoming",
		Description:  "mock invoice 1",
		Preimage:     "9f59b18f80a77c2930deb8be5ff1143eacdd1891c63c23d61bc9f99c64e57325",
		PaymentHash:  "ae4277b7be3ca1420cafd24c143866190f52b996856b0e4164763f936e61ea1b",
		AmountMsat:   1000,
		FeesPaidMsat: 50,
		SettledAt:    &tests.MockTimeUnix,
		Metadata: map[string]interface{}{
			"tlv_records": tlv,
		},
	}

	event := events.Event{
		Event:      "nwc_lnclient_payment_received",
		Properties: &tx,
	}
	transactionsService.ConsumeEvent(ctx, &event, map[string]interface{}{})

	transaction, err := transactionsService.LookupTransaction(ctx, tx.PaymentHash, nil, svc.LNClient, nil)
	require.NoError(t, err)
	assert.Nil(t, transaction.AppId)
}

func TestReceiveKeysend(t *testing.T) {
	ctx := context.TODO()

	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	_, _, err = tests.CreateApp(svc)
	assert.NoError(t, err)

	tx := tests.MockLNClientTransaction
	event := events.Event{
		Event:      "nwc_lnclient_payment_received",
		Properties: tx,
	}
	transactionsService.ConsumeEvent(ctx, &event, map[string]interface{}{})

	transaction, err := transactionsService.LookupTransaction(ctx, tx.PaymentHash, nil, svc.LNClient, nil)
	assert.NoError(t, err)
	assert.Nil(t, transaction.AppId)
}

func TestReceiveKeysend_ExistingInvoice(t *testing.T) {
	ctx := context.TODO()

	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	app, _, err := tests.CreateApp(svc)
	require.NoError(t, err)

	preimage := tests.MockLNClientHoldTransaction.Preimage
	paymentHash := tests.MockLNClientHoldTransaction.PaymentHash

	_, err = transactionsService.MakeHoldInvoice(ctx, 1000, "Hold payment test", "", 0, paymentHash, nil, nil, svc.LNClient, &app.ID, nil)
	require.NoError(t, err)

	transactionsService.ConsumeEvent(ctx, &events.Event{
		Event: "nwc_lnclient_payment_received",
		Properties: &lnclient.Transaction{
			Type:        "incoming",
			Preimage:    preimage,
			PaymentHash: paymentHash,
			AmountMsat:  1,
			SettledAt:   &tests.MockTimeUnix,
			IsKeysend:   true,
		},
	}, map[string]interface{}{})

	var incomingTransactions []db.Transaction
	err = svc.DB.Find(&incomingTransactions, &db.Transaction{
		Type:        constants.TRANSACTION_TYPE_INCOMING,
		PaymentHash: paymentHash,
	}).Error
	require.NoError(t, err)
	require.Len(t, incomingTransactions, 1)
	assert.Equal(t, constants.TRANSACTION_STATE_PENDING, incomingTransactions[0].State)
	assert.Nil(t, incomingTransactions[0].SettledAt)
}
