package phoenixd

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/getAlby/hub/logger"
)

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
