package api

import (
	"testing"
	"time"

	"github.com/getAlby/hub/constants"
	"github.com/getAlby/hub/db"
	"github.com/getAlby/hub/tests"
	"github.com/getAlby/hub/tests/mocks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An update that does not mention the expiry must keep it, also for a
// connection without the pay_invoice permission.
func TestUpdateApp_KeepsExpiry(t *testing.T) {
	weekly := "weekly"
	for _, tc := range []struct {
		name    string
		scopes  []string
		request UpdateAppRequest
	}{
		{"read-only connection, scopes changed", []string{constants.GET_BALANCE_SCOPE, constants.LIST_TRANSACTIONS_SCOPE},
			UpdateAppRequest{Scopes: []string{constants.GET_BALANCE_SCOPE}}},
		{"read-only connection, budget renewal changed", []string{constants.GET_BALANCE_SCOPE, constants.LIST_TRANSACTIONS_SCOPE},
			UpdateAppRequest{BudgetRenewal: &weekly}},
		{"paying connection, scopes changed", []string{constants.PAY_INVOICE_SCOPE, constants.GET_BALANCE_SCOPE},
			UpdateAppRequest{Scopes: []string{constants.PAY_INVOICE_SCOPE}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testSvc, err := tests.CreateTestService(t)
			require.NoError(t, err)
			defer testSvc.Remove()

			svc := mocks.NewMockService(t)
			svc.On("GetEventPublisher").Return(testSvc.EventPublisher)
			theAPI := &api{db: testSvc.DB, svc: svc}

			expiresAt := time.Now().Add(24 * time.Hour).Truncate(time.Second)
			app, _, err := testSvc.AppsService.CreateApp("Test", "", 0, "monthly", &expiresAt, tc.scopes, false, nil)
			require.NoError(t, err)

			require.NoError(t, theAPI.UpdateApp(app, &tc.request))

			var permissions []db.AppPermission
			require.NoError(t, testSvc.DB.Where("app_id = ?", app.ID).Find(&permissions).Error)
			require.NotEmpty(t, permissions)
			for _, permission := range permissions {
				if assert.NotNil(t, permission.ExpiresAt, "%s lost its expiry", permission.Scope) {
					assert.WithinDuration(t, expiresAt, *permission.ExpiresAt, time.Second)
				}
			}
		})
	}
}
