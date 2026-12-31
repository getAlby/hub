package transactions

import (
	"context"
	"strings"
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

func newOrphanTestService(t *testing.T, backend string) (*tests.TestService, *transactionsService) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	t.Cleanup(svc.Remove)
	require.NoError(t, svc.Cfg.SetUpdate("LNBackendType", backend, ""))
	txSvc := NewTransactionsService(svc.DB, svc.EventPublisher)
	// pretend this process started long ago
	txSvc.startedAt = time.Now().Add(-time.Hour)
	return svc, txSvc
}

// insertPending creates a pending outgoing row as a previous process would
// have left it (not in flight in this process).
func insertPending(t *testing.T, svc *tests.TestService, request, hash string, age time.Duration) db.Transaction {
	row := db.Transaction{
		Type:           constants.TRANSACTION_TYPE_OUTGOING,
		State:          constants.TRANSACTION_STATE_PENDING,
		AmountMsat:     10_000,
		FeeReserveMsat: 1000,
		PaymentRequest: request,
		PaymentHash:    hash,
	}
	require.NoError(t, svc.DB.Create(&row).Error)
	require.NoError(t, svc.DB.Model(&row).UpdateColumn("created_at", time.Now().Add(-age)).Error)
	require.NoError(t, svc.DB.First(&row, row.ID).Error)
	return row
}

func publishSnapshot(txSvc *transactionsService, pays ...lnclient.NodePayRecord) {
	txSvc.ConsumeEvent(context.Background(), &events.Event{
		Event:      lnclient.EventNodePaysSnapshot,
		Properties: &lnclient.NodePaysSnapshot{ListStartedAt: time.Now(), Pays: pays},
	}, nil)
}

func reload(t *testing.T, svc *tests.TestService, id uint) db.Transaction {
	var row db.Transaction
	require.NoError(t, svc.DB.First(&row, id).Error)
	return row
}

// (a) crash after fetchinvoice and before xpay: BOLT12 row (with the hash
// saved before xpay, or without a hash if interrupted before that), node has
// no record -> FAILED after the grace period, fee reserve released, offer
// payable again.
func TestOrphanPending_Bolt12CrashBeforeXpayNoRecordFailsAfterGrace(t *testing.T) {
	for _, hash := range []string{strings.Repeat("ab", 32), ""} {
		svc, txSvc := newOrphanTestService(t, config.GreenlightBackendType)
		row := insertPending(t, svc, "lno1orphaned", hash, 11*time.Minute)

		publishSnapshot(txSvc)

		got := reload(t, svc, row.ID)
		assert.Equal(t, constants.TRANSACTION_STATE_FAILED, got.State, "hash %q", hash)
		assert.Equal(t, uint64(0), got.FeeReserveMsat, "fee reserve released")

		mockLn := newOfferMockLn(svc.LNClient.(*tests.MockLn))
		amount := uint64(10_000)
		mockLn.MockOfferInfo = &lnclient.OfferInfo{AmountMsat: &amount}
		_, err := txSvc.SendPaymentSync("lno1orphaned", nil, nil, mockLn, nil, nil)
		assert.NoError(t, err, "offer payable again")
	}
}

// Within the grace period nothing is failed.
func TestOrphanPending_WithinGraceKept(t *testing.T) {
	svc, txSvc := newOrphanTestService(t, config.GreenlightBackendType)
	row := insertPending(t, svc, "lno1recent", strings.Repeat("ab", 32), 5*time.Minute)
	publishSnapshot(txSvc)
	assert.Equal(t, constants.TRANSACTION_STATE_PENDING, reload(t, svc, row.ID).State)

	// process just started: keep as well
	txSvc.startedAt = time.Now()
	old := insertPending(t, svc, "lno1old", strings.Repeat("cd", 32), time.Hour)
	publishSnapshot(txSvc)
	assert.Equal(t, constants.TRANSACTION_STATE_PENDING, reload(t, svc, old.ID).State)
}

// (b) a row the node reports as pending (or complete) is never failed.
func TestOrphanPending_NodePendingOrCompleteNotFailed(t *testing.T) {
	svc, txSvc := newOrphanTestService(t, config.GreenlightBackendType)
	pendingHash := strings.Repeat("ab", 32)
	completeHash := strings.Repeat("cd", 32)
	recentFailHash := strings.Repeat("ef", 32)
	keysendHash := strings.Repeat("12", 32)
	p := insertPending(t, svc, "lno1pending", pendingHash, time.Hour)
	c := insertPending(t, svc, "lnbccomplete", completeHash, time.Hour)
	f := insertPending(t, svc, "lnbcrecentfail", recentFailHash, time.Hour)
	k := insertPending(t, svc, "", keysendHash, time.Hour)

	publishSnapshot(txSvc,
		lnclient.NodePayRecord{PaymentHash: pendingHash, Status: "pending", CreatedAt: time.Now().Add(-time.Hour)},
		lnclient.NodePayRecord{PaymentHash: completeHash, Status: "complete", CreatedAt: time.Now().Add(-time.Hour)},
		lnclient.NodePayRecord{PaymentHash: recentFailHash, Status: "failed", CreatedAt: time.Now().Add(-time.Minute)},
		// keysend: node hash differs, matched by label
		lnclient.NodePayRecord{PaymentHash: strings.Repeat("99", 32), Label: "AlbyHub-keysend-" + keysendHash + "-1a2b3c4d", Status: "pending", CreatedAt: time.Now().Add(-time.Hour)},
	)
	assert.Equal(t, constants.TRANSACTION_STATE_PENDING, reload(t, svc, p.ID).State)
	assert.Equal(t, constants.TRANSACTION_STATE_PENDING, reload(t, svc, c.ID).State)
	assert.Equal(t, constants.TRANSACTION_STATE_PENDING, reload(t, svc, f.ID).State, "failed but retry window not over")
	assert.Equal(t, constants.TRANSACTION_STATE_PENDING, reload(t, svc, k.ID).State, "pending keysend matched by label")
}

// (c) a payment still being sent by this process is never failed.
func TestOrphanPending_InFlightNotFailed(t *testing.T) {
	svc, txSvc := newOrphanTestService(t, config.GreenlightBackendType)
	mockLn := newOfferMockLn(svc.LNClient.(*tests.MockLn))
	amount := uint64(10_000)
	mockLn.MockOfferInfo = &lnclient.OfferInfo{AmountMsat: &amount}
	hash := strings.Repeat("ab", 32)

	var during db.Transaction
	inspect := &inspectingOfferMock{offerMockLn: mockLn, fn: func(ctx context.Context) {
		lnclient.NotifyOfferPaymentHash(ctx, hash)
		require.NoError(t, svc.DB.First(&during).Error)
		// even if the row looks old, the running pay call protects it
		require.NoError(t, svc.DB.Model(&during).UpdateColumn("created_at", time.Now().Add(-time.Hour)).Error)
		assert.True(t, txSvc.isPayInFlight(during.ID))
		publishSnapshot(txSvc)
		assert.Equal(t, constants.TRANSACTION_STATE_PENDING, reload(t, svc, during.ID).State)
	}}
	mockLn.PayOfferResponses = []*lnclient.PayOfferResponse{{PaymentHash: hash}}
	mockLn.PayOfferErrors = []error{lnclient.ErrPaymentPending}
	_, err := txSvc.SendPaymentSync("lno1inflight", nil, nil, inspect, nil, nil)
	require.ErrorIs(t, err, lnclient.ErrPaymentPending)
	assert.False(t, txSvc.isPayInFlight(during.ID), "cleared once the pay call returned")
}

// Other backends are not affected.
func TestOrphanPending_NonGreenlightUntouched(t *testing.T) {
	svc, txSvc := newOrphanTestService(t, config.LDKBackendType)
	row := insertPending(t, svc, "lnbcx", strings.Repeat("ab", 32), time.Hour)
	publishSnapshot(txSvc)
	assert.Equal(t, constants.TRANSACTION_STATE_PENDING, reload(t, svc, row.ID).State)
}

type inspectingOfferMock struct {
	*offerMockLn
	fn func(ctx context.Context)
}

func (m *inspectingOfferMock) PayOfferSync(ctx context.Context, offer string, amountMsat *uint64, payerNote string) (*lnclient.PayOfferResponse, error) {
	m.fn(ctx)
	return m.offerMockLn.PayOfferSync(ctx, offer, amountMsat, payerNote)
}

// (d) crash while xpay is in flight, node paid: the hash saved before xpay
// lets the startup replay settle the original row; no duplicate, offer free.
func TestOrphanPending_CrashMidXpayNodePaidSettlesOriginalRow(t *testing.T) {
	svc, txSvc := newOrphanTestService(t, config.GreenlightBackendType)
	mockLn := newOfferMockLn(svc.LNClient.(*tests.MockLn))
	amount := uint64(10_000)
	mockLn.MockOfferInfo = &lnclient.OfferInfo{AmountMsat: &amount}
	hash := strings.Repeat("ab", 32)
	mockLn.PayOfferResponses = []*lnclient.PayOfferResponse{{PaymentHash: hash}}
	mockLn.PayOfferErrors = []error{lnclient.ErrPaymentPending}
	var hashDuringPay string
	inspect := &inspectingOfferMock{offerMockLn: mockLn, fn: func(ctx context.Context) {
		lnclient.NotifyOfferPaymentHash(ctx, hash)
		var row db.Transaction
		require.NoError(t, svc.DB.First(&row).Error)
		hashDuringPay = row.PaymentHash
	}}
	_, _ = txSvc.SendPaymentSync("lno1crashoffer", nil, nil, inspect, nil, nil)
	require.Equal(t, hash, hashDuringPay, "hash persisted before xpay")

	// restart: a new transactions service; node paid, startup replay publishes sent
	restarted := NewTransactionsService(svc.DB, svc.EventPublisher)
	restarted.ConsumeEvent(context.Background(), &events.Event{
		Event:      "nwc_lnclient_payment_sent",
		Properties: &lnclient.Transaction{Type: "outgoing", Invoice: "lni1fetched", PaymentHash: hash, Preimage: strings.Repeat("11", 32), AmountMsat: 10_000},
	}, nil)
	restarted.startedAt = time.Now().Add(-time.Hour)
	publishSnapshot(restarted,
		lnclient.NodePayRecord{PaymentHash: hash, Status: "complete", CreatedAt: time.Now().Add(-time.Hour)})

	var rows []db.Transaction
	require.NoError(t, svc.DB.Find(&rows).Error)
	require.Len(t, rows, 1)
	assert.Equal(t, constants.TRANSACTION_STATE_SETTLED, rows[0].State)
	assert.Equal(t, "lno1crashoffer", rows[0].PaymentRequest)
}
