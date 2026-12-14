package api

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/tests/mocks"
)

type payOfferLNClient struct {
	*mocks.MockLNClient
	response *lnclient.PayOfferResponse
	err      error
	calls    int
}

func (client *payOfferLNClient) PayOfferSync(ctx context.Context, offer string, amountMsat uint64, payerNote string) (*lnclient.PayOfferResponse, error) {
	client.calls++
	return client.response, client.err
}

func TestPayOffer(t *testing.T) {
	t.Run("returns the backend payment proof", func(t *testing.T) {
		lnClient := &payOfferLNClient{
			MockLNClient: mocks.NewMockLNClient(t),
			response: &lnclient.PayOfferResponse{
				PaymentHash: "hash",
				Preimage:    "preimage",
				FeeMsat:     21,
			},
		}
		svc := mocks.NewMockService(t)
		svc.On("GetLNClient").Return(lnClient)

		theAPI := &api{svc: svc}
		amount := uint64(1000)
		response, err := theAPI.PayOffer(context.Background(), "lno1offer", &amount, "note")

		require.NoError(t, err)
		require.Equal(t, &PayOfferResponse{PaymentHash: "hash", Preimage: "preimage", FeeMsat: 21}, response)
		require.Equal(t, 1, lnClient.calls)
	})

	t.Run("returns an error from the backend", func(t *testing.T) {
		lnClient := &payOfferLNClient{
			MockLNClient: mocks.NewMockLNClient(t),
			err:          errors.New("fetchinvoice failed"),
		}
		svc := mocks.NewMockService(t)
		svc.On("GetLNClient").Return(lnClient)

		theAPI := &api{svc: svc}
		_, err := theAPI.PayOffer(context.Background(), "lno1offer", nil, "")

		require.EqualError(t, err, "fetchinvoice failed")
	})

	t.Run("rejects an empty offer", func(t *testing.T) {
		svc := mocks.NewMockService(t)
		svc.On("GetLNClient").Return(mocks.NewMockLNClient(t))

		theAPI := &api{svc: svc}
		_, err := theAPI.PayOffer(context.Background(), " ", nil, "")

		require.Error(t, err)
	})
}
