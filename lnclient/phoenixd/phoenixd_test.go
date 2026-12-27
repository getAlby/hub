package phoenixd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/getAlby/hub/logger"
)

const testInvoice = "lntbs1230n1pnkqautdqyw3jsnp4q09a0z84kg4a2m38zjllw43h953fx5zvqe8qxfgw694ymkq26u8zcpp5yvnh6hsnlnj4xnuh2trzlnunx732dv8ta2wjr75pdfxf6p2vlyassp5hyeg97a3ft5u769kjwsn7p0e85h79pzz8kladmnqhpcypz2uawjs9qyysgqcqpcxq8zals8sq9yeg2pa9eywkgj50cyzxd5elatujuc0c0wh6j9nat5mn34pgk8u9ufpgs99tw9ldlfk42cqlkr48au3lmuh09269prg4qkggh4a8cyqpfl0y6j"
const testPaymentHash = "23277d5e13fce5534f9752c62fcf9337a2a6b0ebea9d21fa816a4c9d054cf93b"
const testPreimage = "0101010101010101010101010101010101010101010101010101010101010101"

func shortenTimeouts(t *testing.T) {
	t.Helper()
	prevPayInvoiceTimeout := payInvoiceTimeout
	prevPollInterval := outgoingPaymentPollInterval
	prevNotFoundTimeout := outgoingPaymentNotFoundTimeout
	payInvoiceTimeout = 100 * time.Millisecond
	outgoingPaymentPollInterval = 10 * time.Millisecond
	outgoingPaymentNotFoundTimeout = 200 * time.Millisecond
	t.Cleanup(func() {
		payInvoiceTimeout = prevPayInvoiceTimeout
		outgoingPaymentPollInterval = prevPollInterval
		outgoingPaymentNotFoundTimeout = prevNotFoundTimeout
	})
}

func newTestService(t *testing.T, mux *http.ServeMux) *PhoenixService {
	t.Helper()
	logger.Init("4")
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return &PhoenixService{ctx: context.Background(), Address: server.URL}
}

// payInvoiceThatOutlivesTimeout simulates phoenixd still paying (e.g. the
// recipient holds the HTLC) after the hub's HTTP request has timed out.
func payInvoiceThatOutlivesTimeout(w http.ResponseWriter, r *http.Request) {
	select {
	case <-r.Context().Done():
	case <-time.After(time.Second):
	}
}

func writeJSON(t *testing.T, w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	require.NoError(t, json.NewEncoder(w).Encode(v))
}

func TestSendPaymentSync_Success(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /payinvoice", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, map[string]any{
			"recipientAmountSat": 123,
			"routingFeeSat":      2,
			"paymentId":          "id",
			"paymentHash":        testPaymentHash,
			"paymentPreimage":    testPreimage,
		})
	})
	svc := newTestService(t, mux)

	res, err := svc.SendPaymentSync(testInvoice, nil)
	require.NoError(t, err)
	assert.Equal(t, testPreimage, res.Preimage)
	assert.Equal(t, uint64(2000), res.FeeMsat)
}

func TestSendPaymentSync_PaymentFailedBody(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /payinvoice", func(w http.ResponseWriter, r *http.Request) {
		// phoenixd returns HTTP 200 when a payment fails
		writeJSON(t, w, map[string]any{
			"type":        "payment_failed",
			"paymentHash": testPaymentHash,
			"reason":      "no route to recipient",
		})
	})
	svc := newTestService(t, mux)

	res, err := svc.SendPaymentSync(testInvoice, nil)
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Contains(t, err.Error(), "no route to recipient")
}

func TestSendPaymentSync_TimeoutThenPaid(t *testing.T) {
	shortenTimeouts(t)
	var lookups atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /payinvoice", payInvoiceThatOutlivesTimeout)
	mux.HandleFunc("GET /payments/outgoingbyhash/{paymentHash}", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, testPaymentHash, r.PathValue("paymentHash"))
		payment := map[string]any{
			"subType":     "lightning",
			"paymentHash": testPaymentHash,
			"invoice":     testInvoice,
			"isPaid":      false,
			"sent":        125,
			"fees":        2000,
			"createdAt":   1700000000000,
		}
		// still in flight for the first lookups
		if lookups.Add(1) >= 3 {
			payment["isPaid"] = true
			payment["preimage"] = testPreimage
			payment["completedAt"] = 1700000001000
		}
		writeJSON(t, w, payment)
	})
	svc := newTestService(t, mux)

	res, err := svc.SendPaymentSync(testInvoice, nil)
	require.NoError(t, err)
	assert.Equal(t, testPreimage, res.Preimage)
	assert.Equal(t, uint64(2000), res.FeeMsat)
	assert.GreaterOrEqual(t, lookups.Load(), int32(3))
}

func TestSendPaymentSync_TimeoutThenFailed(t *testing.T) {
	shortenTimeouts(t)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /payinvoice", payInvoiceThatOutlivesTimeout)
	mux.HandleFunc("GET /payments/outgoingbyhash/{paymentHash}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, map[string]any{
			"subType":     "lightning",
			"paymentHash": testPaymentHash,
			"invoice":     testInvoice,
			"isPaid":      false,
			"sent":        0,
			"fees":        0,
			"completedAt": 1700000001000,
			"createdAt":   1700000000000,
		})
	})
	svc := newTestService(t, mux)

	res, err := svc.SendPaymentSync(testInvoice, nil)
	require.Error(t, err)
	assert.Nil(t, res)
}

func TestSendPaymentSync_TimeoutAndPaymentUnknown(t *testing.T) {
	shortenTimeouts(t)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /payinvoice", payInvoiceThatOutlivesTimeout)
	mux.HandleFunc("GET /payments/outgoingbyhash/{paymentHash}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	svc := newTestService(t, mux)

	res, err := svc.SendPaymentSync(testInvoice, nil)
	require.Error(t, err)
	assert.Nil(t, res)
}

func TestSendPaymentSync_TimeoutStopsWaitingOnShutdown(t *testing.T) {
	shortenTimeouts(t)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /payinvoice", payInvoiceThatOutlivesTimeout)
	mux.HandleFunc("GET /payments/outgoingbyhash/{paymentHash}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, map[string]any{
			"subType":     "lightning",
			"paymentHash": testPaymentHash,
			"invoice":     testInvoice,
			"isPaid":      false,
			"createdAt":   1700000000000,
		})
	})
	svc := newTestService(t, mux)
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	svc.ctx = ctx

	res, err := svc.SendPaymentSync(testInvoice, nil)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Nil(t, res)
}

func TestLookupInvoice_FailedOutgoingPaymentIsNotSettled(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /payments/incoming/{paymentHash}", func(w http.ResponseWriter, r *http.Request) {
		// phoenixd answers 204 when it has no incoming payment for the hash
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /payments/outgoingbyhash/{paymentHash}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, map[string]any{
			"subType":     "lightning",
			"paymentHash": testPaymentHash,
			"invoice":     testInvoice,
			"isPaid":      false,
			"completedAt": 1700000001000,
			"createdAt":   1700000000000,
		})
	})
	svc := newTestService(t, mux)

	tx, err := svc.LookupInvoice(context.Background(), testPaymentHash)
	require.NoError(t, err)
	assert.Equal(t, "outgoing", tx.Type)
	assert.Nil(t, tx.SettledAt)
}

func TestLookupInvoice_PaidOutgoingPaymentIsSettled(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /payments/incoming/{paymentHash}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /payments/outgoingbyhash/{paymentHash}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, map[string]any{
			"subType":     "lightning",
			"paymentHash": testPaymentHash,
			"preimage":    testPreimage,
			"invoice":     testInvoice,
			"isPaid":      true,
			"sent":        125,
			"fees":        2000,
			"completedAt": 1700000001000,
			"createdAt":   1700000000000,
		})
	})
	svc := newTestService(t, mux)

	tx, err := svc.LookupInvoice(context.Background(), testPaymentHash)
	require.NoError(t, err)
	assert.Equal(t, "outgoing", tx.Type)
	require.NotNil(t, tx.SettledAt)
	assert.Equal(t, testPreimage, tx.Preimage)
}

func TestLookupInvoice_IncomingPaymentFeesAreMillisats(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /payments/incoming/{paymentHash}", func(w http.ResponseWriter, r *http.Request) {
		// phoenixd returns "fees" in millisats, e.g. a 1234 sat + 567 msat liquidity fee
		writeJSON(t, w, map[string]any{
			"subType":     "lightning",
			"paymentHash": testPaymentHash,
			"preimage":    testPreimage,
			"invoice":     testInvoice,
			"isPaid":      true,
			"receivedSat": 123,
			"fees":        1234567,
			"completedAt": 1700000001000,
			"createdAt":   1700000000000,
		})
	})
	svc := newTestService(t, mux)

	tx, err := svc.LookupInvoice(context.Background(), testPaymentHash)
	require.NoError(t, err)
	assert.Equal(t, "incoming", tx.Type)
	assert.Equal(t, int64(1234567), tx.FeesPaidMsat)
}

func TestMakeInvoiceDescription(t *testing.T) {
	logger.Init(strconv.Itoa(int(logrus.DebugLevel)))

	const metadata = `[["text/plain", "Payment to alice@example.com"]]`
	const metadataHash = "37210a0997d1fa8c10688662422a56e9a10676575078e4994ffec149d46581bf"

	tests := []struct {
		name            string
		description     string
		descriptionHash string
		expected        url.Values
	}{
		{
			name:        "description only",
			description: "coffee",
			expected:    url.Values{"description": {"coffee"}},
		},
		{
			name:            "description hash only",
			descriptionHash: metadataHash,
			expected:        url.Values{"descriptionHash": {metadataHash}},
		},
		{
			// LNURL-pay: NIP-47 clients may send the metadata along with its hash
			name:            "description hash takes precedence over description",
			description:     metadata,
			descriptionHash: metadataHash,
			expected:        url.Values{"descriptionHash": {metadataHash}},
		},
		{
			name:     "neither",
			expected: url.Values{"description": {"invoice"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var form url.Values
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/createinvoice", r.URL.Path)
				assert.NoError(t, r.ParseForm())
				form = r.PostForm
				// only the request is under test, so stop before the invoice lookup
				w.WriteHeader(http.StatusBadRequest)
			}))
			defer server.Close()

			svc := &PhoenixService{Address: server.URL}
			_, err := svc.MakeInvoice(context.Background(), 1000, tt.description, tt.descriptionHash, 0, nil)
			require.Error(t, err)

			for _, key := range []string{"description", "descriptionHash"} {
				assert.Equal(t, tt.expected[key], form[key], key)
			}
		})
	}
}
