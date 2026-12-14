package api

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/getAlby/hub/lnclient"
)

// payOfferClient is implemented by backends that can pay BOLT12 offers.
// It is optional: the normal LNClient interface remains BOLT11-oriented.
type payOfferClient interface {
	PayOfferSync(ctx context.Context, offer string, amountMsat uint64, payerNote string) (*lnclient.PayOfferResponse, error)
}

func (api *api) PayOffer(ctx context.Context, offer string, amountMsat *uint64, payerNote string) (*PayOfferResponse, error) {
	lnClient := api.svc.GetLNClient()
	if lnClient == nil {
		return nil, ErrLNClientNotStarted
	}

	offer = strings.TrimSpace(offer)
	if offer == "" {
		return nil, errors.New("offer is required")
	}

	payer, ok := lnClient.(payOfferClient)
	if !ok {
		return nil, fmt.Errorf("this backend does not support BOLT12 offer payments")
	}

	amount := uint64(0)
	if amountMsat != nil {
		amount = *amountMsat
	}
	response, err := payer.PayOfferSync(ctx, offer, amount, payerNote)
	if err != nil {
		return nil, err
	}
	if response == nil {
		return nil, errors.New("empty BOLT12 payment response")
	}

	return &PayOfferResponse{
		PaymentHash: response.PaymentHash,
		Preimage:    response.Preimage,
		FeeMsat:     response.FeeMsat,
	}, nil
}
