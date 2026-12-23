package lnd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
	decodepay "github.com/nbd-wtf/ln-decodepay"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/getAlby/hub/config"
	"github.com/getAlby/hub/events"
	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/lnclient/lnd/wrapper"
	"github.com/getAlby/hub/logger"
	"github.com/getAlby/hub/nip47/models"
	"github.com/getAlby/hub/nip47/notifications"
	"github.com/getAlby/hub/transactions"

	"github.com/sirupsen/logrus"
	// "gorm.io/gorm"

	"github.com/lightningnetwork/lnd/lnrpc"
	"github.com/lightningnetwork/lnd/lnrpc/invoicesrpc"
	"github.com/lightningnetwork/lnd/lnrpc/routerrpc"
)

const SEND_PAYMENT_TIMEOUT = 50

type LNDService struct {
	client         *wrapper.LNDWrapper
	nodeInfo       *lnclient.NodeInfo
	cancel         context.CancelFunc
	ctx            context.Context
	eventPublisher events.EventPublisher
}

func NewLNDService(ctx context.Context, eventPublisher events.EventPublisher, lndAddress, lndCertHex, lndMacaroonHex string) (result lnclient.LNClient, err error) {
	if lndAddress == "" || lndMacaroonHex == "" {
		return nil, errors.New("one or more required LND configuration are missing")
	}

	lndClient, err := wrapper.NewLNDclient(wrapper.LNDoptions{
		Address:     lndAddress,
		CertHex:     lndCertHex,
		MacaroonHex: lndMacaroonHex,
	})
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to create new LND client")
		return nil, err
	}

	// confirm LND is running by fetching the node info
	nodeInfo, err := fetchNodeInfo(ctx, lndClient)
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to connect to LND")
		return nil, fmt.Errorf("connect to LND: %w", err)
	}

	lndCtx, cancel := context.WithCancel(ctx)

	lndService := &LNDService{
		client:         lndClient,
		nodeInfo:       nodeInfo,
		cancel:         cancel,
		ctx:            lndCtx,
		eventPublisher: eventPublisher,
	}

	go lndService.subscribePayments(lndCtx)
	go lndService.subscribeInvoices(lndCtx)
	go lndService.subscribeChannelEvents(lndCtx)
	go lndService.subscribeOpenHoldInvoices(lndCtx)
	go lndService.trackForwardedPayments(lndCtx)
	// The streams above only deliver events while the hub is attached.
	// Replay terminal payments and invoices that settled while we were away,
	// otherwise they stay stuck as pending in the hub database.
	go func() {
		if err := lndService.reconcileMissedPayments(lndCtx); err != nil {
			logger.Logger.WithError(err).Error("Failed to reconcile missed LND payments")
		}
	}()

	logger.Logger.WithField("alias", nodeInfo.Alias).Info("Connected to LND")

	return lndService, nil
}

func (svc *LNDService) trackForwardedPayments(ctx context.Context) {
	// NOTE: this only tracks payments when hub is online and attached
	lastTime := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		default:
			time.Sleep(1 * time.Minute)
			nextTime := time.Now()
			forwardedPayments, err := svc.client.ForwardingHistory(ctx, &lnrpc.ForwardingHistoryRequest{
				StartTime: uint64(lastTime.Unix()),
				EndTime:   uint64(nextTime.Unix()),
			})
			if err != nil {
				logger.Logger.WithError(err).Error("failed to read forwarding history")
				continue
			}
			for _, forwardingEvent := range forwardedPayments.ForwardingEvents {
				svc.eventPublisher.Publish(&events.Event{
					Event: "nwc_payment_forwarded",
					Properties: &lnclient.PaymentForwardedEventProperties{
						TotalFeeEarnedMsat:          forwardingEvent.FeeMsat,
						OutboundAmountForwardedMsat: forwardingEvent.AmtOutMsat,
					},
				})
			}
			lastTime = nextTime
		}
	}
}

func (svc *LNDService) subscribePayments(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
			paymentStream, err := svc.client.SubscribePayments(ctx, &routerrpc.TrackPaymentsRequest{
				NoInflightUpdates: true,
			})
			if err != nil {
				logger.Logger.WithError(err).Error("Error subscribing to payments")
				select {
				case <-ctx.Done():
					return
				case <-time.After(10 * time.Second):
					continue
				}
			}
		paymentsLoop:
			for {
				payment, err := paymentStream.Recv()
				if err != nil {
					logger.Logger.WithError(err).Error("Failed to receive payment")
					select {
					case <-ctx.Done():
						return
					case <-time.After(2 * time.Second):
						break paymentsLoop
					}
				}

				switch payment.Status {
				case lnrpc.Payment_FAILED:
					logger.Logger.WithFields(logrus.Fields{
						"payment": payment,
					}).Info("Received payment failed notification")

					transaction, err := lndPaymentToTransaction(payment)
					if err != nil {
						continue
					}
					svc.eventPublisher.Publish(&events.Event{
						Event: "nwc_lnclient_payment_failed",
						Properties: &lnclient.PaymentFailedEventProperties{
							Transaction: transaction,
							Reason:      payment.FailureReason.String(),
						},
					})
				case lnrpc.Payment_SUCCEEDED:
					logger.Logger.WithFields(logrus.Fields{
						"payment": payment,
					}).Info("Received payment sent notification")

					transaction, err := lndPaymentToTransaction(payment)
					if err != nil {
						continue
					}
					svc.eventPublisher.Publish(&events.Event{
						Event:      "nwc_lnclient_payment_sent",
						Properties: transaction,
					})
				default:
					continue
				}
			}
		}
	}
}

func (svc *LNDService) subscribeInvoices(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
			invoiceStream, err := svc.client.SubscribeInvoices(ctx, &lnrpc.InvoiceSubscription{})
			if err != nil {
				logger.Logger.WithError(err).Error("Error subscribing to invoices")
				select {
				case <-ctx.Done():
					return
				case <-time.After(10 * time.Second):
					continue
				}
			}
		invoicesLoop:
			for {
				invoice, err := invoiceStream.Recv()
				if err != nil {
					logger.Logger.WithError(err).Error("Failed to receive invoice")
					select {
					case <-ctx.Done():
						return
					case <-time.After(2 * time.Second):
						break invoicesLoop
					}
				}

				if invoice.State != lnrpc.Invoice_SETTLED {
					continue
				}

				logger.Logger.WithFields(logrus.Fields{
					"invoice": invoice,
				}).Info("Received new invoice")

				svc.eventPublisher.Publish(&events.Event{
					Event:      "nwc_lnclient_payment_received",
					Properties: lndInvoiceToTransaction(invoice),
				})
			}
		}
	}
}

func (svc *LNDService) subscribeChannelEvents(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
			channelEvents, err := svc.client.SubscribeChannelEvents(ctx, &lnrpc.ChannelEventSubscription{})
			if err != nil {
				logger.Logger.WithError(err).Error("Error subscribing to channel events")
				select {
				case <-ctx.Done():
					return
				case <-time.After(10 * time.Second):
					continue
				}
			}
		channelEventsLoop:
			for {
				event, err := channelEvents.Recv()
				if err != nil {
					logger.Logger.WithError(err).Error("Failed to receive channel event")
					select {
					case <-ctx.Done():
						return
					case <-time.After(2 * time.Second):
						break channelEventsLoop
					}
				}

				switch update := event.Channel.(type) {
				case *lnrpc.ChannelEventUpdate_OpenChannel:
					channel := update.OpenChannel
					logger.Logger.WithFields(logrus.Fields{
						"counterparty_node_id": channel.RemotePubkey,
						"public":               !channel.Private,
						"capacity":             channel.Capacity,
						"is_outbound":          channel.Initiator,
					}).Info("Channel opened")

					svc.eventPublisher.Publish(&events.Event{
						Event: "nwc_channel_ready",
						Properties: map[string]interface{}{
							"counterparty_node_id": channel.RemotePubkey,
							"node_type":            config.LNDBackendType,
							"public":               !channel.Private,
							"capacity":             channel.Capacity,
							"is_outbound":          channel.Initiator,
						},
					})
				case *lnrpc.ChannelEventUpdate_ClosedChannel:
					closureReason := update.ClosedChannel.CloseType.String()
					counterpartyNodeId := update.ClosedChannel.RemotePubkey

					logger.Logger.WithFields(logrus.Fields{
						"counterparty_node_id": counterpartyNodeId,
						"reason":               closureReason,
					}).Info("Channel closed")

					svc.eventPublisher.Publish(&events.Event{
						Event: "nwc_channel_closed",
						Properties: map[string]interface{}{
							"counterparty_node_id":  counterpartyNodeId,
							"counterparty_node_url": "https://amboss.space/node/" + counterpartyNodeId,
							"reason":                closureReason,
							"node_type":             config.LNDBackendType,
						},
					})
				}
			}
		}
	}
}

func (svc *LNDService) subscribeOpenHoldInvoices(ctx context.Context) {
	oneWeekAgo := time.Now().AddDate(0, 0, -7).Unix()

	listInvoicesResponse, err := svc.client.ListInvoices(ctx, &lnrpc.ListInvoiceRequest{
		PendingOnly:       true,
		CreationDateStart: uint64(oneWeekAgo),
	})
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to list invoices for open hold invoices subscription")
		return
	}

	for _, invoice := range listInvoicesResponse.Invoices {
		if invoice.State == lnrpc.Invoice_OPEN {
			paymentHashHex := hex.EncodeToString(invoice.RHash)
			logger.Logger.WithFields(logrus.Fields{
				"paymentHash": paymentHashHex,
				"addIndex":    invoice.AddIndex,
			}).Info("Resubscribing to pending hold invoice")
			go svc.subscribeSingleInvoice(invoice.RHash)
		}
	}
}

func (svc *LNDService) subscribeSingleInvoice(paymentHashBytes []byte) {
	// Use the global context for the lifetime of this subscription, but create a cancellable one for this specific task
	// This allows the goroutine to be potentially cancelled externally if needed, though it primarily exits on invoice state change.
	// We use a background context derived from the global one to avoid cancelling if the original request context finishes.
	ctx, cancel := context.WithCancel(svc.ctx)
	defer cancel() // Ensure cancellation happens on exit

	paymentHashHex := hex.EncodeToString(paymentHashBytes)
	log := logger.Logger.WithField("paymentHash", paymentHashHex)

	log.Info("Starting subscribeSingleInvoice goroutine")

	subReq := &invoicesrpc.SubscribeSingleInvoiceRequest{
		RHash: paymentHashBytes,
	}

	invoiceStream, err := svc.client.SubscribeSingleInvoice(ctx, subReq)
	if err != nil {
		log.WithError(err).Error("SubscribeSingleInvoice call failed")
		// Goroutine will exit
		return
	}

	log.Info("Successfully subscribed to single invoice stream")

	defer func() {
		log.Info("Exiting subscribeSingleInvoice goroutine")
		if r := recover(); r != nil {
			log.WithField("panic", r).Errorf("PANIC recovered in single invoice stream processing")
		}
	}()

	for {
		invoice, err := invoiceStream.Recv()

		if err != nil {
			log.WithError(err).Error("Failed to receive single invoice update from stream")
			return
		}
		if ctx.Err() != nil {
			log.Info("Context cancelled, exiting single invoice subscription loop")
			return
		}

		log.WithFields(logrus.Fields{
			"rawState":    invoice.State.String(),
			"addIndex":    invoice.AddIndex,
			"settleIndex": invoice.SettleIndex,
			"amtPaidMsat": invoice.AmtPaidMsat,
		}).Info("Raw update received from single invoice stream")

		switch invoice.State {
		case lnrpc.Invoice_ACCEPTED:
			log.Info("Hold invoice accepted, publishing internal event")
			transaction := lndInvoiceToTransaction(invoice)
			var minExpiry uint32
			for _, htlc := range invoice.Htlcs {
				if htlc.ExpiryHeight < int32(minExpiry) || minExpiry == 0 {
					minExpiry = uint32(htlc.ExpiryHeight)
				}
			}
			transaction.SettleDeadline = &minExpiry
			svc.eventPublisher.Publish(&events.Event{
				Event:      "nwc_lnclient_hold_invoice_accepted",
				Properties: transaction,
			})
		case lnrpc.Invoice_CANCELED:
			log.Info("Hold invoice canceled, ending subscription")
			return // Invoice reached final state, exit goroutine
		case lnrpc.Invoice_SETTLED:
			return // Invoice reached final state, exit goroutine
		case lnrpc.Invoice_OPEN:
			// Continue loop
		}
	}
}

func (svc *LNDService) Shutdown() error {
	logger.Logger.Info("cancelling LND context")
	svc.cancel()
	return nil
}

func (svc *LNDService) SendPaymentSync(payReq string, amountMsat *uint64) (*lnclient.PayInvoiceResponse, error) {
	const MAX_PARTIAL_PAYMENTS = 16

	paymentRequest, err := decodepay.Decodepay(payReq)
	if err != nil {
		logger.Logger.WithFields(logrus.Fields{
			"bolt11": payReq,
		}).WithError(err).Error("Failed to decode bolt11 invoice")
		return nil, err
	}

	paymentHashBytes, err := hex.DecodeString(paymentRequest.PaymentHash)
	if err != nil {
		return nil, fmt.Errorf("decode payment hash: %w", err)
	}

	paymentAmountMsat := uint64(paymentRequest.MSatoshi)
	if amountMsat != nil {
		paymentAmountMsat = *amountMsat
	}
	sendRequest := &routerrpc.SendPaymentRequest{
		PaymentRequest: payReq,
		MaxParts:       MAX_PARTIAL_PAYMENTS,
		FeeLimitMsat:   int64(transactions.CalculateFeeReserveMsat(paymentAmountMsat)),
		TimeoutSeconds: SEND_PAYMENT_TIMEOUT,
	}

	if amountMsat != nil {
		sendRequest.AmtMsat = int64(*amountMsat)
	}

	payStream, err := svc.client.SendPayment(svc.ctx, sendRequest)
	if err != nil {
		logger.Logger.WithField("bolt11", payReq).WithError(err).Error("SendPayment failed")
		return nil, err
	}

	resp, err := svc.getPaymentResult(payStream, paymentHashBytes)
	if err != nil {
		logger.Logger.WithField("bolt11", payReq).WithError(err).Error("Couldn't get response from paystream")
		return nil, err
	}

	if resp.Status != lnrpc.Payment_SUCCEEDED {
		// In LND, timeout error only happens when there are more routes to try
		// but we ran out of time in contrast to LDK where the payment is initiated
		// and might still succeed after receiving timeout error
		// See https://github.com/lightningnetwork/lnd/issues/4269#issuecomment-626279140
		failureReasonMessage := resp.FailureReason.String()
		logger.Logger.WithFields(logrus.Fields{
			"bolt11": payReq,
			"reason": failureReasonMessage,
		}).Error("Payment not successful")
		return nil, errors.New(failureReasonMessage)
	}

	if resp.PaymentPreimage == "" {
		logger.Logger.WithField("bolt11", payReq).Error("No payment preimage in response")
		return nil, errors.New("no preimage in response")
	}

	return &lnclient.PayInvoiceResponse{
		Preimage: resp.PaymentPreimage,
		FeeMsat:  uint64(resp.FeeMsat),
	}, nil
}

func (svc *LNDService) SendKeysend(amountMsat uint64, destination string, custom_records []lnclient.TLVRecord, preimage string) (*lnclient.PayKeysendResponse, error) {
	destBytes, err := hex.DecodeString(destination)
	if err != nil {
		logger.Logger.WithFields(logrus.Fields{
			"payee_pubkey": destination,
			"preimage":     preimage,
		}).WithError(err).Error("Failed to decode payee pubkey")
		return nil, err
	}
	preImageBytes, err := hex.DecodeString(preimage)
	if err != nil || len(preImageBytes) != 32 {
		logger.Logger.WithFields(logrus.Fields{
			"payee_pubkey": destination,
			"preimage":     preimage,
		}).WithError(err).Error("Invalid preimage")
		return nil, err
	}

	paymentHash256 := sha256.New()
	paymentHash256.Write(preImageBytes)
	paymentHashBytes := paymentHash256.Sum(nil)
	paymentHash := hex.EncodeToString(paymentHashBytes)

	destCustomRecords := map[uint64][]byte{}
	for _, record := range custom_records {
		decodedValue, err := hex.DecodeString(record.Value)
		if err != nil {
			logger.Logger.WithFields(logrus.Fields{
				"payment_hash": paymentHash,
				"preimage":     preimage,
			}).WithError(err).Error("Failed to decode custom records")
			return nil, err
		}
		destCustomRecords[record.Type] = decodedValue
	}
	const MAX_PARTIAL_PAYMENTS = 16
	const KEYSEND_CUSTOM_RECORD = 5482373484
	destCustomRecords[KEYSEND_CUSTOM_RECORD] = preImageBytes
	sendPaymentRequest := &routerrpc.SendPaymentRequest{
		Dest:              destBytes,
		AmtMsat:           int64(amountMsat),
		PaymentHash:       paymentHashBytes,
		DestFeatures:      []lnrpc.FeatureBit{lnrpc.FeatureBit_TLV_ONION_REQ},
		DestCustomRecords: destCustomRecords,
		MaxParts:          MAX_PARTIAL_PAYMENTS,
		TimeoutSeconds:    SEND_PAYMENT_TIMEOUT,
		FeeLimitMsat:      int64(transactions.CalculateFeeReserveMsat(amountMsat)),
	}

	payStream, err := svc.client.SendPayment(svc.ctx, sendPaymentRequest)
	if err != nil {
		logger.Logger.WithFields(logrus.Fields{
			"payment_hash": paymentHash,
			"preimage":     preimage,
		}).WithError(err).Error("Failed to make keysend payment")
		return nil, err
	}

	resp, err := svc.getPaymentResult(payStream, paymentHashBytes)
	if err != nil {
		logger.Logger.WithFields(logrus.Fields{
			"payment_hash": paymentHash,
			"preimage":     preimage,
		}).WithError(err).Error("Couldn't get response from paystream")
		return nil, err
	}

	if resp.Status != lnrpc.Payment_SUCCEEDED {
		failureReasonMessage := resp.FailureReason.String()
		logger.Logger.WithFields(logrus.Fields{
			"payment_hash": paymentHash,
			"preimage":     preimage,
			"reason":       failureReasonMessage,
		}).Error("Keysend not successful")
		return nil, errors.New(failureReasonMessage)
	}

	if resp.PaymentPreimage != preimage {
		logger.Logger.WithFields(logrus.Fields{
			"payment_hash": paymentHash,
			"preimage":     preimage,
		}).Error("Preimage in keysend response does not match")
		return nil, errors.New("preimage in keysend response does not match")
	}
	logger.Logger.WithFields(logrus.Fields{
		"payment_hash": paymentHash,
		"preimage":     preimage,
	}).Info("Keysend payment successful")

	return &lnclient.PayKeysendResponse{
		FeeMsat: uint64(resp.FeeMsat),
	}, nil
}

func (svc *LNDService) getPaymentResult(stream routerrpc.Router_SendPaymentV2Client, paymentHash []byte) (*lnrpc.Payment, error) {
	trackPayment := func(ctx context.Context) (paymentUpdateStream, error) {
		return svc.client.TrackPayment(ctx, &routerrpc.TrackPaymentRequest{
			PaymentHash:       paymentHash,
			NoInflightUpdates: true,
		})
	}
	return receivePaymentResult(svc.ctx, stream, trackPayment, trackPaymentRetryDelay)
}

// receivePaymentResult returns the final state of a payment from its send
// stream. LND keeps processing a payment when the stream is interrupted, so
// once the payment has started and the connection to LND is lost, it waits
// for the final state by tracking the payment instead of returning an error.
func receivePaymentResult(ctx context.Context, stream paymentUpdateStream, trackPayment trackPaymentFunc, retryDelay time.Duration) (*lnrpc.Payment, error) {
	paymentStarted := false
	for {
		payment, err := stream.Recv()
		if err != nil {
			if !paymentStarted || !isConnectionLostError(err) {
				return nil, err
			}
			logger.Logger.WithError(err).Warn("Lost LND payment stream, waiting for the payment result")
			return trackPaymentResult(ctx, trackPayment, retryDelay)
		}
		paymentStarted = true

		if payment.Status != lnrpc.Payment_IN_FLIGHT {
			return payment, nil
		}
	}
}

// trackPaymentResult tracks a payment until LND reports its final state,
// reconnecting until the context is cancelled.
func trackPaymentResult(ctx context.Context, trackPayment trackPaymentFunc, retryDelay time.Duration) (*lnrpc.Payment, error) {
	for {
		payment, err := receiveTrackedPaymentResult(ctx, trackPayment)
		if err != nil {
			if isPermanentTrackingError(err) {
				return nil, err
			}
			logger.Logger.WithError(err).Warn("Failed to track LND payment, retrying")

			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(retryDelay):
			}
			continue
		}
		return payment, nil
	}
}

func receiveTrackedPaymentResult(ctx context.Context, trackPayment trackPaymentFunc) (*lnrpc.Payment, error) {
	// release the stream when this attempt finishes
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	stream, err := trackPayment(streamCtx)
	if err != nil {
		return nil, err
	}
	for {
		payment, err := stream.Recv()
		if err != nil {
			return nil, err
		}

		if payment.Status != lnrpc.Payment_IN_FLIGHT {
			return payment, nil
		}
	}
}

// isPermanentTrackingError reports whether tracking a payment failed in a way
// that retrying cannot fix. Other errors are retried: LND also returns
// errors without a specific code while it is starting up.
func isPermanentTrackingError(err error) bool {
	switch status.Code(err) {
	case codes.NotFound, codes.PermissionDenied, codes.Unauthenticated, codes.InvalidArgument, codes.Unimplemented:
		return true
	default:
		return false
	}
}

// isConnectionLostError reports whether a stream error means the connection
// to LND was lost, rather than LND rejecting or failing the request.
func isConnectionLostError(err error) bool {
	return errors.Is(err, io.EOF) || status.Code(err) == codes.Unavailable
}

// paymentUpdateStream is the part of LND's payment update streams used here.
type paymentUpdateStream interface {
	Recv() (*lnrpc.Payment, error)
}

type trackPaymentFunc func(ctx context.Context) (paymentUpdateStream, error)

const trackPaymentRetryDelay = 5 * time.Second

func (svc *LNDService) MakeInvoice(ctx context.Context, amountMsat int64, description string, descriptionHash string, expiry int64, throughNodePubkey *string) (transaction *lnclient.Transaction, err error) {
	var descriptionHashBytes []byte

	if descriptionHash != "" {
		descriptionHashBytes, err = hex.DecodeString(descriptionHash)
		if err != nil || len(descriptionHashBytes) != 32 {
			if err == nil {
				err = errors.New("description hash must be 32 bytes hex")
			}
			logger.Logger.WithFields(logrus.Fields{
				"descriptionHash": descriptionHash,
			}).WithError(err).Error("Invalid description hash")
			return nil, err
		}
	}

	if expiry == 0 {
		expiry = lnclient.DEFAULT_INVOICE_EXPIRY
	}

	channels, err := svc.ListChannels(ctx)
	if err != nil {
		return nil, err
	}

	hasPublicChannels := false
	for _, channel := range channels {
		if channel.Active && channel.Public {
			hasPublicChannels = true
			break
		}
	}

	var hints []*lnrpc.RouteHint
	if !hasPublicChannels && throughNodePubkey != nil {
		channelsRes, err := svc.client.ListChannels(ctx, &lnrpc.ListChannelsRequest{
			PrivateOnly: true,
		})
		if err != nil {
			return nil, err
		}

		for _, channel := range channelsRes.Channels {
			if channel.RemotePubkey != *throughNodePubkey {
				continue
			}

			chanInfo, err := svc.client.GetChanInfo(ctx, &lnrpc.ChanInfoRequest{
				ChanId: channel.ChanId,
			})
			if err != nil {
				logger.Logger.WithFields(logrus.Fields{
					"channel_id": channel.ChanId,
				}).WithError(err).Error("Unable to get channel info")
				continue
			}

			var remotePolicy *lnrpc.RoutingPolicy
			if chanInfo.Node1Pub == channel.RemotePubkey {
				remotePolicy = chanInfo.Node1Policy
			} else {
				remotePolicy = chanInfo.Node2Policy
			}

			if remotePolicy == nil {
				logger.Logger.WithFields(logrus.Fields{
					"channel_id": channel.ChanId,
				}).WithError(err).Error("Remote channel policy does not exist")
				continue
			}

			channelId := chanInfo.ChannelId
			if channel.PeerScidAlias != 0 {
				channelId = channel.PeerScidAlias
			}

			hint := &lnrpc.RouteHint{
				HopHints: []*lnrpc.HopHint{
					{
						NodeId:                    channel.RemotePubkey,
						ChanId:                    channelId,
						FeeBaseMsat:               uint32(remotePolicy.FeeBaseMsat),
						FeeProportionalMillionths: uint32(remotePolicy.FeeRateMilliMsat),
						CltvExpiryDelta:           remotePolicy.TimeLockDelta,
					},
				},
			}

			hints = append(hints, hint)
			if len(hints) == 3 {
				// limit to 3 channels
				// NOTE: there is no check that the channels are online or have enough receiving capacity.
				break
			}
		}

		if len(hints) == 0 {
			return nil, errors.New("no channel found for given throughNodePubkey")
		}
	}

	addInvoiceRequest := &lnrpc.Invoice{
		ValueMsat:       amountMsat,
		Memo:            description,
		DescriptionHash: descriptionHashBytes,
		Expiry:          expiry,
		RouteHints:      hints,
		Private:         !hasPublicChannels, // use private channel hints in the invoice
	}

	resp, err := svc.client.AddInvoice(ctx, addInvoiceRequest)
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to create invoice")
		return nil, err
	}

	inv, err := svc.client.LookupInvoice(ctx, &lnrpc.PaymentHash{RHash: resp.RHash})
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to lookup invoice")
		return nil, err
	}

	transaction = lndInvoiceToTransaction(inv)
	return transaction, nil
}

func (svc *LNDService) MakeHoldInvoice(ctx context.Context, amountMsat int64, description string, descriptionHash string, expiry int64, paymentHash string, minCltvExpiryDelta *uint64) (transaction *lnclient.Transaction, err error) {
	var descriptionHashBytes []byte
	var paymentHashBytes []byte

	if descriptionHash != "" {
		descriptionHashBytes, err = hex.DecodeString(descriptionHash)
		if err != nil || len(descriptionHashBytes) != 32 {
			if err == nil {
				err = errors.New("description hash must be 32 bytes hex")
			}
			logger.Logger.WithFields(logrus.Fields{
				"descriptionHash": descriptionHash,
			}).WithError(err).Error("Invalid description hash")
			return nil, err
		}
	}

	paymentHashBytes, err = hex.DecodeString(paymentHash)
	if err != nil || len(paymentHashBytes) != 32 {
		if err == nil {
			err = errors.New("payment hash must be 32 bytes hex")
		}
		logger.Logger.WithFields(logrus.Fields{
			"paymentHash": paymentHash,
		}).WithError(err).Error("Invalid payment hash")
		return nil, err
	}

	if expiry == 0 {
		expiry = lnclient.DEFAULT_INVOICE_EXPIRY
	}

	channels, err := svc.ListChannels(ctx)
	if err != nil {
		return nil, err
	}

	hasPublicChannels := false
	for _, channel := range channels {
		if channel.Active && channel.Public {
			hasPublicChannels = true
		}
	}

	addInvoiceRequest := &invoicesrpc.AddHoldInvoiceRequest{
		ValueMsat:       amountMsat,
		Memo:            description,
		DescriptionHash: descriptionHashBytes,
		Expiry:          expiry,
		Private:         !hasPublicChannels,
		Hash:            paymentHashBytes,
	}
	if minCltvExpiryDelta != nil {
		addInvoiceRequest.CltvExpiry = *minCltvExpiryDelta
	}

	_, err = svc.client.AddHoldInvoice(ctx, addInvoiceRequest)
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to create hold invoice")
		return nil, err
	}

	// Start subscribing to updates for this specific hold invoice in a separate goroutine
	go svc.subscribeSingleInvoice(paymentHashBytes)
	logger.Logger.WithField("paymentHash", paymentHash).Info("Launched single invoice subscription goroutine")

	inv, err := svc.client.LookupInvoice(ctx, &lnrpc.PaymentHash{RHash: paymentHashBytes})
	if err != nil {
		logger.Logger.WithField("paymentHash", paymentHash).WithError(err).Error("Failed to lookup hold invoice after creation")
		return nil, err
	}

	transaction = lndInvoiceToTransaction(inv)
	return transaction, nil
}

func (svc *LNDService) SettleHoldInvoice(ctx context.Context, preimage string) (err error) {
	preimageBytes, err := hex.DecodeString(preimage)
	if err != nil || len(preimageBytes) != 32 {
		if err == nil {
			err = errors.New("preimage must be 32 bytes hex")
		}
		logger.Logger.WithFields(logrus.Fields{
			"preimage": preimage,
		}).WithError(err).Error("Invalid preimage")
		return err
	}

	_, err = svc.client.SettleInvoice(ctx, &invoicesrpc.SettleInvoiceMsg{
		Preimage: preimageBytes,
	})
	if err != nil {
		logger.Logger.WithFields(logrus.Fields{
			"preimage": preimage,
		}).WithError(err).Error("Failed to settle hold invoice")
		return err
	}
	return nil
}

func (svc *LNDService) CancelHoldInvoice(ctx context.Context, paymentHash string) (err error) {
	paymentHashBytes, err := hex.DecodeString(paymentHash)
	if err != nil || len(paymentHashBytes) != 32 {
		if err == nil {
			err = errors.New("payment hash must be 32 bytes hex")
		}
		logger.Logger.WithFields(logrus.Fields{
			"paymentHash": paymentHash,
		}).WithError(err).Error("Invalid payment hash")
		return err
	}

	_, err = svc.client.CancelInvoice(ctx, &invoicesrpc.CancelInvoiceMsg{
		PaymentHash: paymentHashBytes,
	})
	if err != nil {
		logger.Logger.WithFields(logrus.Fields{
			"paymentHash": paymentHash,
		}).WithError(err).Error("Failed to cancel hold invoice")
		return err
	}
	return nil
}

func (svc *LNDService) LookupInvoice(ctx context.Context, paymentHash string) (transaction *lnclient.Transaction, err error) {
	paymentHashBytes, err := hex.DecodeString(paymentHash)
	if err != nil || len(paymentHashBytes) != 32 {
		if err == nil {
			err = errors.New("payment hash must be 32 bytes hex")
		}
		logger.Logger.WithFields(logrus.Fields{
			"payment_hash": paymentHash,
		}).WithError(err).Error("Invalid payment hash")
		return nil, err
	}

	lndInvoice, err := svc.client.LookupInvoice(ctx, &lnrpc.PaymentHash{RHash: paymentHashBytes})
	if err != nil {
		logger.Logger.WithFields(logrus.Fields{
			"payment_hash": paymentHash,
		}).WithError(err).Error("Failed to lookup invoice")
		return nil, err
	}

	transaction = lndInvoiceToTransaction(lndInvoice)
	return transaction, nil
}

func (svc *LNDService) GetInfo(ctx context.Context) (info *lnclient.NodeInfo, err error) {
	return svc.nodeInfo, nil
}

func (svc *LNDService) ListChannels(ctx context.Context) ([]lnclient.Channel, error) {
	activeResp, err := svc.client.ListChannels(ctx, &lnrpc.ListChannelsRequest{})
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to fetch channels")
		return nil, err
	}
	pendingResp, err := svc.client.PendingChannels(ctx, &lnrpc.PendingChannelsRequest{})
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to fetch pending channels")
		return nil, err
	}

	nodeInfo, err := svc.client.GetInfo(ctx, &lnrpc.GetInfoRequest{})
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to fetch node info")
		return nil, err
	}

	// hardcoding required confirmations as there seems to be no way to get the number of required confirmations in LND
	var confirmationsRequired uint32 = 6
	// get recent transactions to check how many confirmations pending channel(s) have
	recentOnchainTransactions, err := svc.client.GetTransactions(ctx, &lnrpc.GetTransactionsRequest{
		StartHeight: int32(nodeInfo.BlockHeight - confirmationsRequired),
	})
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to fetch onchain transactions")
		return nil, err
	}

	channels := make([]lnclient.Channel, len(activeResp.Channels)+len(pendingResp.PendingOpenChannels))

	for i, lndChannel := range activeResp.Channels {
		channelPoint, err := svc.parseChannelPoint(lndChannel.ChannelPoint)
		if err != nil {
			return nil, err
		}

		// first 3 bytes of the channel ID are the block height
		channelOpeningBlockHeight := lndChannel.ChanId >> 40
		confirmations := nodeInfo.BlockHeight - uint32(channelOpeningBlockHeight) + 1

		var forwardingFeeBaseMsat uint32
		var forwardingFeeProportionalMillionths uint32
		if !lndChannel.Private {
			channelEdge, err := svc.client.GetChanInfo(ctx, &lnrpc.ChanInfoRequest{
				ChanId: lndChannel.ChanId,
			})
			if err != nil {
				return nil, err
			}

			var policy *lnrpc.RoutingPolicy
			if channelEdge.Node1Pub == nodeInfo.IdentityPubkey {
				policy = channelEdge.Node1Policy
			} else {
				policy = channelEdge.Node2Policy
			}
			if policy != nil {
				forwardingFeeBaseMsat = uint32(policy.FeeBaseMsat)
				forwardingFeeProportionalMillionths = uint32(policy.FeeRateMilliMsat)
			}
		}

		channels[i] = lnclient.Channel{
			InternalChannel:                 lndChannel,
			LocalBalanceMsat:                lndChannel.LocalBalance * 1000,
			LocalSpendableBalanceMsat:       int64(math.Max(float64((lndChannel.LocalBalance-int64(lndChannel.LocalConstraints.ChanReserveSat))*1000), float64(0))),
			RemoteBalanceMsat:               lndChannel.RemoteBalance * 1000,
			RemotePubkey:                    lndChannel.RemotePubkey,
			Id:                              strconv.FormatUint(lndChannel.ChanId, 10),
			Active:                          lndChannel.Active,
			Public:                          !lndChannel.Private,
			FundingTxId:                     channelPoint.GetFundingTxidStr(),
			FundingTxVout:                   channelPoint.GetOutputIndex(),
			Confirmations:                   &confirmations,
			ConfirmationsRequired:           &confirmationsRequired,
			UnspendablePunishmentReserveSat: lndChannel.LocalConstraints.ChanReserveSat,
			CounterpartyUnspendablePunishmentReserveSat: lndChannel.RemoteConstraints.ChanReserveSat,
			IsOutbound:                          lndChannel.Initiator,
			ForwardingFeeBaseMsat:               forwardingFeeBaseMsat,
			ForwardingFeeProportionalMillionths: forwardingFeeProportionalMillionths,
		}
	}

	for j, lndChannel := range pendingResp.PendingOpenChannels {
		channelPoint, err := svc.parseChannelPoint(lndChannel.Channel.ChannelPoint)
		if err != nil {
			return nil, err
		}
		fundingTxId := channelPoint.GetFundingTxidStr()

		var confirmations *uint32
		for _, t := range recentOnchainTransactions.Transactions {
			if t.TxHash == fundingTxId {
				confirmations32 := uint32(t.NumConfirmations)
				confirmations = &confirmations32
			}
		}

		channels[j+len(activeResp.Channels)] = lnclient.Channel{
			InternalChannel:       lndChannel,
			LocalBalanceMsat:      lndChannel.Channel.LocalBalance * 1000,
			RemoteBalanceMsat:     lndChannel.Channel.RemoteBalance * 1000,
			RemotePubkey:          lndChannel.Channel.RemoteNodePub,
			Public:                !lndChannel.Channel.Private,
			FundingTxId:           fundingTxId,
			Active:                false,
			Confirmations:         confirmations,
			ConfirmationsRequired: &confirmationsRequired,
		}
	}

	return channels, nil
}

func (svc *LNDService) parseChannelPoint(channelPointStr string) (*lnrpc.ChannelPoint, error) {
	channelPointParts := strings.Split(channelPointStr, ":")

	if len(channelPointParts) != 2 {
		logger.Logger.WithField("channel_point", channelPointStr).Error("Invalid channel point")
		return nil, errors.New("invalid channel point")
	}

	channelPoint := &lnrpc.ChannelPoint{}
	channelPoint.FundingTxid = &lnrpc.ChannelPoint_FundingTxidStr{
		FundingTxidStr: channelPointParts[0],
	}

	outputIndex, err := strconv.ParseUint(channelPointParts[1], 10, 32)
	if err != nil {
		logger.Logger.WithField("channel_point", channelPointStr).WithError(err).Error("Failed to parse channel point")
		return nil, err
	}
	channelPoint.OutputIndex = uint32(outputIndex)

	return channelPoint, nil
}

func (svc *LNDService) GetNodeConnectionInfo(ctx context.Context) (nodeConnectionInfo *lnclient.NodeConnectionInfo, err error) {
	pubkey := svc.GetPubkey()
	nodeConnectionInfo = &lnclient.NodeConnectionInfo{
		Pubkey: pubkey,
	}

	nodeInfo, err := svc.client.GetNodeInfo(ctx, &lnrpc.NodeInfoRequest{
		PubKey: pubkey,
	})
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to fetch node info")
		return nodeConnectionInfo, nil
	}

	addresses := nodeInfo.Node.Addresses
	if len(addresses) < 1 {
		logger.Logger.Error("No available listening addresses")
		return nodeConnectionInfo, nil
	}

	firstAddress := addresses[0]
	parts := strings.Split(firstAddress.Addr, ":")
	if len(parts) != 2 {
		logger.Logger.Error("Failed to fetch node address")
		return nodeConnectionInfo, nil
	}
	port, err := strconv.Atoi(parts[1])
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to fetch node port")
		return nodeConnectionInfo, nil
	}

	nodeConnectionInfo.Address = parts[0]
	nodeConnectionInfo.Port = port

	return nodeConnectionInfo, nil
}

func (svc *LNDService) ConnectPeer(ctx context.Context, connectPeerRequest *lnclient.ConnectPeerRequest) error {
	_, err := svc.client.ConnectPeer(ctx, &lnrpc.ConnectPeerRequest{
		Addr: &lnrpc.LightningAddress{
			Pubkey: connectPeerRequest.Pubkey,
			Host:   connectPeerRequest.Address + ":" + strconv.Itoa(int(connectPeerRequest.Port)),
		},
	})

	if grpcErr, ok := status.FromError(err); ok {
		if strings.HasPrefix(grpcErr.Message(), "already connected to peer") {
			return nil
		}
	}
	return err
}

func (svc *LNDService) OpenChannel(ctx context.Context, openChannelRequest *lnclient.OpenChannelRequest) (*lnclient.OpenChannelResponse, error) {
	peers, err := svc.ListPeers(ctx)
	if err != nil {
		return nil, errors.New("failed to list peers")
	}

	var foundPeer *lnclient.PeerDetails
	for _, peer := range peers {
		if peer.NodeId == openChannelRequest.Pubkey {

			foundPeer = &peer
			break
		}
	}

	if foundPeer == nil {
		return nil, errors.New("node is not peered yet")
	}

	logger.Logger.WithField("peer_id", foundPeer.NodeId).Info("Opening channel")

	nodePub, err := hex.DecodeString(openChannelRequest.Pubkey)
	if err != nil {
		return nil, errors.New("failed to decode pubkey")
	}

	channel, err := svc.client.OpenChannelSync(ctx, &lnrpc.OpenChannelRequest{
		NodePubkey:         nodePub,
		Private:            !openChannelRequest.Public,
		LocalFundingAmount: openChannelRequest.AmountSats,
		// set a super-high forwarding fee of 100K sats by default to disable unwanted routing
		BaseFee: 100_000_000,
	})
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to open channel")
		return nil, fmt.Errorf("failed to open channel with %s: %s", foundPeer.NodeId, err)
	}

	fundingTxidBytes := channel.GetFundingTxidBytes()

	// we get the funding transaction id bytes in reverse
	for i, j := 0, len(fundingTxidBytes)-1; i < j; i, j = i+1, j-1 {
		fundingTxidBytes[i], fundingTxidBytes[j] = fundingTxidBytes[j], fundingTxidBytes[i]
	}

	return &lnclient.OpenChannelResponse{
		FundingTxId: hex.EncodeToString(fundingTxidBytes),
	}, err
}

func (svc *LNDService) UpdateChannel(ctx context.Context, updateChannelRequest *lnclient.UpdateChannelRequest) error {
	logger.Logger.WithFields(logrus.Fields{
		"request": updateChannelRequest,
	}).Info("Updating Channel")

	chanId64, err := strconv.ParseUint(updateChannelRequest.ChannelId, 10, 64)
	if err != nil {
		logger.Logger.WithField("request", updateChannelRequest).Error("Failed to parse channel id")
		return err
	}

	channelEdge, err := svc.client.GetChanInfo(ctx, &lnrpc.ChanInfoRequest{
		ChanId: chanId64,
	})
	if err != nil {
		logger.Logger.WithField("request", updateChannelRequest).Error("Failed to fetch channel info")
		return err
	}

	channelPoint, err := svc.parseChannelPoint(channelEdge.ChanPoint)
	if err != nil {
		return err
	}

	var nodePolicy *lnrpc.RoutingPolicy
	switch svc.GetPubkey() {
	case channelEdge.Node1Pub:
		nodePolicy = channelEdge.Node1Policy
	case channelEdge.Node2Pub:
		nodePolicy = channelEdge.Node2Policy
	}
	if nodePolicy == nil {
		logger.Logger.WithField("request", updateChannelRequest).Error("Failed to find our routing policy for the channel")
		return errors.New("no routing policy found for our side of the channel")
	}

	_, err = svc.client.UpdateChannel(ctx, &lnrpc.PolicyUpdateRequest{
		Scope: &lnrpc.PolicyUpdateRequest_ChanPoint{
			ChanPoint: channelPoint,
		},
		BaseFeeMsat:   int64(updateChannelRequest.ForwardingFeeBaseMsat),
		FeeRatePpm:    updateChannelRequest.ForwardingFeeProportionalMillionths,
		TimeLockDelta: nodePolicy.TimeLockDelta,
		MaxHtlcMsat:   nodePolicy.MaxHtlcMsat,
	})
	if err != nil {
		logger.Logger.WithField("request", updateChannelRequest).WithError(err).Error("Failed to update channel")
		return err
	}

	return nil
}

func (svc *LNDService) CloseChannel(ctx context.Context, closeChannelRequest *lnclient.CloseChannelRequest) error {
	logger.Logger.WithFields(logrus.Fields{
		"request": closeChannelRequest,
	}).Info("Closing Channel")

	resp, err := svc.client.ListChannels(ctx, &lnrpc.ListChannelsRequest{})
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to fetch channels")
		return err
	}

	var foundChannel *lnrpc.Channel
	for _, channel := range resp.Channels {
		if strconv.FormatUint(channel.ChanId, 10) == closeChannelRequest.ChannelId {

			foundChannel = channel
			break
		}
	}

	if foundChannel == nil {
		logger.Logger.WithField("request", closeChannelRequest).Error("Failed to find channel to close")
		return errors.New("no channel exists with the given id")
	}

	channelPoint, err := svc.parseChannelPoint(foundChannel.ChannelPoint)
	if err != nil {
		return err
	}

	stream, err := svc.client.CloseChannel(ctx, &lnrpc.CloseChannelRequest{
		ChannelPoint: channelPoint,
		Force:        closeChannelRequest.Force,
	})
	if err != nil {
		logger.Logger.WithField("request", closeChannelRequest).WithError(err).Error("Failed to close channel")
		return err
	}

	for {
		resp, err := stream.Recv()
		if err != nil {
			return err
		}

		switch update := resp.Update.(type) {
		case *lnrpc.CloseStatusUpdate_ClosePending:
			closingHash := update.ClosePending.Txid
			txid, err := chainhash.NewHash(closingHash)
			if err != nil {
				return err
			}
			logger.Logger.WithFields(logrus.Fields{
				"closingTxid": txid.String(),
			}).Info("Channel close pending")
			// TODO: return the closing tx id or fire an event
			return nil
		}
	}
}

func (svc *LNDService) GetNewOnchainAddress(ctx context.Context) (string, error) {
	resp, err := svc.client.NewAddress(ctx, &lnrpc.NewAddressRequest{
		Type: lnrpc.AddressType_WITNESS_PUBKEY_HASH,
	})
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to generate onchain address")
		return "", err
	}
	return resp.Address, nil
}

func (svc *LNDService) GetUnusedOnchainAddress(ctx context.Context) (string, error) {
	resp, err := svc.client.NewAddress(ctx, &lnrpc.NewAddressRequest{
		Type: lnrpc.AddressType_UNUSED_WITNESS_PUBKEY_HASH,
	})
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to get unused onchain address")
		return "", err
	}
	return resp.Address, nil
}

func (svc *LNDService) GetOnchainBalance(ctx context.Context) (*lnclient.OnchainBalanceResponse, error) {
	balances, err := svc.client.WalletBalance(ctx, &lnrpc.WalletBalanceRequest{})
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to fetch wallet balance")
		return nil, err
	}
	pendingChannels, err := svc.client.PendingChannels(ctx, &lnrpc.PendingChannelsRequest{})
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to list pending channels")
		return nil, err
	}
	pendingBalancesFromChannelClosures := uint64(0)
	pendingBalancesDetails := []lnclient.PendingBalanceDetails{}
	for _, closingChannel := range pendingChannels.WaitingCloseChannels {
		pendingBalancesFromChannelClosures += uint64(closingChannel.LimboBalance)
		if closingChannel.Channel != nil {
			channelPoint, err := svc.parseChannelPoint(closingChannel.Channel.ChannelPoint)
			if err != nil {
				return nil, err
			}
			pendingBalancesDetails = append(pendingBalancesDetails, lnclient.PendingBalanceDetails{
				NodeId:        closingChannel.Channel.RemoteNodePub,
				AmountSat:     uint64(closingChannel.LimboBalance),
				FundingTxId:   channelPoint.GetFundingTxidStr(),
				FundingTxVout: channelPoint.GetOutputIndex(),
			})
		}
	}
	logger.Logger.WithFields(logrus.Fields{
		"balances": balances,
	}).Debug("Listed Balances")
	return &lnclient.OnchainBalanceResponse{
		SpendableSat:                          int64(balances.ConfirmedBalance),
		TotalSat:                              int64(balances.TotalBalance),
		ReservedSat:                           int64(balances.ReservedBalanceAnchorChan),
		PendingBalancesFromChannelClosuresSat: pendingBalancesFromChannelClosures,
		PendingBalancesDetails:                pendingBalancesDetails,
		PendingSweepBalancesDetails:           []lnclient.PendingBalanceDetails{},
		InternalBalances: map[string]interface{}{
			"balances":         balances,
			"pending_channels": pendingChannels,
		},
	}, nil
}

func (svc *LNDService) RedeemOnchainFunds(ctx context.Context, toAddress string, amountSat uint64, feeRate *uint64, sendAll bool) (txId string, err error) {
	sendCoinsRequest := &lnrpc.SendCoinsRequest{
		Addr:    toAddress,
		SendAll: sendAll,
		Amount:  int64(amountSat),
	}

	if feeRate != nil {
		sendCoinsRequest.SatPerVbyte = *feeRate
	} else {
		sendCoinsRequest.TargetConf = 1
	}

	resp, err := svc.client.SendCoins(ctx, sendCoinsRequest)
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to send onchain funds")
		return "", err
	}
	return resp.Txid, nil
}

func (svc *LNDService) ResetRouter(key string) error {
	return nil
}

func (svc *LNDService) SignMessage(ctx context.Context, message string) (string, error) {
	resp, err := svc.client.SignMessage(ctx, &lnrpc.SignMessageRequest{Msg: []byte(message)})
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to sign message")
		return "", err
	}

	return resp.Signature, nil
}

func (svc *LNDService) ListPeers(ctx context.Context) ([]lnclient.PeerDetails, error) {
	resp, err := svc.client.ListPeers(ctx, &lnrpc.ListPeersRequest{})
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to list peers")
		return nil, err
	}
	ret := make([]lnclient.PeerDetails, 0, len(resp.Peers))
	for _, peer := range resp.Peers {
		ret = append(ret, lnclient.PeerDetails{
			NodeId:      peer.PubKey,
			Address:     peer.Address,
			IsPersisted: true,
			IsConnected: true,
		})
	}
	return ret, nil
}

func (svc *LNDService) GetNetworkGraph(ctx context.Context, nodeIds []string) (lnclient.NetworkGraphResponse, error) {
	graph, err := svc.client.DescribeGraph(ctx, &lnrpc.ChannelGraphRequest{})
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to fetch network graph")
		return "", err
	}

	type NodeInfoWithId struct {
		Node   *lnrpc.LightningNode `json:"node"`
		NodeId string               `json:"nodeId"`
	}

	nodes := []NodeInfoWithId{}
	channels := []*lnrpc.ChannelEdge{}

	for _, node := range graph.Nodes {
		if slices.Contains(nodeIds, node.PubKey) {
			nodes = append(nodes, NodeInfoWithId{
				Node:   node,
				NodeId: node.PubKey,
			})
		}
	}

	for _, edge := range graph.Edges {
		if slices.Contains(nodeIds, edge.Node1Pub) || slices.Contains(nodeIds, edge.Node2Pub) {
			channels = append(channels, edge)
		}
	}

	networkGraph := map[string]interface{}{
		"nodes":    nodes,
		"channels": channels,
	}
	return networkGraph, nil
}

func (svc *LNDService) GetLogOutput(ctx context.Context, maxLen int) ([]byte, error) {
	resp, err := svc.client.GetDebugInfo(ctx, &lnrpc.GetDebugInfoRequest{})
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to fetch debug info")
		return nil, err
	}
	jsonBytes, err := json.MarshalIndent(resp.Log, "", "")
	if err != nil {
		return nil, err
	}

	jsonLength := len(jsonBytes)
	start := jsonLength - maxLen
	if maxLen == 0 || start < 0 {
		start = 0
	}
	slicedBytes := jsonBytes[start:]

	return slicedBytes, nil
}

func (svc *LNDService) GetBalances(ctx context.Context, includeInactiveChannels bool) (*lnclient.BalancesResponse, error) {
	onchainBalance, err := svc.GetOnchainBalance(ctx)
	if err != nil {
		return nil, err
	}

	var totalReceivable int64 = 0
	var totalSpendable int64 = 0
	var nextMaxReceivable int64 = 0
	var nextMaxSpendable int64 = 0
	var nextMaxReceivableMPP int64 = 0
	var nextMaxSpendableMPP int64 = 0

	resp, err := svc.client.ListChannels(ctx, &lnrpc.ListChannelsRequest{})
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to fetch channels")
		return nil, err
	}

	for _, channel := range resp.Channels {
		// Unnecessary since ListChannels only returns active channels
		if channel.Active || includeInactiveChannels {
			channelSpendable := max(channel.LocalBalance*1000-int64(channel.LocalConstraints.ChanReserveSat*1000), 0)
			channelReceivable := max(channel.RemoteBalance*1000-int64(channel.RemoteConstraints.ChanReserveSat*1000), 0)

			// spending or receiving amount may be constrained by channel configuration (e.g. ACINQ does this)
			channelConstrainedSpendable := min(channelSpendable, int64(channel.RemoteConstraints.MaxPendingAmtMsat))
			channelConstrainedReceivable := min(channelReceivable, int64(channel.LocalConstraints.MaxPendingAmtMsat))

			nextMaxSpendable = max(nextMaxSpendable, channelConstrainedSpendable)
			nextMaxReceivable = max(nextMaxReceivable, channelConstrainedReceivable)

			nextMaxSpendableMPP += channelConstrainedSpendable
			nextMaxReceivableMPP += channelConstrainedReceivable

			// these are what the wallet can send and receive, but not necessarily in one go
			totalSpendable += channelSpendable
			totalReceivable += channelReceivable
		}
	}

	return &lnclient.BalancesResponse{
		Onchain: *onchainBalance,
		Lightning: lnclient.LightningBalanceResponse{
			TotalSpendableMsat:       totalSpendable,
			TotalReceivableMsat:      totalReceivable,
			NextMaxSpendableMsat:     nextMaxSpendable,
			NextMaxReceivableMsat:    nextMaxReceivable,
			NextMaxSpendableMPPMsat:  nextMaxSpendableMPP,
			NextMaxReceivableMPPMsat: nextMaxReceivableMPP,
		},
	}, nil
}

func (svc *LNDService) GetStorageDir() (string, error) {
	return "", nil
}

func (svc *LNDService) GetNodeStatus(ctx context.Context) (nodeStatus *lnclient.NodeStatus, err error) {
	info, err := svc.GetInfo(ctx)
	if err != nil {
		return nil, err
	}
	nodeInfo, err := svc.client.GetNodeInfo(ctx, &lnrpc.NodeInfoRequest{
		PubKey: svc.GetPubkey(),
	})
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to fetch node info")
		return nil, err
	}
	state, err := svc.client.GetState(ctx, &lnrpc.GetStateRequest{})
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to fetch wallet state")
		return nil, err
	}
	return &lnclient.NodeStatus{
		IsReady: true, // Assuming that, if GetNodeInfo() succeeds, the node is online and accessible.
		InternalNodeStatus: map[string]interface{}{
			"info":         info,
			"node_info":    nodeInfo,
			"wallet_state": state.GetState().String(),
		},
	}, nil
}

func (svc *LNDService) DisconnectPeer(ctx context.Context, peerId string) error {
	_, err := svc.client.DisconnectPeer(ctx, &lnrpc.DisconnectPeerRequest{PubKey: peerId})
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to disconnect peer")
		return err
	}

	return nil
}

func (svc *LNDService) UpdateLastWalletSyncRequest() {}

func (svc *LNDService) GetSupportedNIP47Methods() []string {
	return []string{
		models.PAY_INVOICE_METHOD,
		models.PAY_KEYSEND_METHOD,
		models.GET_BALANCE_METHOD,
		models.GET_BUDGET_METHOD,
		models.GET_INFO_METHOD,
		models.MAKE_INVOICE_METHOD,
		models.LOOKUP_INVOICE_METHOD,
		models.LIST_TRANSACTIONS_METHOD,
		models.MULTI_PAY_INVOICE_METHOD,
		models.MULTI_PAY_KEYSEND_METHOD,
		models.SIGN_MESSAGE_METHOD,
		models.MAKE_HOLD_INVOICE_METHOD,
		models.SETTLE_HOLD_INVOICE_METHOD,
		models.CANCEL_HOLD_INVOICE_METHOD,
	}
}

func (svc *LNDService) GetSupportedNIP47NotificationTypes() []string {
	return []string{notifications.PAYMENT_RECEIVED_NOTIFICATION, notifications.PAYMENT_SENT_NOTIFICATION, notifications.HOLD_INVOICE_ACCEPTED_NOTIFICATION}
}

func (svc *LNDService) GetPubkey() string {
	return svc.nodeInfo.Pubkey
}

func fetchNodeInfo(ctx context.Context, client *wrapper.LNDWrapper) (*lnclient.NodeInfo, error) {
	resp, err := client.GetInfo(ctx, &lnrpc.GetInfoRequest{})
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to fetch node info")
		return nil, err
	}
	network := resp.Chains[0].Network
	if network == "mainnet" {
		network = "bitcoin"
	}
	return &lnclient.NodeInfo{
		Alias:       resp.Alias,
		Color:       resp.Color,
		Pubkey:      resp.IdentityPubkey,
		Network:     network,
		BlockHeight: resp.BlockHeight,
		BlockHash:   resp.BlockHash,
	}, nil
}

func lndPaymentToTransaction(payment *lnrpc.Payment) (*lnclient.Transaction, error) {
	var expiresAt *int64
	var description string
	var descriptionHash string
	if payment.PaymentRequest != "" {
		paymentRequest, err := decodepay.Decodepay(strings.ToLower(payment.PaymentRequest))
		if err != nil {
			logger.Logger.WithFields(logrus.Fields{
				"bolt11": payment.PaymentRequest,
			}).WithError(err).Error("Failed to decode bolt11 invoice")
			return nil, err
		}
		expiresAtUnix := time.UnixMilli(int64(paymentRequest.CreatedAt) * 1000).Add(time.Duration(paymentRequest.Expiry) * time.Second).Unix()
		expiresAt = &expiresAtUnix
		description = paymentRequest.Description
		descriptionHash = paymentRequest.DescriptionHash
	}

	var settledAt *int64
	if payment.Status == lnrpc.Payment_SUCCEEDED {
		// FIXME: how to get the actual settled at time?
		settledAtUnix := time.Unix(0, payment.CreationTimeNs).Unix()
		settledAt = &settledAtUnix
	}

	return &lnclient.Transaction{
		Type:            "outgoing",
		Invoice:         payment.PaymentRequest,
		Preimage:        payment.PaymentPreimage,
		PaymentHash:     payment.PaymentHash,
		AmountMsat:      payment.ValueMsat,
		FeesPaidMsat:    payment.FeeMsat,
		CreatedAt:       time.Unix(0, payment.CreationTimeNs).Unix(),
		Description:     description,
		DescriptionHash: descriptionHash,
		ExpiresAt:       expiresAt,
		SettledAt:       settledAt,
		// TODO: Metadata:  (e.g. keysend),
	}, nil
}

func lndInvoiceToTransaction(invoice *lnrpc.Invoice) *lnclient.Transaction {
	var settledAt *int64
	preimage := hex.EncodeToString(invoice.RPreimage)
	metadata := map[string]interface{}{}

	if invoice.State == lnrpc.Invoice_SETTLED {
		settledAt = &invoice.SettleDate
	}
	var expiresAt *int64
	if invoice.Expiry > 0 {
		expiresAtUnix := invoice.CreationDate + invoice.Expiry
		expiresAt = &expiresAtUnix
	}

	if invoice.IsKeysend {
		tlvRecords := []lnclient.TLVRecord{}
		for _, htlc := range invoice.Htlcs {
			for key, value := range htlc.CustomRecords {
				tlvRecords = append(tlvRecords, lnclient.TLVRecord{
					Type:  key,
					Value: hex.EncodeToString(value),
				})
			}
		}
		metadata["tlv_records"] = tlvRecords
	}

	return &lnclient.Transaction{
		Type:            "incoming",
		Invoice:         invoice.PaymentRequest,
		Description:     invoice.Memo,
		DescriptionHash: hex.EncodeToString(invoice.DescriptionHash),
		Preimage:        preimage,
		PaymentHash:     hex.EncodeToString(invoice.RHash),
		AmountMsat:      invoice.ValueMsat,
		CreatedAt:       invoice.CreationDate,
		SettledAt:       settledAt,
		ExpiresAt:       expiresAt,
		Metadata:        metadata,
		IsKeysend:       invoice.IsKeysend,
	}
}

func (svc *LNDService) GetCustomNodeCommandDefinitions() []lnclient.CustomNodeCommandDef {
	return nil
}

func (svc *LNDService) ExecuteCustomNodeCommand(ctx context.Context, command *lnclient.CustomNodeCommandRequest) (*lnclient.CustomNodeCommandResponse, error) {
	return nil, nil
}

func (svc *LNDService) MakeOffer(ctx context.Context, description string) (string, error) {
	return "", errors.New("not supported")
}

func (svc *LNDService) ListOnchainTransactions(ctx context.Context) ([]lnclient.OnchainTransaction, error) {
	resp, err := svc.client.GetTransactions(ctx, &lnrpc.GetTransactionsRequest{})
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to get onchain transactions")
		return nil, err
	}

	transactions := []lnclient.OnchainTransaction{}
	for _, tx := range resp.Transactions {
		state := "unconfirmed"
		if tx.NumConfirmations > 0 {
			state = "confirmed"
		}

		amountSat := tx.Amount
		txType := "incoming"
		if tx.Amount < 0 {
			amountSat = -amountSat
			txType = "outgoing"
		}

		transactions = append(transactions, lnclient.OnchainTransaction{
			AmountSat:        uint64(amountSat),
			CreatedAt:        uint64(tx.TimeStamp),
			State:            state,
			Type:             txType,
			NumConfirmations: uint32(tx.NumConfirmations),
			TxId:             tx.TxHash,
		})
	}
	sort.SliceStable(transactions, func(i, j int) bool {
		return transactions[i].CreatedAt > transactions[j].CreatedAt
	})
	return transactions, nil
}
