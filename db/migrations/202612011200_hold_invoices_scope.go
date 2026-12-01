package migrations

import (
	"github.com/go-gormigrate/gormigrate/v2"
	"gorm.io/gorm"
)

// Hold invoice methods used to be covered by the make_invoice scope and now
// have their own hold_invoices scope. Grant it to apps that have make_invoice
// and have already created at least one hold invoice, so they keep working.
var _202612011200_hold_invoices_scope = &gormigrate.Migration{
	ID: "202612011200_hold_invoices_scope",
	Migrate: func(tx *gorm.DB) error {

		err := tx.Exec(`
INSERT INTO app_permissions (app_id, scope, max_amount_sat, budget_renewal, expires_at, created_at, updated_at)
SELECT app_id, 'hold_invoices', max_amount_sat, budget_renewal, expires_at, created_at, updated_at
FROM app_permissions
WHERE scope = 'make_invoice'
AND app_id IN (SELECT app_id FROM transactions WHERE hold = true)
AND app_id NOT IN (SELECT app_id FROM app_permissions WHERE scope = 'hold_invoices' AND app_id IS NOT NULL);
`).Error
		if err != nil {
			return err
		}

		return nil
	},
	Rollback: func(tx *gorm.DB) error {
		return nil
	},
}
