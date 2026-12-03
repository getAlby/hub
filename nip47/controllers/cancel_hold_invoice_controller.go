package controllers

import (
	"context"

	"github.com/getAlby/go-nostr"
	"github.com/getAlby/hub/constants"
	"github.com/getAlby/hub/logger"
	"github.com/getAlby/hub/nip47/models"
	"github.com/sirupsen/logrus"
)

type cancelHoldInvoiceParams struct {
	PaymentHash string `json:"payment_hash"`
}
type cancelHoldInvoiceResponse struct{}

func (controller *nip47Controller) HandleCancelHoldInvoiceEvent(ctx context.Context, nip47Request *models.Request, requestEventId uint, appId uint, publishResponse func(*models.Response, nostr.Tags)) {
	cancelHoldInvoiceParams := &cancelHoldInvoiceParams{}
	decodeErrResp := decodeRequest(nip47Request, cancelHoldInvoiceParams)
	if decodeErrResp != nil {
		publishResponse(decodeErrResp, nostr.Tags{})
		return
	}

	if cancelHoldInvoiceParams.PaymentHash == "" {
		logger.Logger.WithFields(logrus.Fields{
			"requestEventId": requestEventId,
			"appId":          appId,
		}).Error("Payment hash is missing for cancel_hold_invoice")
		publishResponse(&models.Response{
			ResultType: nip47Request.Method,
			Error: &models.Error{
				Code:    constants.ERROR_BAD_REQUEST,
				Message: "payment_hash is required for cancel_hold_invoice",
			},
		}, nostr.Tags{})
		return
	}

	logger.Logger.WithFields(logrus.Fields{
		"requestEventId": requestEventId,
		"appId":          appId,
		"paymentHash":    cancelHoldInvoiceParams.PaymentHash,
	}).Info("Canceling hold invoice")

	err := controller.transactionsService.CancelHoldInvoice(ctx, cancelHoldInvoiceParams.PaymentHash, controller.lnClient, appId)
	if err != nil {
		logger.Logger.WithFields(logrus.Fields{
			"request_event_id": requestEventId,
			"appId":            appId,
			"paymentHash":      cancelHoldInvoiceParams.PaymentHash,
		}).WithError(err).Error("Failed to cancel hold invoice")

		publishResponse(&models.Response{
			ResultType: nip47Request.Method,
			Error:      mapNip47Error(err),
		}, nostr.Tags{})
		return
	}

	publishResponse(&models.Response{
		ResultType: nip47Request.Method,
		Result:     &cancelHoldInvoiceResponse{},
	}, nostr.Tags{})
}
