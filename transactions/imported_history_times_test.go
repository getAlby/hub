package transactions

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/getAlby/hub/constants"
	"github.com/getAlby/hub/db"
	"github.com/getAlby/hub/events"
	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/tests"
)

func nodeTime(t time.Time) int64 { return t.Unix() }

func TestImportedHistory_NewTransactionsUseNodeTimes(t *testing.T) {
	ctx := context.TODO()
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()
	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)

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

func TestImportedHistory_CorrectsAlreadyImportedTransactions(t *testing.T) {
	ctx := context.TODO()
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()
	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)

	created := time.Now().Add(-6 * 24 * time.Hour).Truncate(time.Second)
	settled := created.Add(3 * time.Second)
	settledUnix := nodeTime(settled)
	importedAt := time.Now().Add(-time.Hour)

	// rows imported earlier with the restore time
	for _, row := range []db.Transaction{
		{Type: constants.TRANSACTION_TYPE_OUTGOING, PaymentHash: "dd04", PaymentRequest: "lnbc1imported"},
		{Type: constants.TRANSACTION_TYPE_INCOMING, PaymentHash: "ee05", PaymentRequest: "lnbc1importedin"},
	} {
		preimage := "preimage"
		row.State = constants.TRANSACTION_STATE_SETTLED
		row.Preimage = &preimage
		row.CreatedAt = importedAt
		row.SettledAt = &importedAt
		require.NoError(t, svc.DB.Create(&row).Error)
	}

	transactionsService.ConsumeEvent(ctx, &events.Event{
		Event: "nwc_lnclient_payment_sent",
		Properties: &lnclient.Transaction{
			Invoice: "lnbc1imported", PaymentHash: "dd04", Preimage: "preimage", AmountMsat: 10000,
			CreatedAt: nodeTime(created), SettledAt: &settledUnix,
		},
	}, map[string]interface{}{})
	transactionsService.ConsumeEvent(ctx, &events.Event{
		Event: "nwc_lnclient_payment_received",
		Properties: &lnclient.Transaction{
			Invoice: "lnbc1importedin", PaymentHash: "ee05", Preimage: "preimage", AmountMsat: 10000,
			CreatedAt: nodeTime(created), SettledAt: &settledUnix,
		},
	}, map[string]interface{}{})

	for _, hash := range []string{"dd04", "ee05"} {
		var stored []db.Transaction
		require.NoError(t, svc.DB.Find(&stored, &db.Transaction{PaymentHash: hash}).Error)
		require.Len(t, stored, 1, "no duplicate row for %s", hash)
		assert.True(t, stored[0].CreatedAt.Equal(created), "%s: created_at %s, want %s", hash, stored[0].CreatedAt, created)
		require.NotNil(t, stored[0].SettledAt)
		assert.True(t, stored[0].SettledAt.Equal(settled), "%s: settled_at %s, want %s", hash, stored[0].SettledAt, settled)
	}
}

func TestImportedHistory_KeepsTimesOfTransactionsRecordedByThisHub(t *testing.T) {
	ctx := context.TODO()
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()
	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)

	// the hub created this row before the node started the payment
	hubCreated := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	hubSettled := hubCreated.Add(4 * time.Second)
	nodeCreated := hubCreated.Add(2 * time.Second)
	nodeSettled := hubCreated.Add(3 * time.Second)
	nodeSettledUnix := nodeTime(nodeSettled)
	preimage := "preimage"
	row := db.Transaction{
		Type: constants.TRANSACTION_TYPE_OUTGOING, State: constants.TRANSACTION_STATE_SETTLED,
		PaymentHash: "ff06", PaymentRequest: "lnbc1own", Preimage: &preimage,
		CreatedAt: hubCreated, SettledAt: &hubSettled,
	}
	require.NoError(t, svc.DB.Create(&row).Error)

	transactionsService.ConsumeEvent(ctx, &events.Event{
		Event: "nwc_lnclient_payment_sent",
		Properties: &lnclient.Transaction{
			Invoice: "lnbc1own", PaymentHash: "ff06", Preimage: "preimage", AmountMsat: 10000,
			CreatedAt: nodeTime(nodeCreated), SettledAt: &nodeSettledUnix,
		},
	}, map[string]interface{}{})

	var stored db.Transaction
	require.NoError(t, svc.DB.First(&stored, &db.Transaction{PaymentHash: "ff06"}).Error)
	assert.True(t, stored.CreatedAt.Equal(hubCreated), "created_at %s, want %s", stored.CreatedAt, hubCreated)
	require.NotNil(t, stored.SettledAt)
	assert.True(t, stored.SettledAt.Equal(hubSettled), "settled_at %s, want %s", stored.SettledAt, hubSettled)
}
