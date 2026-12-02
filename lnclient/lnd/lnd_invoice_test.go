package lnd

import (
	"testing"

	"github.com/lightningnetwork/lnd/lnrpc"
	"github.com/stretchr/testify/assert"
)

func TestLndInvoiceToTransaction_UsesAmountPaidForSettledInvoice(t *testing.T) {
	invoice := &lnrpc.Invoice{
		PaymentRequest: "lnbc dummy",
		State:          lnrpc.Invoice_SETTLED,
		ValueMsat:      20000000,
		AmtPaidMsat:    31000000,
		SettleDate:     1700000000,
	}

	transaction := lndInvoiceToTransaction(invoice)

	assert.Equal(t, int64(31000000), transaction.AmountMsat)
}

func TestLndInvoiceToTransaction_UsesAmountPaidForSettledAmountlessInvoice(t *testing.T) {
	invoice := &lnrpc.Invoice{
		PaymentRequest: "lnbc dummy",
		State:          lnrpc.Invoice_SETTLED,
		ValueMsat:      0,
		AmtPaidMsat:    123000,
		SettleDate:     1700000000,
	}

	transaction := lndInvoiceToTransaction(invoice)

	assert.Equal(t, int64(123000), transaction.AmountMsat)
}

func TestLndInvoiceToTransaction_KeepsInvoiceAmountForUnsettledInvoice(t *testing.T) {
	invoice := &lnrpc.Invoice{
		PaymentRequest: "lnbc dummy",
		State:          lnrpc.Invoice_OPEN,
		ValueMsat:      20000000,
	}

	transaction := lndInvoiceToTransaction(invoice)

	assert.Equal(t, int64(20000000), transaction.AmountMsat)
}
