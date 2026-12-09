package transactions

import (
	"fmt"
	"math"
	"testing"
	"time"

	decodepay "github.com/nbd-wtf/ln-decodepay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/getAlby/hub/constants"
	"github.com/getAlby/hub/db"
	"github.com/getAlby/hub/db/queries"
	"github.com/getAlby/hub/tests"
)

const subSatAmountMsat = uint64(900)

func TestSendPaymentSync_IsolatedApp_SubSatAmount_ReducesBalance(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	app := createSubSatTestApp(t, svc, true, 0)
	fundSubSatTestApp(t, svc, app, 100_000)

	dbRequestEvent := createSubSatTestRequestEvent(t, svc)

	amountMsat := subSatAmountMsat
	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	transaction, err := transactionsService.SendPaymentSync(tests.MockZeroAmountInvoice, &amountMsat, nil, svc.LNClient, &app.ID, &dbRequestEvent.ID)
	require.NoError(t, err)

	// the exact amount is recorded, never rounded down to 0
	assert.Equal(t, subSatAmountMsat, transaction.AmountMsat)
	assert.Equal(t, constants.TRANSACTION_STATE_SETTLED, transaction.State)
	assert.Zero(t, transaction.FeeReserveMsat)

	balanceMsat, err := queries.GetIsolatedBalanceMsat(svc.DB, app.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(100_000-subSatAmountMsat-transaction.FeeMsat), balanceMsat)
	// in whole sats the sub-wallet has at least 1 sat less
	assert.LessOrEqual(t, balanceMsat/1000, int64(99))
}

func TestMockSubSatInvoice(t *testing.T) {
	paymentRequest, err := decodepay.Decodepay(tests.MockSubSatInvoice)
	require.NoError(t, err)

	assert.Equal(t, int64(subSatAmountMsat), paymentRequest.MSatoshi)
	assert.Equal(t, tests.MockSubSatPaymentHash, paymentRequest.PaymentHash)
	// the invoice must stay payable for the lifetime of these tests
	expiresAt := time.Unix(int64(paymentRequest.CreatedAt+paymentRequest.Expiry), 0)
	assert.True(t, expiresAt.After(time.Date(2120, time.January, 1, 0, 0, 0, 0, time.UTC)))
}

func TestSendPaymentSync_IsolatedApp_SubSatInvoice_ReducesBalance(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	app := createSubSatTestApp(t, svc, true, 0)
	fundSubSatTestApp(t, svc, app, 100_000)

	dbRequestEvent := createSubSatTestRequestEvent(t, svc)

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	transaction, err := transactionsService.SendPaymentSync(tests.MockSubSatInvoice, nil, nil, svc.LNClient, &app.ID, &dbRequestEvent.ID)
	require.NoError(t, err)

	// the exact amount is recorded, never rounded down to 0
	assert.Equal(t, subSatAmountMsat, transaction.AmountMsat)
	assert.Equal(t, tests.MockSubSatPaymentHash, transaction.PaymentHash)
	assert.Equal(t, constants.TRANSACTION_STATE_SETTLED, transaction.State)
	assert.Zero(t, transaction.FeeReserveMsat)

	balanceMsat, err := queries.GetIsolatedBalanceMsat(svc.DB, app.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(100_000-subSatAmountMsat-transaction.FeeMsat), balanceMsat)
	// in whole sats the sub-wallet has at least 1 sat less
	assert.LessOrEqual(t, balanceMsat/1000, int64(99))
}

func TestSendPaymentSync_IsolatedApp_SubSatInvoice_BalanceInsufficient(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	app := createSubSatTestApp(t, svc, true, 0)
	// 1 msat short of the 900 msat invoice + 10 sat fee reserve
	fundSubSatTestApp(t, svc, app, 10_899)

	dbRequestEvent := createSubSatTestRequestEvent(t, svc)

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	transaction, err := transactionsService.SendPaymentSync(tests.MockSubSatInvoice, nil, nil, svc.LNClient, &app.ID, &dbRequestEvent.ID)

	assert.ErrorIs(t, err, NewInsufficientBalanceError())
	assert.Nil(t, transaction)
}

func TestSendPaymentSync_App_SubSatInvoice_BudgetExceeded(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	// 10 sats covers the fee reserve but not the extra 900 msat
	app := createSubSatTestApp(t, svc, false, 10)

	dbRequestEvent := createSubSatTestRequestEvent(t, svc)

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	transaction, err := transactionsService.SendPaymentSync(tests.MockSubSatInvoice, nil, nil, svc.LNClient, &app.ID, &dbRequestEvent.ID)

	assert.ErrorIs(t, err, NewQuotaExceededError())
	assert.Nil(t, transaction)
}

func TestSendPaymentSync_App_SubSatInvoice_BudgetNotExceeded(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	// fee reserve (10 sats) + 900 msat fits in 11 sats
	app := createSubSatTestApp(t, svc, false, 11)

	dbRequestEvent := createSubSatTestRequestEvent(t, svc)

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	transaction, err := transactionsService.SendPaymentSync(tests.MockSubSatInvoice, nil, nil, svc.LNClient, &app.ID, &dbRequestEvent.ID)
	require.NoError(t, err)
	assert.Equal(t, subSatAmountMsat, transaction.AmountMsat)

	appPermission := db.AppPermission{}
	err = svc.DB.First(&appPermission, &db.AppPermission{AppId: app.ID, Scope: constants.PAY_INVOICE_SCOPE}).Error
	require.NoError(t, err)
	budgetUsageMsat, err := queries.GetBudgetUsageMsat(svc.DB, &appPermission)
	require.NoError(t, err)
	assert.Equal(t, subSatAmountMsat+transaction.FeeMsat, budgetUsageMsat)
}

func TestSendKeysend_IsolatedApp_SubSatAmount_ReducesBalance(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	app := createSubSatTestApp(t, svc, true, 0)
	fundSubSatTestApp(t, svc, app, 100_000)

	dbRequestEvent := createSubSatTestRequestEvent(t, svc)

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	transaction, err := transactionsService.SendKeysend(subSatAmountMsat, keysendDestination, nil, "", svc.LNClient, &app.ID, &dbRequestEvent.ID)
	require.NoError(t, err)

	assert.Equal(t, subSatAmountMsat, transaction.AmountMsat)
	assert.Equal(t, constants.TRANSACTION_STATE_SETTLED, transaction.State)

	balanceMsat, err := queries.GetIsolatedBalanceMsat(svc.DB, app.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(100_000-subSatAmountMsat-transaction.FeeMsat), balanceMsat)
	assert.LessOrEqual(t, balanceMsat/1000, int64(99))
}

func TestSendKeysend_IsolatedApp_SubSatAmount_RepeatedPaymentsAddUp(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	// setup for self payments, which have no fees or fee reserve
	svc.LNClient.(*tests.MockLn).Pubkey = keysendDestination

	app := createSubSatTestApp(t, svc, true, 0)
	// enough for exactly 3 payments of 900 msat
	fundSubSatTestApp(t, svc, app, 2_700)

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	for range 3 {
		dbRequestEvent := createSubSatTestRequestEvent(t, svc)

		transaction, err := transactionsService.SendKeysend(subSatAmountMsat, keysendDestination, nil, "", svc.LNClient, &app.ID, &dbRequestEvent.ID)
		require.NoError(t, err)
		assert.Equal(t, subSatAmountMsat, transaction.AmountMsat)
	}

	balanceMsat, err := queries.GetIsolatedBalanceMsat(svc.DB, app.ID)
	require.NoError(t, err)
	assert.Zero(t, balanceMsat)

	dbRequestEvent := createSubSatTestRequestEvent(t, svc)

	transaction, err := transactionsService.SendKeysend(subSatAmountMsat, keysendDestination, nil, "", svc.LNClient, &app.ID, &dbRequestEvent.ID)
	assert.ErrorIs(t, err, NewInsufficientBalanceError())
	assert.Nil(t, transaction)
}

func TestSendKeysend_IsolatedApp_SubSatAmount_BalanceInsufficient(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	app := createSubSatTestApp(t, svc, true, 0)
	// 1 msat short of the 900 msat payment + 10 sat fee reserve
	fundSubSatTestApp(t, svc, app, 10_899)

	dbRequestEvent := createSubSatTestRequestEvent(t, svc)

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	transaction, err := transactionsService.SendKeysend(subSatAmountMsat, keysendDestination, nil, "", svc.LNClient, &app.ID, &dbRequestEvent.ID)

	assert.ErrorIs(t, err, NewInsufficientBalanceError())
	assert.Nil(t, transaction)
}

func TestSendKeysend_App_SubSatAmount_BudgetExceeded(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	// 10 sats covers the fee reserve but not the extra 900 msat
	app := createSubSatTestApp(t, svc, false, 10)

	dbRequestEvent := createSubSatTestRequestEvent(t, svc)

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	transaction, err := transactionsService.SendKeysend(subSatAmountMsat, keysendDestination, nil, "", svc.LNClient, &app.ID, &dbRequestEvent.ID)

	assert.ErrorIs(t, err, NewQuotaExceededError())
	assert.Nil(t, transaction)
}

func TestSendKeysend_App_SubSatAmount_BudgetNotExceeded(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	// fee reserve (10 sats) + 900 msat fits in 11 sats
	app := createSubSatTestApp(t, svc, false, 11)

	dbRequestEvent := createSubSatTestRequestEvent(t, svc)

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	transaction, err := transactionsService.SendKeysend(subSatAmountMsat, keysendDestination, nil, "", svc.LNClient, &app.ID, &dbRequestEvent.ID)
	require.NoError(t, err)
	assert.Equal(t, subSatAmountMsat, transaction.AmountMsat)

	appPermission := db.AppPermission{}
	err = svc.DB.First(&appPermission, &db.AppPermission{AppId: app.ID, Scope: constants.PAY_INVOICE_SCOPE}).Error
	require.NoError(t, err)
	budgetUsageMsat, err := queries.GetBudgetUsageMsat(svc.DB, &appPermission)
	require.NoError(t, err)
	assert.Equal(t, subSatAmountMsat+transaction.FeeMsat, budgetUsageMsat)
}

func TestSendKeysend_App_SubSatAmount_RepeatedPaymentsCannotExceedBudget(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	// setup for self payments, which have no fees or fee reserve
	svc.LNClient.(*tests.MockLn).Pubkey = keysendDestination

	app := createSubSatTestApp(t, svc, false, 1)

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)

	dbRequestEvent := createSubSatTestRequestEvent(t, svc)

	// 900 msat fits in the 1 sat budget
	transaction, err := transactionsService.SendKeysend(subSatAmountMsat, keysendDestination, nil, "", svc.LNClient, &app.ID, &dbRequestEvent.ID)
	require.NoError(t, err)
	assert.Equal(t, subSatAmountMsat, transaction.AmountMsat)

	dbRequestEvent = createSubSatTestRequestEvent(t, svc)

	// a second 900 msat payment would use 1800 msat of the 1 sat budget
	transaction, err = transactionsService.SendKeysend(subSatAmountMsat, keysendDestination, nil, "", svc.LNClient, &app.ID, &dbRequestEvent.ID)
	assert.ErrorIs(t, err, NewQuotaExceededError())
	assert.Nil(t, transaction)
}

func TestSendKeysend_AmountTooLarge(t *testing.T) {
	for _, testCase := range []struct {
		name         string
		isolated     bool
		maxAmountSat int
		amountMsat   uint64
	}{
		{"budget app, very large amount", false, 1, math.MaxUint64 - subSatAmountMsat + 1},
		{"isolated app, very large amount", true, 0, math.MaxInt64 + 1},
		{"budget app, just above the limit", false, 1, constants.MAX_PAYMENT_AMOUNT_MSAT + 1},
		{"isolated app, just above the limit", true, 0, constants.MAX_PAYMENT_AMOUNT_MSAT + 1},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			svc, err := tests.CreateTestService(t)
			require.NoError(t, err)
			defer svc.Remove()

			// setup for self payments, which have no fee reserve and never reach the node
			svc.LNClient.(*tests.MockLn).Pubkey = keysendDestination

			app := createSubSatTestApp(t, svc, testCase.isolated, testCase.maxAmountSat)
			if testCase.isolated {
				fundSubSatTestApp(t, svc, app, 100_000)
			}

			transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)

			// use some of the budget / balance first
			dbRequestEvent := createSubSatTestRequestEvent(t, svc)
			_, err = transactionsService.SendKeysend(subSatAmountMsat, keysendDestination, nil, "", svc.LNClient, &app.ID, &dbRequestEvent.ID)
			require.NoError(t, err)

			dbRequestEvent = createSubSatTestRequestEvent(t, svc)
			transaction, err := transactionsService.SendKeysend(testCase.amountMsat, keysendDestination, nil, "", svc.LNClient, &app.ID, &dbRequestEvent.ID)
			assert.ErrorContains(t, err, "the amount is too large")
			assert.Nil(t, transaction)

			// only the first payment was recorded (outgoing + incoming self payment)
			var transactionCount int64
			err = svc.DB.Model(&db.Transaction{}).Where("amount_msat = ?", subSatAmountMsat).Count(&transactionCount).Error
			require.NoError(t, err)
			var totalCount int64
			err = svc.DB.Model(&db.Transaction{}).Count(&totalCount).Error
			require.NoError(t, err)
			expectedCount := int64(2)
			if testCase.isolated {
				expectedCount = 3 // plus the funding transaction
			}
			assert.Equal(t, int64(2), transactionCount)
			assert.Equal(t, expectedCount, totalCount)
		})
	}
}

func TestSendPaymentSync_AmountTooLarge(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	app := createSubSatTestApp(t, svc, false, 1)
	dbRequestEvent := createSubSatTestRequestEvent(t, svc)

	amountMsat := uint64(math.MaxUint64)
	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	transaction, err := transactionsService.SendPaymentSync(tests.MockZeroAmountInvoice, &amountMsat, nil, svc.LNClient, &app.ID, &dbRequestEvent.ID)
	assert.ErrorContains(t, err, "the amount is too large")
	assert.Nil(t, transaction)
}

func createSubSatTestApp(t *testing.T, svc *tests.TestService, isolated bool, maxAmountSat int) *db.App {
	app, _, err := tests.CreateApp(svc)
	require.NoError(t, err)
	app.Isolated = isolated
	err = svc.DB.Save(&app).Error
	require.NoError(t, err)

	appPermission := &db.AppPermission{
		AppId:        app.ID,
		App:          *app,
		Scope:        constants.PAY_INVOICE_SCOPE,
		MaxAmountSat: maxAmountSat,
	}
	err = svc.DB.Create(appPermission).Error
	require.NoError(t, err)

	return app
}

func createSubSatTestRequestEvent(t *testing.T, svc *tests.TestService) *db.RequestEvent {
	var requestEventCount int64
	err := svc.DB.Model(&db.RequestEvent{}).Count(&requestEventCount).Error
	require.NoError(t, err)

	// nostr ids must be unique
	dbRequestEvent := &db.RequestEvent{NostrId: fmt.Sprintf("sub_sat_test_event_%d", requestEventCount)}
	err = svc.DB.Create(dbRequestEvent).Error
	require.NoError(t, err)

	return dbRequestEvent
}

func fundSubSatTestApp(t *testing.T, svc *tests.TestService, app *db.App, amountMsat uint64) {
	err := svc.DB.Create(&db.Transaction{
		AppId:      &app.ID,
		State:      constants.TRANSACTION_STATE_SETTLED,
		Type:       constants.TRANSACTION_TYPE_INCOMING,
		AmountMsat: amountMsat,
	}).Error
	require.NoError(t, err)
}
