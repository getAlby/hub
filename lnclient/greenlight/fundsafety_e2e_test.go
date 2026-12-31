package greenlight

import (
	"errors"
	"sync"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/getAlby/hub/constants"
	"github.com/getAlby/hub/db"
	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/tests"
	"github.com/getAlby/hub/transactions"
)

// Fund-safety invariants, end to end through the real hub transactions
// service with the Greenlight backend in front of a mock node whose pay
// RPC always returns an ambiguous transport error (signer / GL outage
// mid-payment):
//
//	I1 an unclear payment is never marked failed: its budget stays reserved;
//	I2 an app budget is never exceeded under concurrency, even when every
//	   payment is unclear;
//	I3 retrying an invoice that is still unclear never pays it twice.
func TestFundSafety_BudgetAndRetryUnderAmbiguousOutage(t *testing.T) {
	hub, err := tests.CreateTestService(t)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Remove()

	app, _, err := tests.CreateApp(hub)
	if err != nil {
		t.Fatal(err)
	}
	const budgetSat = 100
	if err := hub.DB.Create(&db.AppPermission{AppId: app.ID, App: *app, Scope: constants.PAY_INVOICE_SCOPE,
		MaxAmountSat: budgetSat, BudgetRenewal: constants.BUDGET_RENEWAL_NEVER}).Error; err != nil {
		t.Fatal(err)
	}

	node := newMockNode()
	node.xpayErr = status.Error(codes.Unavailable, "signer not connected")
	gl, cleanup := newTestService(t, node)
	defer cleanup()
	var ln lnclient.LNClient = gl

	txSvc := transactions.NewTransactionsService(hub.DB, hub.EventPublisher)

	// 20 sat each + 10 sat minimum fee reserve = 30 sat reserved per payment
	const n = 25
	invoices := make([]string, n)
	for i := range invoices {
		invoices[i] = makeTestInvoice(t, testInvoiceOpts{amountMsat: 20_000})
	}
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = txSvc.SendPaymentSync(invoices[i], nil, nil, ln, &app.ID, nil)
		}(i)
	}
	wg.Wait()

	pendingErrs := 0
	for _, e := range errs {
		if errors.Is(e, lnclient.ErrPaymentPending) {
			pendingErrs++
		}
	}
	var txs []db.Transaction
	hub.DB.Where("app_id = ? AND type = ?", app.ID, constants.TRANSACTION_TYPE_OUTGOING).Find(&txs)
	var reserved uint64
	for _, tx := range txs {
		if tx.State == constants.TRANSACTION_STATE_FAILED {
			t.Errorf("I1: unclear payment %s marked failed", tx.PaymentHash)
		}
		if tx.State == constants.TRANSACTION_STATE_PENDING {
			reserved += tx.AmountMsat + tx.FeeReserveMsat
		}
	}
	node.mu.Lock()
	xpays := node.xpayCalls
	node.mu.Unlock()

	if reserved > budgetSat*1000 {
		t.Fatalf("I2: budget exceeded: %d msat reserved of %d", reserved, budgetSat*1000)
	}
	if xpays != pendingErrs || xpays != 3 {
		t.Fatalf("I2: expected exactly 3 payments to reach the node (budget 100 / 30), got xpay=%d pending=%d", xpays, pendingErrs)
	}

	// I3: retry every invoice that reached the node: refused by the hub,
	// the node is not asked again
	for _, tx := range txs {
		if tx.State != constants.TRANSACTION_STATE_PENDING {
			continue
		}
		if _, err := txSvc.SendPaymentSync(tx.PaymentRequest, nil, nil, ln, &app.ID, nil); err == nil {
			t.Fatalf("I3: retry of unclear payment %s accepted", tx.PaymentHash)
		}
	}
	node.mu.Lock()
	after := node.xpayCalls
	node.mu.Unlock()
	if after != xpays {
		t.Fatalf("I3: retry reached the node (%d -> %d xpay calls)", xpays, after)
	}

	// and the backend kept every unclear payment for reconciliation
	gl.reconciler.mu.Lock()
	tracked := len(gl.reconciler.tracked)
	gl.reconciler.mu.Unlock()
	if tracked != xpays {
		t.Fatalf("expected %d tracked payments, got %d", xpays, tracked)
	}
}
