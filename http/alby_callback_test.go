package http

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/getAlby/hub/config"
	"github.com/getAlby/hub/tests/mocks"
)

func TestAlbyCallback_RequiresFullAccessAfterSetup(t *testing.T) {
	const defaultClientId = "J2PbXS1yOf"
	const jwtSecret = "test-jwt-secret"
	// the callback handler rejects the request as no OAuth session exists
	const handlerReachedStatus = http.StatusBadRequest

	testCases := []struct {
		name            string
		clientId        string
		setupCompleted  bool
		tokenPermission string
		tokenSecret     string
		expectedStatus  int
	}{
		{name: "setup not completed", clientId: defaultClientId, expectedStatus: handlerReachedStatus},
		{name: "custom client without token", clientId: "custom", setupCompleted: true, expectedStatus: handlerReachedStatus},
		{name: "without token", clientId: defaultClientId, setupCompleted: true, expectedStatus: http.StatusUnauthorized},
		{name: "token with wrong secret", clientId: defaultClientId, setupCompleted: true, tokenPermission: "full", tokenSecret: "wrong", expectedStatus: http.StatusUnauthorized},
		{name: "readonly token", clientId: defaultClientId, setupCompleted: true, tokenPermission: "readonly", tokenSecret: jwtSecret, expectedStatus: http.StatusForbidden},
		{name: "full access token", clientId: defaultClientId, setupCompleted: true, tokenPermission: "full", tokenSecret: jwtSecret, expectedStatus: handlerReachedStatus},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			mockConfig := mocks.NewMockConfig(t)
			mockConfig.On("GetEnv").Return(&config.AppConfig{AlbyClientId: tc.clientId})
			mockConfig.On("SetupCompleted").Return(tc.setupCompleted, nil).Maybe()
			mockConfig.On("GetJWTSecret").Return(jwtSecret, nil).Maybe()
			e := createSetupCodeTestEcho(t, mockConfig)

			req := httptest.NewRequest(http.MethodGet, "/api/alby/callback?code=123", nil)
			if tc.tokenPermission != "" {
				token := jwt.NewWithClaims(jwt.SigningMethodHS256, &jwtCustomClaims{
					Permission: tc.tokenPermission,
					RegisteredClaims: jwt.RegisteredClaims{
						ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
					},
				})
				signedToken, err := token.SignedString([]byte(tc.tokenSecret))
				require.NoError(t, err)
				req.Header.Set("Authorization", "Bearer "+signedToken)
			}
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)

			assert.Equal(t, tc.expectedStatus, rec.Code)
		})
	}
}
