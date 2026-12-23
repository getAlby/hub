package controllers

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/getAlby/go-nostr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/getAlby/hub/config"
	"github.com/getAlby/hub/constants"
	"github.com/getAlby/hub/db"
	"github.com/getAlby/hub/nip47/models"
	"github.com/getAlby/hub/tests"
)

var nip47LookupInvoiceJson = `
{
	"method": "lookup_invoice",
	"params": {
		"payment_hash": "` + tests.MockLNClientTransaction.PaymentHash + `"
	}
}
`

func TestHandleLookupInvoiceEvent(t *testing.T) {
	ctx := context.TODO()
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	nip47Request := &models.Request{}
	err = json.Unmarshal([]byte(nip47LookupInvoiceJson), nip47Request)
	assert.NoError(t, err)

	app, _, err := tests.CreateApp(svc)
	assert.NoError(t, err)

	dbRequestEvent := &db.RequestEvent{
		AppId: &app.ID,
	}
	err = svc.DB.Create(&dbRequestEvent).Error
	assert.NoError(t, err)

	settledAt := time.Unix(*tests.MockLNClientTransaction.SettledAt, 0)
	err = svc.DB.Create(&db.Transaction{
		Type:            tests.MockLNClientTransaction.Type,
		PaymentRequest:  tests.MockLNClientTransaction.Invoice,
		Description:     tests.MockLNClientTransaction.Description,
		DescriptionHash: tests.MockLNClientTransaction.DescriptionHash,
		Preimage:        &tests.MockLNClientTransaction.Preimage,
		PaymentHash:     tests.MockLNClientTransaction.PaymentHash,
		AmountMsat:      uint64(tests.MockLNClientTransaction.AmountMsat),
		FeeMsat:         uint64(tests.MockLNClientTransaction.FeesPaidMsat),
		SettledAt:       &settledAt,
		AppId:           &app.ID,
	}).Error
	assert.NoError(t, err)

	var publishedResponse *models.Response

	publishResponse := func(response *models.Response, tags nostr.Tags) {
		publishedResponse = response
	}

	NewTestNip47Controller(svc).
		HandleLookupInvoiceEvent(ctx, nip47Request, dbRequestEvent.ID, *dbRequestEvent.AppId, publishResponse)

	assert.Nil(t, publishedResponse.Error)
	transaction := publishedResponse.Result.(*lookupInvoiceResponse)
	assert.Equal(t, tests.MockLNClientTransaction.Type, transaction.Type)
	assert.Equal(t, tests.MockLNClientTransaction.Invoice, transaction.Invoice)
	assert.Equal(t, tests.MockLNClientTransaction.Description, transaction.Description)
	assert.Equal(t, tests.MockLNClientTransaction.DescriptionHash, transaction.DescriptionHash)
	assert.Equal(t, tests.MockLNClientTransaction.Preimage, transaction.Preimage)
	assert.Equal(t, tests.MockLNClientTransaction.PaymentHash, transaction.PaymentHash)
	assert.Equal(t, tests.MockLNClientTransaction.AmountMsat, transaction.Amount)
	assert.Equal(t, tests.MockLNClientTransaction.FeesPaidMsat, transaction.FeesPaid)
	assert.Equal(t, tests.MockLNClientTransaction.SettledAt, transaction.SettledAt)
}

func TestLookupInvoiceTypeFilterForSelfPayment(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	app, _, err := tests.CreateApp(svc)
	require.NoError(t, err)
	paymentHash := tests.MockLNClientTransaction.PaymentHash
	preimage := tests.MockLNClientTransaction.Preimage
	now := time.Now()
	settledAt := now.Add(-3 * time.Minute)
	records := []db.Transaction{
		{
			Type: constants.TRANSACTION_TYPE_INCOMING, State: constants.TRANSACTION_STATE_SETTLED,
			CreatedAt: now.Add(-4 * time.Minute), SettledAt: &settledAt, Preimage: &preimage,
			Description: "incoming invoice",
		},
		{
			Type: constants.TRANSACTION_TYPE_OUTGOING, State: constants.TRANSACTION_STATE_PENDING,
			CreatedAt: now.Add(-2 * time.Minute), Description: "pending outgoing attempt",
		},
		{
			Type: constants.TRANSACTION_TYPE_OUTGOING, State: constants.TRANSACTION_STATE_FAILED,
			CreatedAt: now.Add(-time.Minute), Description: "newer failed outgoing attempt",
		},
	}
	for i := range records {
		records[i].PaymentHash = paymentHash
		records[i].AppId = &app.ID
	}
	require.NoError(t, svc.DB.Create(&records).Error)

	controller := NewTestNip47Controller(svc)
	lookup := func(t *testing.T, appID uint, typeParam string) *models.Response {
		t.Helper()
		request := &models.Request{
			Method: models.LOOKUP_INVOICE_METHOD,
			Params: json.RawMessage(fmt.Sprintf(`{"payment_hash":%q%s}`, paymentHash, typeParam)),
		}
		var response *models.Response
		controller.HandleLookupInvoiceEvent(t.Context(), request, 0, appID, func(r *models.Response, _ nostr.Tags) {
			response = r
		})
		require.NotNil(t, response)
		return response
	}
	assertLookup := func(t *testing.T, appID uint, typeParam, description string) {
		t.Helper()
		response := lookup(t, appID, typeParam)
		require.Nil(t, response.Error)
		transaction, ok := response.Result.(*lookupInvoiceResponse)
		require.True(t, ok)
		assert.Equal(t, description, transaction.Description)
	}

	t.Run("missing type preserves settled-first lookup", func(t *testing.T) {
		assertLookup(t, app.ID, "", "incoming invoice")
	})
	t.Run("outgoing selects pending before a newer failure", func(t *testing.T) {
		assertLookup(t, app.ID, `,"type":"outgoing"`, "pending outgoing attempt")
	})
	for _, invalidType := range []string{`"both"`, `""`, `null`, `1`} {
		t.Run("invalid type "+invalidType, func(t *testing.T) {
			response := lookup(t, app.ID, `,"type":`+invalidType)
			require.NotNil(t, response.Error)
			assert.Equal(t, constants.ERROR_BAD_REQUEST, response.Error.Code)
		})
	}

	newerSettlement := now.Add(-30 * time.Second)
	require.NoError(t, svc.DB.Create(&db.Transaction{
		Type: constants.TRANSACTION_TYPE_OUTGOING, State: constants.TRANSACTION_STATE_SETTLED,
		PaymentHash: paymentHash, AppId: &app.ID, CreatedAt: now.Add(-5 * time.Minute),
		SettledAt: &newerSettlement, Preimage: &preimage, Description: "settled outgoing attempt",
	}).Error)
	t.Run("outgoing selects settled before pending", func(t *testing.T) {
		assertLookup(t, app.ID, `,"type":"outgoing"`, "settled outgoing attempt")
	})
	t.Run("incoming ignores the later outgoing settlement", func(t *testing.T) {
		assertLookup(t, app.ID, `,"type":"incoming"`, "incoming invoice")
	})
	t.Run("missing type still returns the latest settlement", func(t *testing.T) {
		assertLookup(t, app.ID, "", "settled outgoing attempt")
	})
	t.Run("an isolated app only sees its matching attempts", func(t *testing.T) {
		require.NoError(t, svc.Cfg.SetUpdate("LNBackendType", config.LDKBackendType, ""))
		isolatedApp, _, err := svc.AppsService.CreateApp("isolated", "", 0, "monthly", nil, []string{constants.LOOKUP_INVOICE_SCOPE}, true, nil)
		require.NoError(t, err)
		require.NoError(t, svc.DB.Create(&db.Transaction{
			AppId:       &isolatedApp.ID,
			PaymentHash: paymentHash,
			Type:        constants.TRANSACTION_TYPE_OUTGOING,
			State:       constants.TRANSACTION_STATE_FAILED,
			Description: "isolated failed attempt",
		}).Error)

		assertLookup(t, isolatedApp.ID, `,"type":"outgoing"`, "isolated failed attempt")
		response := lookup(t, isolatedApp.ID, `,"type":"incoming"`)
		require.NotNil(t, response.Error)
		assert.Equal(t, constants.ERROR_NOT_FOUND, response.Error.Code)
	})
}
