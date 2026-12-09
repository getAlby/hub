package phoenixd

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/logger"
)

func TestMakeInvoiceExpiry(t *testing.T) {
	logger.Init(strconv.Itoa(int(logrus.DebugLevel)))

	tests := []struct {
		name     string
		expiry   int64
		expected int64
	}{
		{name: "not set", expiry: 0, expected: lnclient.DEFAULT_INVOICE_EXPIRY},
		{name: "negative", expiry: -1, expected: lnclient.DEFAULT_INVOICE_EXPIRY},
		{name: "custom", expiry: 600, expected: 600},
		{name: "maximum", expiry: maxInvoiceExpiry, expected: maxInvoiceExpiry},
		{name: "above maximum", expiry: maxInvoiceExpiry + 1, expected: maxInvoiceExpiry},
		{name: "would overflow a duration", expiry: math.MaxInt64, expected: maxInvoiceExpiry},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var expirySeconds string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/createinvoice", r.URL.Path)
				expirySeconds = r.PostFormValue("expirySeconds")
				// only the request is under test, so stop before the invoice lookup
				w.WriteHeader(http.StatusBadRequest)
			}))
			defer server.Close()

			svc := &PhoenixService{Address: server.URL}
			_, err := svc.MakeInvoice(context.Background(), 1000, "test", "", tt.expiry, nil)
			require.Error(t, err)

			assert.Equal(t, strconv.FormatInt(tt.expected, 10), expirySeconds)
		})
	}
}
