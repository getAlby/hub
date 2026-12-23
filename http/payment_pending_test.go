package http

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/getAlby/hub/constants"
	"github.com/getAlby/hub/db"
	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/service"
	"github.com/getAlby/hub/tests"
	"github.com/getAlby/hub/tests/mocks"
	"github.com/getAlby/hub/transactions"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newPaymentTestServer(t *testing.T) (*echo.Echo, *tests.MockLn, *tests.TestService) {
	tsvc, err := tests.CreateTestService(t)
	require.NoError(t, err)
	t.Cleanup(tsvc.Remove)

	mockLn := tsvc.LNClient.(*tests.MockLn)
	mockLn.SupportsBolt12 = true

	mockSvc := mocks.NewMockService(t)
	mockSvc.On("GetLNClient").Return(mockLn).Maybe()
	mockSvc.On("GetTransactionsService").Return(transactions.NewTransactionsService(tsvc.DB, tsvc.EventPublisher)).Maybe()
	mockSvc.On("GetDB").Return(tsvc.DB).Maybe()
	mockSvc.On("GetConfig").Return(tsvc.Cfg).Maybe()
	mockSvc.On("GetKeys").Return(tsvc.Keys).Maybe()
	mockSvc.On("GetAlbySvc").Return(mocks.NewMockAlbyService(t)).Maybe()
	mockSvc.On("GetAlbyOAuthSvc").Return(mocks.NewMockAlbyOAuthService(t)).Maybe()

	var svc service.Service = mockSvc
	httpSvc := NewHttpService(svc, tsvc.EventPublisher)
	e := echo.New()
	e.POST("/api/payments/:invoice", httpSvc.sendPaymentHandler)
	return e, mockLn, tsvc
}

func postPayment(e *echo.Echo, paymentRequest string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/payments/"+paymentRequest, strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func TestSendPaymentHandler_PendingBolt12OfferReturnsPendingNotError(t *testing.T) {
	e, mockLn, tsvc := newPaymentTestServer(t)
	amountMsat := uint64(123_000)
	mockLn.MockOfferInfo = &lnclient.OfferInfo{AmountMsat: &amountMsat, Description: "pending offer"}
	mockLn.PayOfferResponses = []*lnclient.PayOfferResponse{{PaymentHash: strings.Repeat("cd", 32)}}
	mockLn.PayOfferErrors = []error{fmt.Errorf("%w: timeout", lnclient.ErrPaymentPending)}

	rec := postPayment(e, "lno1pendingoffer")

	assert.Equal(t, http.StatusAccepted, rec.Code)
	var body PendingPaymentResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "pending", body.State)
	assert.Contains(t, body.Message, "pending")

	var stored db.Transaction
	require.NoError(t, tsvc.DB.First(&stored).Error)
	assert.Equal(t, constants.TRANSACTION_STATE_PENDING, stored.State)
}

func TestSendPaymentHandler_FailedBolt12OfferStillReturnsError(t *testing.T) {
	e, mockLn, _ := newPaymentTestServer(t)
	amountMsat := uint64(123_000)
	mockLn.MockOfferInfo = &lnclient.OfferInfo{AmountMsat: &amountMsat, Description: "failing offer"}
	mockLn.PayOfferResponses = []*lnclient.PayOfferResponse{{}}
	mockLn.PayOfferErrors = []error{fmt.Errorf("offer rejected")}

	rec := postPayment(e, "lno1failingoffer")

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
}
