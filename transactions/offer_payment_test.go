package transactions

import (
	"context"
	"strings"
	"testing"

	decodepay "github.com/nbd-wtf/ln-decodepay"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/getAlby/hub/constants"
	"github.com/getAlby/hub/db"
	"github.com/getAlby/hub/events"
	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/tests"
)

func TestSendPaymentSync_Bolt12Offer(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	mockLn := newOfferMockLn(svc.LNClient.(*tests.MockLn))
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
	transaction, err := transactionsService.SendPaymentSync("lno1mockoffer", nil, nil, mockLn, nil, nil)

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

	mockLn := newOfferMockLn(svc.LNClient.(*tests.MockLn))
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
	transaction, err := transactionsService.SendPaymentSync("lno1pendingoffer", nil, nil, mockLn, nil, nil)

	assert.ErrorIs(t, err, lnclient.ErrPaymentPending)
	assert.Nil(t, transaction)

	var stored db.Transaction
	require.NoError(t, svc.DB.First(&stored).Error)
	assert.Equal(t, constants.TRANSACTION_STATE_PENDING, stored.State)
	assert.Equal(t, paymentHash, stored.PaymentHash)
}

func TestSendPaymentSync_Bolt12OfferRefusesRetryWhilePending(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	mockLn := newOfferMockLn(svc.LNClient.(*tests.MockLn))
	amountMsat := uint64(123_000)
	mockLn.MockOfferInfo = &lnclient.OfferInfo{
		AmountMsat:  &amountMsat,
		Description: "pending offer",
	}
	mockLn.PayOfferResponses = []*lnclient.PayOfferResponse{
		{PaymentHash: strings.Repeat("cd", 32)},
		{Preimage: "123preimage", PaymentHash: strings.Repeat("ef", 32)},
	}
	mockLn.PayOfferErrors = []error{lnclient.ErrPaymentPending}

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)

	// the first payment ends with an unknown outcome and stays pending
	_, err = transactionsService.SendPaymentSync("lno1pendingoffer", nil, nil, mockLn, nil, nil)
	require.ErrorIs(t, err, lnclient.ErrPaymentPending)

	// a retry of the same offer (in a different letter case) is refused
	_, err = transactionsService.SendPaymentSync("LNO1PENDINGOFFER", nil, nil, mockLn, nil, nil)
	require.EqualError(t, err, "there is already a payment pending for this offer")

	// the node was not asked to pay a second time
	assert.Len(t, mockLn.PayOfferResponses, 1)

	var count int64
	require.NoError(t, svc.DB.Model(&db.Transaction{}).Where("payment_request = ?", "lno1pendingoffer").Count(&count).Error)
	assert.Equal(t, int64(1), count)

	// a different offer is not blocked by the pending payment
	_, err = transactionsService.SendPaymentSync("lno1otheroffer", nil, nil, mockLn, nil, nil)
	require.NoError(t, err)
}

func TestSendPaymentSync_Bolt12OfferCanBePaidAgainAfterSettled(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	mockLn := newOfferMockLn(svc.LNClient.(*tests.MockLn))
	amountMsat := uint64(123_000)
	mockLn.MockOfferInfo = &lnclient.OfferInfo{
		AmountMsat:  &amountMsat,
		Description: "reusable offer",
	}

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)

	// offers are reusable: an earlier settled payment must not block a new one
	for range 2 {
		transaction, err := transactionsService.SendPaymentSync("lno1mockoffer", nil, nil, mockLn, nil, nil)
		require.NoError(t, err)
		assert.Equal(t, constants.TRANSACTION_STATE_SETTLED, transaction.State)
	}
}

// offerMockLn is the test LN client with the optional BOLT12 offer
// capability, standing in for the Greenlight backend.
type offerMockLn struct {
	*tests.MockLn
	MockOfferInfo     *lnclient.OfferInfo
	PayOfferResponses []*lnclient.PayOfferResponse
	PayOfferErrors    []error
	OnBeforePay       func(ctx context.Context)
}

func newOfferMockLn(mockLn *tests.MockLn) *offerMockLn {
	return &offerMockLn{MockLn: mockLn}
}

func (m *offerMockLn) DecodeOffer(ctx context.Context, offer string) (*lnclient.OfferInfo, error) {
	if m.MockOfferInfo != nil {
		return m.MockOfferInfo, nil
	}
	return &lnclient.OfferInfo{}, nil
}

func (m *offerMockLn) PayOfferSync(ctx context.Context, offer string, amountMsat *uint64, payerNote string) (*lnclient.PayOfferResponse, error) {
	if m.OnBeforePay != nil {
		m.OnBeforePay(ctx)
	}
	if len(m.PayOfferResponses) > 0 {
		response := m.PayOfferResponses[0]
		var err error
		if len(m.PayOfferErrors) > 0 {
			err = m.PayOfferErrors[0]
			m.PayOfferErrors = m.PayOfferErrors[1:]
		}
		m.PayOfferResponses = m.PayOfferResponses[1:]
		return response, err
	}
	return &lnclient.PayOfferResponse{Preimage: "123preimage", PaymentHash: tests.MockPaymentHash}, nil
}

// A backend without the BOLT12 offer capability (LDK, CLN, LND, ...) must
// reject an lno1 offer exactly like upstream: the offer goes to the BOLT11
// decoder and fails there, and no transaction is stored.
func TestSendPaymentSync_Bolt12OfferWithoutCapabilityUsesUpstreamPath(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	_, isOfferPayer := svc.LNClient.(lnclient.Bolt12OfferPayer)
	require.False(t, isOfferPayer)

	transactionsService := NewTransactionsService(svc.DB, svc.EventPublisher)
	transaction, err := transactionsService.SendPaymentSync("lno1mockoffer", nil, nil, svc.LNClient, nil, nil)

	_, decodeErr := decodepay.Decodepay("lno1mockoffer")
	require.Error(t, decodeErr)
	require.EqualError(t, err, decodeErr.Error())
	assert.Nil(t, transaction)

	var count int64
	require.NoError(t, svc.DB.Model(&db.Transaction{}).Count(&count).Error)
	assert.Equal(t, int64(0), count)
}

// TestSendPaymentSync_Bolt12OfferPersistsHashBeforeXpay proves that the
// pending DB row already has its payment_hash before Xpay finishes, so a
// hub crash/restart mid-Xpay reconciles the original pending row cleanly
// without orphaning it or creating a duplicate settled row.
func TestSendPaymentSync_Bolt12OfferPersistsHashBeforeXpay(t *testing.T) {
	svc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	defer svc.Remove()

	mockLn := newOfferMockLn(svc.LNClient.(*tests.MockLn))
	amountMsat := uint64(100_000)
	mockLn.MockOfferInfo = &lnclient.OfferInfo{
		AmountMsat:  &amountMsat,
		Description: "crash-safe offer",
	}
	hash := strings.Repeat("aa", 32)
	mockLn.OnBeforePay = func(ctx context.Context) {
		lnclient.NotifyOfferPaymentHash(ctx, hash)
		// Verify DB already has the payment_hash BEFORE PayOfferSync returns:
		var stored db.Transaction
		require.NoError(t, svc.DB.First(&stored).Error)
		assert.Equal(t, constants.TRANSACTION_STATE_PENDING, stored.State)
		assert.Equal(t, hash, stored.PaymentHash)
	}
	mockLn.PayOfferResponses = []*lnclient.PayOfferResponse{{PaymentHash: hash}}
	mockLn.PayOfferErrors = []error{lnclient.ErrPaymentPending}

	txSvc := NewTransactionsService(svc.DB, svc.EventPublisher)
	_, err = txSvc.SendPaymentSync("lno1crashsafe", nil, nil, mockLn, nil, nil)
	require.ErrorIs(t, err, lnclient.ErrPaymentPending)

	// Reconciler settles by hash: must update the existing pending row (1 row total, 0 pending).
	txSvc.ConsumeEvent(t.Context(), &events.Event{
		Event: "nwc_lnclient_payment_sent",
		Properties: &lnclient.Transaction{
			Type:        "outgoing",
			Invoice:     "lni1fetched",
			PaymentHash: hash,
			Preimage:    strings.Repeat("11", 32),
			AmountMsat:  100_000,
		},
	}, nil)

	var total, pending, settled int64
	require.NoError(t, svc.DB.Model(&db.Transaction{}).Count(&total).Error)
	require.NoError(t, svc.DB.Model(&db.Transaction{}).Where("state = ?", constants.TRANSACTION_STATE_PENDING).Count(&pending).Error)
	require.NoError(t, svc.DB.Model(&db.Transaction{}).Where("state = ?", constants.TRANSACTION_STATE_SETTLED).Count(&settled).Error)
	assert.Equal(t, int64(1), total)
	assert.Equal(t, int64(0), pending)
	assert.Equal(t, int64(1), settled)
}
