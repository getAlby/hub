package transactions

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/getAlby/hub/config"
	"github.com/getAlby/hub/constants"
	"github.com/getAlby/hub/db"
	"github.com/getAlby/hub/events"
	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/tests"
)

func nodeTime(t time.Time) int64 { return t.Unix() }

// useBackend stores the configured LN backend type, as setup does.
func useBackend(t *testing.T, svc *tests.TestService, backendType string) {
	require.NoError(t, svc.Cfg.SetUpdate("LNBackendType", backendType, ""))
}

func TestImportedHistory_NewTransactionsUseNodeTimes(t *testing.T) {
	ctx := context.TODO()
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()
	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	useBackend(t, svc, config.GreenlightBackendType)

	created := time.Now().Add(-10 * 24 * time.Hour).Truncate(time.Second)
	settled := created.Add(5 * time.Second)
	settledUnix := nodeTime(settled)

	for _, tc := range []struct {
		event   string
		type_   string
		hash    string
		invoice string
	}{
		{"nwc_lnclient_payment_sent", constants.TRANSACTION_TYPE_OUTGOING, "aa01", "lnbc1oldsent"},
		{"nwc_lnclient_payment_received", constants.TRANSACTION_TYPE_INCOMING, "bb02", "lnbc1oldreceived"},
	} {
		transactionsService.ConsumeEvent(ctx, &events.Event{
			Event: tc.event,
			Properties: &lnclient.Transaction{
				Invoice:     tc.invoice,
				PaymentHash: tc.hash,
				Preimage:    "preimage",
				AmountMsat:  10000,
				CreatedAt:   nodeTime(created),
				SettledAt:   &settledUnix,
			},
		}, map[string]interface{}{})

		var stored db.Transaction
		require.NoError(t, svc.DB.First(&stored, &db.Transaction{PaymentHash: tc.hash}).Error)
		assert.Equal(t, tc.type_, stored.Type)
		assert.Equal(t, constants.TRANSACTION_STATE_SETTLED, stored.State)
		assert.True(t, stored.CreatedAt.Equal(created), "%s: created_at %s, want %s", tc.event, stored.CreatedAt, created)
		require.NotNil(t, stored.SettledAt)
		assert.True(t, stored.SettledAt.Equal(settled), "%s: settled_at %s, want %s", tc.event, stored.SettledAt, settled)
	}
}

func TestImportedHistory_WithoutNodeTimesUsesCurrentTime(t *testing.T) {
	ctx := context.TODO()
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()
	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	useBackend(t, svc, config.GreenlightBackendType)

	before := time.Now().Add(-time.Second)
	transactionsService.ConsumeEvent(ctx, &events.Event{
		Event: "nwc_lnclient_payment_sent",
		Properties: &lnclient.Transaction{
			PaymentHash: "cc03",
			Preimage:    "preimage",
			AmountMsat:  10000,
		},
	}, map[string]interface{}{})

	var stored db.Transaction
	require.NoError(t, svc.DB.First(&stored, &db.Transaction{PaymentHash: "cc03"}).Error)
	assert.True(t, stored.CreatedAt.After(before))
	require.NotNil(t, stored.SettledAt)
	assert.True(t, stored.SettledAt.After(before))
}

func TestImportedHistory_NewTransactionsUseNodeTimeAsUpdatedAt(t *testing.T) {
	ctx := context.TODO()
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()
	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	useBackend(t, svc, config.GreenlightBackendType)

	created := time.Now().Add(-10 * 24 * time.Hour).Truncate(time.Second)
	settled := created.Add(5 * time.Second)
	settledUnix := nodeTime(settled)

	for _, tc := range []struct {
		event string
		hash  string
	}{
		{"nwc_lnclient_payment_sent", "1a01"},
		{"nwc_lnclient_payment_received", "1b02"},
	} {
		transactionsService.ConsumeEvent(ctx, &events.Event{
			Event: tc.event,
			Properties: &lnclient.Transaction{
				Invoice: "lnbc1" + tc.hash, PaymentHash: tc.hash, Preimage: "preimage", AmountMsat: 10000,
				CreatedAt: nodeTime(created), SettledAt: &settledUnix,
			},
		}, map[string]interface{}{})

		var stored db.Transaction
		require.NoError(t, svc.DB.First(&stored, &db.Transaction{PaymentHash: tc.hash}).Error)
		assert.True(t, stored.UpdatedAt.Equal(settled), "%s: updated_at %s, want node settled time %s", tc.event, stored.UpdatedAt, settled)
	}
}

func TestImportedHistory_WithoutNodeTimesUpdatedAtIsCurrentTime(t *testing.T) {
	ctx := context.TODO()
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()
	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	useBackend(t, svc, config.GreenlightBackendType)

	before := time.Now().Add(-time.Second)
	transactionsService.ConsumeEvent(ctx, &events.Event{
		Event: "nwc_lnclient_payment_sent",
		Properties: &lnclient.Transaction{
			PaymentHash: "1c03", Preimage: "preimage", AmountMsat: 10000,
		},
	}, map[string]interface{}{})

	var stored db.Transaction
	require.NoError(t, svc.DB.First(&stored, &db.Transaction{PaymentHash: "1c03"}).Error)
	assert.True(t, stored.UpdatedAt.After(before), "updated_at %s, want current time", stored.UpdatedAt)
}

// Rows imported by an earlier version already have the node's created_at and
// settled_at, but their updated_at is still the import time.
func TestImportedHistory_OtherBackendsImportNewTransactionsWithCurrentTime(t *testing.T) {
	ctx := context.TODO()
	for _, backendType := range []string{config.LDKBackendType, config.LNDBackendType, ""} {
		svc, err := tests.CreateTestService(t)
		require.NoError(t, err)
		defer svc.Remove()
		useBackend(t, svc, backendType)
		transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)

		created := time.Now().Add(-10 * 24 * time.Hour).Truncate(time.Second)
		settled := created.Add(5 * time.Second)
		settledUnix := nodeTime(settled)

		before := time.Now().Add(-time.Second)
		for _, ev := range []struct {
			event string
			hash  string
		}{
			{"nwc_lnclient_payment_sent", "3a10"},
			{"nwc_lnclient_payment_received", "3b11"},
		} {
			transactionsService.ConsumeEvent(ctx, &events.Event{
				Event: ev.event,
				Properties: &lnclient.Transaction{
					Invoice: "lnbc1other" + ev.hash, PaymentHash: ev.hash, Preimage: "preimage", AmountMsat: 10000,
					CreatedAt: nodeTime(created), SettledAt: &settledUnix,
				},
			}, map[string]interface{}{})

			var stored db.Transaction
			require.NoError(t, svc.DB.First(&stored, &db.Transaction{PaymentHash: ev.hash}).Error)
			assert.True(t, stored.CreatedAt.After(before), "%q %s: created_at %s, want current time", backendType, ev.event, stored.CreatedAt)
			require.NotNil(t, stored.SettledAt)
			assert.True(t, stored.SettledAt.After(before), "%q %s: settled_at %s, want current time", backendType, ev.event, stored.SettledAt)
			assert.True(t, stored.UpdatedAt.After(before), "%q %s: updated_at %s, want current time", backendType, ev.event, stored.UpdatedAt)
		}
	}
}

// Other backends keep the upstream behaviour: existing settled rows are never
// re-dated, even when they look like they were imported later than the node's
// own times.