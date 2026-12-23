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

func TestImportedHistory_CorrectsAlreadyImportedTransactions(t *testing.T) {
	ctx := context.TODO()
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()
	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	useBackend(t, svc, config.GreenlightBackendType)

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
	useBackend(t, svc, config.GreenlightBackendType)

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
func TestImportedHistory_CorrectsUpdatedAtOfAlreadyCorrectedTransactions(t *testing.T) {
	ctx := context.TODO()
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()
	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	useBackend(t, svc, config.GreenlightBackendType)

	created := time.Now().Add(-6 * 24 * time.Hour).Truncate(time.Second)
	settled := created.Add(3 * time.Second)
	settledUnix := nodeTime(settled)
	importedAt := time.Now().Add(-time.Hour)

	preimage := "preimage"
	for _, row := range []db.Transaction{
		{Type: constants.TRANSACTION_TYPE_OUTGOING, PaymentHash: "1d04", PaymentRequest: "lnbc1corrected"},
		// incoming: the node's created_at is the invoice creation, before payment
		{Type: constants.TRANSACTION_TYPE_INCOMING, PaymentHash: "1e05", PaymentRequest: "lnbc1correctedin"},
	} {
		row.State = constants.TRANSACTION_STATE_SETTLED
		row.Preimage = &preimage
		row.CreatedAt = created
		row.SettledAt = &settled
		row.UpdatedAt = importedAt
		require.NoError(t, svc.DB.Create(&row).Error)
		// make sure the fixture really has the import time as updated_at
		require.NoError(t, svc.DB.Model(&db.Transaction{}).Where("payment_hash = ?", row.PaymentHash).UpdateColumn("updated_at", importedAt).Error)
	}

	transactionsService.ConsumeEvent(ctx, &events.Event{
		Event: "nwc_lnclient_payment_sent",
		Properties: &lnclient.Transaction{
			Invoice: "lnbc1corrected", PaymentHash: "1d04", Preimage: "preimage", AmountMsat: 10000,
			CreatedAt: nodeTime(created), SettledAt: &settledUnix,
		},
	}, map[string]interface{}{})
	transactionsService.ConsumeEvent(ctx, &events.Event{
		Event: "nwc_lnclient_payment_received",
		Properties: &lnclient.Transaction{
			Invoice: "lnbc1correctedin", PaymentHash: "1e05", Preimage: "preimage", AmountMsat: 10000,
			CreatedAt: nodeTime(created), SettledAt: &settledUnix,
		},
	}, map[string]interface{}{})

	for _, hash := range []string{"1d04", "1e05"} {
		var stored []db.Transaction
		require.NoError(t, svc.DB.Find(&stored, &db.Transaction{PaymentHash: hash}).Error)
		require.Len(t, stored, 1, "no duplicate row for %s", hash)
		assert.True(t, stored[0].CreatedAt.Equal(created), "%s: created_at %s, want %s", hash, stored[0].CreatedAt, created)
		require.NotNil(t, stored[0].SettledAt)
		assert.True(t, stored[0].SettledAt.Equal(settled), "%s: settled_at %s, want %s", hash, stored[0].SettledAt, settled)
		assert.True(t, stored[0].UpdatedAt.Equal(settled), "%s: updated_at %s, want node settled time %s", hash, stored[0].UpdatedAt, settled)
	}
}

// Rows imported earlier with the restore time in every field get the node's
// updated_at together with the corrected created_at and settled_at.
func TestImportedHistory_CorrectsUpdatedAtOfTransactionsImportedWithRestoreTime(t *testing.T) {
	ctx := context.TODO()
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()
	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	useBackend(t, svc, config.GreenlightBackendType)

	created := time.Now().Add(-6 * 24 * time.Hour).Truncate(time.Second)
	settled := created.Add(3 * time.Second)
	settledUnix := nodeTime(settled)
	importedAt := time.Now().Add(-time.Hour)
	preimage := "preimage"
	row := db.Transaction{
		Type: constants.TRANSACTION_TYPE_OUTGOING, State: constants.TRANSACTION_STATE_SETTLED,
		PaymentHash: "1f06", PaymentRequest: "lnbc1restore", Preimage: &preimage,
		CreatedAt: importedAt, SettledAt: &importedAt,
	}
	require.NoError(t, svc.DB.Create(&row).Error)

	transactionsService.ConsumeEvent(ctx, &events.Event{
		Event: "nwc_lnclient_payment_sent",
		Properties: &lnclient.Transaction{
			Invoice: "lnbc1restore", PaymentHash: "1f06", Preimage: "preimage", AmountMsat: 10000,
			CreatedAt: nodeTime(created), SettledAt: &settledUnix,
		},
	}, map[string]interface{}{})

	var stored db.Transaction
	require.NoError(t, svc.DB.First(&stored, &db.Transaction{PaymentHash: "1f06"}).Error)
	assert.True(t, stored.CreatedAt.Equal(created), "created_at %s, want %s", stored.CreatedAt, created)
	require.NotNil(t, stored.SettledAt)
	assert.True(t, stored.SettledAt.Equal(settled), "settled_at %s, want %s", stored.SettledAt, settled)
	assert.True(t, stored.UpdatedAt.Equal(settled), "updated_at %s, want node settled time %s", stored.UpdatedAt, settled)
}

func TestImportedHistory_KeepsUpdatedAtOfTransactionsRecordedByThisHub(t *testing.T) {
	ctx := context.TODO()
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()
	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	useBackend(t, svc, config.GreenlightBackendType)

	preimage := "preimage"
	now := time.Now()

	// outgoing payment sent by this hub today and settled seconds later
	hubCreated := now.Add(-20 * time.Minute)
	hubSettled := hubCreated.Add(16 * time.Second)
	nodeCreated := hubCreated.Add(time.Second).Truncate(time.Second)
	nodeSettled := hubSettled.Truncate(time.Second)
	nodeSettledUnix := nodeTime(nodeSettled)

	// incoming invoice created by this hub days ago and paid today: the hub
	// settled it when it was paid, so updated_at is the payment time
	invoiceCreated := now.Add(-3 * 24 * time.Hour)
	invoicePaid := now.Add(-10 * time.Minute)
	paidUnix := nodeTime(invoicePaid.Truncate(time.Second))

	// outgoing payment that completed while the hub was offline and was
	// settled by the startup reconciliation, long after the node settled it
	lateCreated := now.Add(-2 * 24 * time.Hour)
	lateNodeSettled := lateCreated.Add(5 * time.Second).Truncate(time.Second)
	lateHubSettled := now.Add(-time.Hour)
	lateNodeSettledUnix := nodeTime(lateNodeSettled)

	rows := []db.Transaction{
		{Type: constants.TRANSACTION_TYPE_OUTGOING, PaymentHash: "2a07", PaymentRequest: "lnbc1live",
			CreatedAt: hubCreated, SettledAt: &hubSettled, UpdatedAt: hubSettled},
		{Type: constants.TRANSACTION_TYPE_INCOMING, PaymentHash: "2b08", PaymentRequest: "lnbc1livein",
			CreatedAt: invoiceCreated, SettledAt: &invoicePaid, UpdatedAt: invoicePaid},
		{Type: constants.TRANSACTION_TYPE_OUTGOING, PaymentHash: "2c09", PaymentRequest: "lnbc1late",
			CreatedAt: lateCreated, SettledAt: &lateHubSettled, UpdatedAt: lateHubSettled},
	}
	for _, row := range rows {
		row.State = constants.TRANSACTION_STATE_SETTLED
		row.Preimage = &preimage
		require.NoError(t, svc.DB.Create(&row).Error)
		require.NoError(t, svc.DB.Model(&db.Transaction{}).Where("payment_hash = ?", row.PaymentHash).UpdateColumn("updated_at", row.UpdatedAt).Error)
	}

	for _, ev := range []struct {
		event string
		tx    *lnclient.Transaction
	}{
		{"nwc_lnclient_payment_sent", &lnclient.Transaction{Invoice: "lnbc1live", PaymentHash: "2a07", Preimage: "preimage", AmountMsat: 10000,
			CreatedAt: nodeTime(nodeCreated), SettledAt: &nodeSettledUnix}},
		{"nwc_lnclient_payment_received", &lnclient.Transaction{Invoice: "lnbc1livein", PaymentHash: "2b08", Preimage: "preimage", AmountMsat: 10000,
			CreatedAt: nodeTime(invoiceCreated.Truncate(time.Second)), SettledAt: &paidUnix}},
		{"nwc_lnclient_payment_sent", &lnclient.Transaction{Invoice: "lnbc1late", PaymentHash: "2c09", Preimage: "preimage", AmountMsat: 10000,
			CreatedAt: nodeTime(lateCreated.Truncate(time.Second)), SettledAt: &lateNodeSettledUnix}},
	} {
		transactionsService.ConsumeEvent(ctx, &events.Event{Event: ev.event, Properties: ev.tx}, map[string]interface{}{})
	}

	for i, row := range rows {
		var stored db.Transaction
		require.NoError(t, svc.DB.First(&stored, &db.Transaction{PaymentHash: row.PaymentHash}).Error)
		assert.WithinDuration(t, row.CreatedAt, stored.CreatedAt, time.Millisecond, "row %d created_at changed", i)
		require.NotNil(t, stored.SettledAt)
		assert.WithinDuration(t, *row.SettledAt, *stored.SettledAt, time.Millisecond, "row %d settled_at changed", i)
		assert.WithinDuration(t, row.UpdatedAt, stored.UpdatedAt, time.Millisecond, "row %d updated_at changed", i)
	}
}

// Other backends keep the upstream behaviour: a settled payment event that
// the hub does not know yet is imported with the current time, even when the
// node reports its own timestamps.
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
func TestImportedHistory_OtherBackendsDoNotCorrectExistingTransactions(t *testing.T) {
	ctx := context.TODO()
	for _, backendType := range []string{config.LDKBackendType, config.LNDBackendType, ""} {
		svc, err := tests.CreateTestService(t)
		require.NoError(t, err)
		defer svc.Remove()
		useBackend(t, svc, backendType)
		transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)

		created := time.Now().Add(-6 * 24 * time.Hour).Truncate(time.Second)
		settled := created.Add(3 * time.Second)
		settledUnix := nodeTime(settled)
		importedAt := time.Now().Add(-time.Hour)
		preimage := "preimage"

		rows := []db.Transaction{
			// looks imported with the import time in every field
			{Type: constants.TRANSACTION_TYPE_OUTGOING, PaymentHash: "3c12", PaymentRequest: "lnbc1otherout",
				CreatedAt: importedAt, SettledAt: &importedAt, UpdatedAt: importedAt},
			{Type: constants.TRANSACTION_TYPE_INCOMING, PaymentHash: "3d13", PaymentRequest: "lnbc1otherin",
				CreatedAt: importedAt, SettledAt: &importedAt, UpdatedAt: importedAt},
			// has the node's created_at and settled_at, but updated_at is later
			{Type: constants.TRANSACTION_TYPE_OUTGOING, PaymentHash: "3e14", PaymentRequest: "lnbc1otherupd",
				CreatedAt: created, SettledAt: &settled, UpdatedAt: importedAt},
		}
		for _, row := range rows {
			row.State = constants.TRANSACTION_STATE_SETTLED
			row.Preimage = &preimage
			require.NoError(t, svc.DB.Create(&row).Error)
			require.NoError(t, svc.DB.Model(&db.Transaction{}).Where("payment_hash = ?", row.PaymentHash).UpdateColumn("updated_at", row.UpdatedAt).Error)
		}
		var beforeRows []db.Transaction
		require.NoError(t, svc.DB.Order("payment_hash").Find(&beforeRows).Error)

		for _, ev := range []struct {
			event string
			tx    *lnclient.Transaction
		}{
			{"nwc_lnclient_payment_sent", &lnclient.Transaction{Invoice: "lnbc1otherout", PaymentHash: "3c12", Preimage: "preimage", AmountMsat: 10000,
				CreatedAt: nodeTime(created), SettledAt: &settledUnix}},
			{"nwc_lnclient_payment_received", &lnclient.Transaction{Invoice: "lnbc1otherin", PaymentHash: "3d13", Preimage: "preimage", AmountMsat: 10000,
				CreatedAt: nodeTime(created), SettledAt: &settledUnix}},
			{"nwc_lnclient_payment_sent", &lnclient.Transaction{Invoice: "lnbc1otherupd", PaymentHash: "3e14", Preimage: "preimage", AmountMsat: 10000,
				CreatedAt: nodeTime(created), SettledAt: &settledUnix}},
		} {
			transactionsService.ConsumeEvent(ctx, &events.Event{Event: ev.event, Properties: ev.tx}, map[string]interface{}{})
		}

		for _, row := range beforeRows {
			var stored []db.Transaction
			require.NoError(t, svc.DB.Find(&stored, &db.Transaction{PaymentHash: row.PaymentHash}).Error)
			require.Len(t, stored, 1, "%q: no duplicate row for %s", backendType, row.PaymentHash)
			assert.True(t, stored[0].CreatedAt.Equal(row.CreatedAt), "%q %s: created_at changed from %s to %s", backendType, row.PaymentHash, row.CreatedAt, stored[0].CreatedAt)
			require.NotNil(t, stored[0].SettledAt)
			assert.True(t, stored[0].SettledAt.Equal(*row.SettledAt), "%q %s: settled_at changed", backendType, row.PaymentHash)
			assert.True(t, stored[0].UpdatedAt.Equal(row.UpdatedAt), "%q %s: updated_at changed from %s to %s", backendType, row.PaymentHash, row.UpdatedAt, stored[0].UpdatedAt)
		}
	}
}
