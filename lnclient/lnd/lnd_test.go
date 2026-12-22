package lnd

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"github.com/lightningnetwork/lnd/lnrpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/getAlby/hub/logger"
)

func TestMain(m *testing.M) {
	logger.Init("4")
	os.Exit(m.Run())
}

var errConnectionLost = status.Error(codes.Unavailable, "error reading from server: EOF")

func TestReceivePaymentResult_FinalStateFromSendStream(t *testing.T) {
	stream := &fakePaymentStream{updates: []paymentUpdate{
		{payment: &lnrpc.Payment{Status: lnrpc.Payment_IN_FLIGHT}},
		{payment: &lnrpc.Payment{Status: lnrpc.Payment_SUCCEEDED, PaymentPreimage: "preimage"}},
	}}
	tracker := &fakePaymentTracker{}

	payment, err := receivePaymentResult(context.Background(), stream, tracker.trackPayment, time.Millisecond)

	require.NoError(t, err)
	assert.Equal(t, lnrpc.Payment_SUCCEEDED, payment.Status)
	assert.Zero(t, tracker.calls)
}

func TestReceivePaymentResult_ConnectionLostBeforePaymentStarted(t *testing.T) {
	stream := &fakePaymentStream{updates: []paymentUpdate{
		{err: errConnectionLost},
	}}
	tracker := &fakePaymentTracker{}

	payment, err := receivePaymentResult(context.Background(), stream, tracker.trackPayment, time.Millisecond)

	assert.ErrorIs(t, err, errConnectionLost)
	assert.Nil(t, payment)
	assert.Zero(t, tracker.calls)
}

func TestReceivePaymentResult_RequestErrorAfterPaymentStarted(t *testing.T) {
	requestErr := status.Error(codes.Unknown, "payment error")
	stream := &fakePaymentStream{updates: []paymentUpdate{
		{payment: &lnrpc.Payment{Status: lnrpc.Payment_IN_FLIGHT}},
		{err: requestErr},
	}}
	tracker := &fakePaymentTracker{}

	payment, err := receivePaymentResult(context.Background(), stream, tracker.trackPayment, time.Millisecond)

	assert.ErrorIs(t, err, requestErr)
	assert.Nil(t, payment)
	assert.Zero(t, tracker.calls)
}

func TestReceivePaymentResult_ConnectionLostAfterPaymentStarted(t *testing.T) {
	connectionErrors := []error{errConnectionLost, io.EOF}
	finalStatuses := []lnrpc.Payment_PaymentStatus{lnrpc.Payment_SUCCEEDED, lnrpc.Payment_FAILED}
	for _, connectionErr := range connectionErrors {
		for _, finalStatus := range finalStatuses {
			t.Run(connectionErr.Error()+"_"+finalStatus.String(), func(t *testing.T) {
				stream := &fakePaymentStream{updates: []paymentUpdate{
					{payment: &lnrpc.Payment{Status: lnrpc.Payment_IN_FLIGHT}},
					{err: connectionErr},
				}}
				tracker := &fakePaymentTracker{streams: []trackedStream{
					{stream: &fakePaymentStream{updates: []paymentUpdate{
						{payment: &lnrpc.Payment{Status: lnrpc.Payment_IN_FLIGHT}},
						{payment: &lnrpc.Payment{Status: finalStatus}},
					}}},
				}}

				payment, err := receivePaymentResult(context.Background(), stream, tracker.trackPayment, time.Millisecond)

				require.NoError(t, err)
				assert.Equal(t, finalStatus, payment.Status)
				assert.Equal(t, 1, tracker.calls)
			})
		}
	}
}

func TestReceivePaymentResult_KeepsTrackingUntilLNDIsReachable(t *testing.T) {
	stream := &fakePaymentStream{updates: []paymentUpdate{
		{payment: &lnrpc.Payment{Status: lnrpc.Payment_IN_FLIGHT}},
		{err: errConnectionLost},
	}}
	tracker := &fakePaymentTracker{streams: []trackedStream{
		// LND is unreachable
		{err: errConnectionLost},
		// the tracking stream is interrupted before the final state
		{stream: &fakePaymentStream{updates: []paymentUpdate{{err: errConnectionLost}}}},
		{stream: &fakePaymentStream{updates: []paymentUpdate{
			{payment: &lnrpc.Payment{Status: lnrpc.Payment_SUCCEEDED}},
		}}},
	}}

	payment, err := receivePaymentResult(context.Background(), stream, tracker.trackPayment, time.Millisecond)

	require.NoError(t, err)
	assert.Equal(t, lnrpc.Payment_SUCCEEDED, payment.Status)
	assert.Equal(t, 3, tracker.calls)
}

func TestReceivePaymentResult_TrackedPaymentNotFound(t *testing.T) {
	notFoundErr := status.Error(codes.NotFound, "payment isn't initiated")
	stream := &fakePaymentStream{updates: []paymentUpdate{
		{payment: &lnrpc.Payment{Status: lnrpc.Payment_IN_FLIGHT}},
		{err: errConnectionLost},
	}}
	tracker := &fakePaymentTracker{streams: []trackedStream{
		{err: notFoundErr},
	}}

	payment, err := receivePaymentResult(context.Background(), stream, tracker.trackPayment, time.Millisecond)

	assert.ErrorIs(t, err, notFoundErr)
	assert.Nil(t, payment)
	assert.Equal(t, 1, tracker.calls)
}

func TestReceivePaymentResult_PermanentTrackingError(t *testing.T) {
	permanentCodes := []codes.Code{codes.PermissionDenied, codes.Unauthenticated, codes.InvalidArgument, codes.Unimplemented}
	for _, code := range permanentCodes {
		t.Run(code.String(), func(t *testing.T) {
			permanentErr := status.Error(code, "tracking not possible")
			stream := &fakePaymentStream{updates: []paymentUpdate{
				{payment: &lnrpc.Payment{Status: lnrpc.Payment_IN_FLIGHT}},
				{err: errConnectionLost},
			}}
			tracker := &fakePaymentTracker{streams: []trackedStream{
				{err: permanentErr},
			}}

			payment, err := receivePaymentResult(context.Background(), stream, tracker.trackPayment, time.Millisecond)

			assert.ErrorIs(t, err, permanentErr)
			assert.Nil(t, payment)
			assert.Equal(t, 1, tracker.calls)
		})
	}
}

func TestReceivePaymentResult_RetriesUnknownTrackingError(t *testing.T) {
	// LND returns errors without a specific code while it is starting up
	startingErr := status.Error(codes.Unknown, "the RPC server is in the process of starting up")
	stream := &fakePaymentStream{updates: []paymentUpdate{
		{payment: &lnrpc.Payment{Status: lnrpc.Payment_IN_FLIGHT}},
		{err: errConnectionLost},
	}}
	tracker := &fakePaymentTracker{streams: []trackedStream{
		{err: startingErr},
		{stream: &fakePaymentStream{updates: []paymentUpdate{
			{payment: &lnrpc.Payment{Status: lnrpc.Payment_SUCCEEDED}},
		}}},
	}}

	payment, err := receivePaymentResult(context.Background(), stream, tracker.trackPayment, time.Millisecond)

	require.NoError(t, err)
	assert.Equal(t, lnrpc.Payment_SUCCEEDED, payment.Status)
	assert.Equal(t, 2, tracker.calls)
}

func TestReceivePaymentResult_ReleasesTrackingStreams(t *testing.T) {
	stream := &fakePaymentStream{updates: []paymentUpdate{
		{payment: &lnrpc.Payment{Status: lnrpc.Payment_IN_FLIGHT}},
		{err: errConnectionLost},
	}}
	tracker := &fakePaymentTracker{streams: []trackedStream{
		{stream: &fakePaymentStream{updates: []paymentUpdate{{err: errConnectionLost}}}},
		{stream: &fakePaymentStream{updates: []paymentUpdate{
			{payment: &lnrpc.Payment{Status: lnrpc.Payment_SUCCEEDED}},
		}}},
	}}

	_, err := receivePaymentResult(context.Background(), stream, tracker.trackPayment, time.Millisecond)

	require.NoError(t, err)
	require.Len(t, tracker.contexts, 2)
	for _, streamCtx := range tracker.contexts {
		assert.ErrorIs(t, streamCtx.Err(), context.Canceled)
	}
}

func TestReceivePaymentResult_StopsTrackingWhenContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	stream := &fakePaymentStream{updates: []paymentUpdate{
		{payment: &lnrpc.Payment{Status: lnrpc.Payment_IN_FLIGHT}},
		{err: errConnectionLost},
	}}
	tracker := &fakePaymentTracker{
		streams:   []trackedStream{{err: errConnectionLost}},
		afterCall: cancel,
	}

	payment, err := receivePaymentResult(ctx, stream, tracker.trackPayment, time.Hour)

	assert.ErrorIs(t, err, context.Canceled)
	assert.Nil(t, payment)
	assert.Equal(t, 1, tracker.calls)
}

type paymentUpdate struct {
	payment *lnrpc.Payment
	err     error
}

type fakePaymentStream struct {
	updates []paymentUpdate
}

func (s *fakePaymentStream) Recv() (*lnrpc.Payment, error) {
	if len(s.updates) == 0 {
		return nil, errors.New("unexpected Recv call")
	}
	update := s.updates[0]
	s.updates = s.updates[1:]
	return update.payment, update.err
}

type trackedStream struct {
	stream *fakePaymentStream
	err    error
}

type fakePaymentTracker struct {
	streams   []trackedStream
	contexts  []context.Context
	calls     int
	afterCall func()
}

func (t *fakePaymentTracker) trackPayment(ctx context.Context) (paymentUpdateStream, error) {
	t.calls++
	t.contexts = append(t.contexts, ctx)
	if t.afterCall != nil {
		defer t.afterCall()
	}
	if len(t.streams) == 0 {
		return nil, errors.New("unexpected trackPayment call")
	}
	next := t.streams[0]
	t.streams = t.streams[1:]
	if next.err != nil {
		return nil, next.err
	}
	return next.stream, nil
}
