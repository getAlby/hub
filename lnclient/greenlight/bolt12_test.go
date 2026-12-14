package greenlight

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/getAlby/hub/lnclient"
)

func bolt12OfferFixture(t *testing.T, node *mockNode, amountMsat uint64) (offer, invoice, preimage, hash string) {
	t.Helper()
	pre := []byte("0123456789abcdef0123456789abcdef")
	sum := sha256.Sum256(pre)
	node.bolt12Hash = sum[:]
	node.bolt12AmountMsat = amountMsat
	node.bolt12Invoice = "lni1mockbolt12invoice"
	node.xpayPreimage = pre
	return "lno1mockoffer", node.bolt12Invoice, hex.EncodeToString(pre), hex.EncodeToString(sum[:])
}

func TestPayOfferSyncFetchesInvoiceAndVerifiesPreimage(t *testing.T) {
	node := newMockNode()
	svc, cleanup := newTestService(t, node)
	defer cleanup()

	offer, invoice, preimage, hash := bolt12OfferFixture(t, node, 5000)
	resp, err := svc.PayOfferSync(context.Background(), offer, 5000, "thanks")
	if err != nil {
		t.Fatalf("PayOfferSync failed: %v", err)
	}
	if resp.PaymentHash != hash || resp.Preimage != preimage {
		t.Fatalf("unexpected proof: %+v", resp)
	}
	if resp.FeeMsat != 10 {
		t.Fatalf("FeeMsat = %d, want 10", resp.FeeMsat)
	}
	if node.fetchInvoiceCalls != 1 || node.fetchInvoiceAmount != 5000 || node.fetchInvoiceNote != "thanks" {
		t.Fatalf("unexpected FetchInvoice call: calls=%d amount=%d note=%q", node.fetchInvoiceCalls, node.fetchInvoiceAmount, node.fetchInvoiceNote)
	}
	if node.xpayInvstring != invoice {
		t.Fatalf("xpay invstring = %q, want fetched invoice %q", node.xpayInvstring, invoice)
	}
	if node.xpayCalls != 1 {
		t.Fatalf("xpay calls = %d, want 1", node.xpayCalls)
	}
}

func TestPayOfferSyncAcceptsBolt12InvoiceWithoutFetching(t *testing.T) {
	node := newMockNode()
	svc, cleanup := newTestService(t, node)
	defer cleanup()

	_, invoice, preimage, hash := bolt12OfferFixture(t, node, 2000)
	resp, err := svc.PayOfferSync(context.Background(), invoice, 0, "")
	if err != nil {
		t.Fatalf("PayOfferSync failed: %v", err)
	}
	if resp.PaymentHash != hash || resp.Preimage != preimage {
		t.Fatalf("unexpected proof: %+v", resp)
	}
	if node.fetchInvoiceCalls != 0 {
		t.Fatalf("FetchInvoice called for an invoice: %d", node.fetchInvoiceCalls)
	}
	if node.xpayInvstring != invoice {
		t.Fatalf("xpay invstring = %q, want %q", node.xpayInvstring, invoice)
	}
}

func TestPayOfferSyncRejectsInvalidInput(t *testing.T) {
	node := newMockNode()
	svc, cleanup := newTestService(t, node)
	defer cleanup()

	for _, offer := range []string{"", "lnbc1notanoffer"} {
		if _, err := svc.PayOfferSync(context.Background(), offer, 1000, ""); !errors.Is(err, ErrInvalidInvoice) {
			t.Fatalf("PayOfferSync(%q) error = %v, want ErrInvalidInvoice", offer, err)
		}
	}
	if node.fetchInvoiceCalls != 0 || node.xpayCalls != 0 {
		t.Fatalf("node called for rejected input: fetch=%d xpay=%d", node.fetchInvoiceCalls, node.xpayCalls)
	}
}

func TestPayOfferSyncRejectsInvoiceAmountAboveRequest(t *testing.T) {
	node := newMockNode()
	svc, cleanup := newTestService(t, node)
	defer cleanup()

	_, _, preimage, _ := bolt12OfferFixture(t, node, 8000)
	node.xpayPreimage = []byte(preimage)
	_, err := svc.PayOfferSync(context.Background(), "lno1mockoffer", 7000, "")
	if !errors.Is(err, ErrInvalidInvoice) {
		t.Fatalf("error = %v, want ErrInvalidInvoice", err)
	}
	if node.xpayCalls != 0 {
		t.Fatalf("xpay called for an invoice above the requested amount: %d", node.xpayCalls)
	}
}

func TestPayOfferSyncFetchinvoiceFailureDoesNotPay(t *testing.T) {
	node := newMockNode()
	node.fetchInvoiceErr = errors.New("no route to offer")
	svc, cleanup := newTestService(t, node)
	defer cleanup()

	_, err := svc.PayOfferSync(context.Background(), "lno1mockoffer", 1000, "")
	if err == nil || !strings.Contains(err.Error(), "fetchinvoice failed") {
		t.Fatalf("error = %v, want fetchinvoice failure", err)
	}
	if node.xpayCalls != 0 {
		t.Fatalf("xpay called after fetchinvoice failure: %d", node.xpayCalls)
	}
}

func TestPayBOLT12OfferCustomCommand(t *testing.T) {
	node := newMockNode()
	svc, cleanup := newTestService(t, node)
	defer cleanup()

	_, _, preimage, hash := bolt12OfferFixture(t, node, 7000)
	response, err := svc.ExecuteCustomNodeCommand(context.Background(), &lnclient.CustomNodeCommandRequest{
		Name: nodeCommandPayBOLT12Offer,
		Args: []lnclient.CustomNodeCommandArg{
			{Name: "offer", Value: "lno1mockoffer"},
			{Name: "amount", Value: "7000"},
			{Name: "payer_note", Value: "test note"},
		},
	})
	if err != nil {
		t.Fatalf("ExecuteCustomNodeCommand failed: %v", err)
	}
	payload, ok := response.Response.(map[string]interface{})
	if !ok {
		t.Fatalf("unexpected response type: %T", response.Response)
	}
	if payload["paymentHash"] != hash || payload["preimage"] != preimage {
		t.Fatalf("unexpected response: %+v", payload)
	}
	if node.fetchInvoiceCalls != 1 || node.fetchInvoiceNote != "test note" {
		t.Fatalf("unexpected FetchInvoice call: calls=%d note=%q", node.fetchInvoiceCalls, node.fetchInvoiceNote)
	}
}

func TestPayBOLT12OfferCustomCommandValidation(t *testing.T) {
	node := newMockNode()
	svc, cleanup := newTestService(t, node)
	defer cleanup()

	if _, err := svc.ExecuteCustomNodeCommand(context.Background(), &lnclient.CustomNodeCommandRequest{
		Name: nodeCommandPayBOLT12Offer,
	}); err == nil {
		t.Fatal("missing offer accepted")
	}
	if _, err := svc.ExecuteCustomNodeCommand(context.Background(), &lnclient.CustomNodeCommandRequest{
		Name: nodeCommandPayBOLT12Offer,
		Args: []lnclient.CustomNodeCommandArg{
			{Name: "offer", Value: "lno1mockoffer"},
			{Name: "amount", Value: "not-a-number"},
		},
	}); err == nil {
		t.Fatal("invalid amount accepted")
	}
}
