package nip47

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/getAlby/go-nostr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/getAlby/hub/alby"
	"github.com/getAlby/hub/constants"
	"github.com/getAlby/hub/db"
	"github.com/getAlby/hub/nip47/models"
	"github.com/getAlby/hub/tests"
)

func TestHandleResponseRejectsMethodUnsupportedByBackend(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	albyOAuthSvc := alby.NewAlbyOAuthService(svc.DB, svc.Cfg, svc.Keys, svc.EventPublisher)
	nip47svc := NewNip47Service(svc.DB, svc.Cfg, svc.Keys, svc.EventPublisher, albyOAuthSvc)

	reqPrivateKey := nostr.GeneratePrivateKey()
	reqPubkey, err := nostr.GetPublicKey(reqPrivateKey)
	require.NoError(t, err)

	_, nip47Cipher, err := tests.CreateAppWithPrivateKey(svc, reqPrivateKey, constants.ENCRYPTION_TYPE_NIP44_V2)
	require.NoError(t, err)

	// The app has the scope, but the active backend does not support hold invoices.
	app := &db.App{}
	require.NoError(t, svc.DB.Where("app_pubkey = ?", reqPubkey).First(app).Error)
	require.NoError(t, svc.DB.Create(&db.AppPermission{
		AppId: app.ID,
		App:   *app,
		Scope: constants.MAKE_INVOICE_SCOPE,
	}).Error)

	payloadBytes, err := json.Marshal(map[string]interface{}{
		"method": models.MAKE_HOLD_INVOICE_METHOD,
		"params": map[string]interface{}{
			"amount":      1000,
			"description": "unsupported",
		},
	})
	require.NoError(t, err)

	msg, err := nip47Cipher.Encrypt(string(payloadBytes))
	require.NoError(t, err)

	reqEvent := &nostr.Event{
		Kind:      models.REQUEST_KIND,
		PubKey:    reqPubkey,
		CreatedAt: nostr.Now(),
		Tags:      nostr.Tags{[]string{"encryption", constants.ENCRYPTION_TYPE_NIP44_V2}},
		Content:   msg,
	}
	require.NoError(t, reqEvent.Sign(reqPrivateKey))

	pool := tests.NewMockSimplePool()
	nip47svc.HandleEvent(context.Background(), pool, reqEvent, svc.LNClient)

	require.NotEmpty(t, pool.PublishedEvents)
	decrypted, err := nip47Cipher.Decrypt(pool.PublishedEvents[0].Content)
	require.NoError(t, err)

	response := models.Response{}
	require.NoError(t, json.Unmarshal([]byte(decrypted), &response))
	require.NotNil(t, response.Error)
	assert.Equal(t, constants.ERROR_NOT_IMPLEMENTED, response.Error.Code)
	assert.Equal(t, models.MAKE_HOLD_INVOICE_METHOD, response.ResultType)
}
