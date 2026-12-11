package greenlight

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"

	"github.com/getAlby/hub/constants"
	"github.com/getAlby/hub/db"
	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/nip47/models"
	testsdb "github.com/getAlby/hub/tests/db"
	"github.com/getAlby/hub/transactions"
)

// LDK parity, end to end through the hub's transactions service (the same
// code path NWC make_invoice / lookup_invoice / payment_received use for
// every backend): a lightning-address invoice for a sub-wallet app must be
// stored, returned and settled exactly as with LDK.
//
// LDK (ldk.go MakeInvoice): description != "" -> d tag (hash unused);
// description == "" && hash != "" -> h tag; expiry 0 -> 86400. The DB row
// stores description and description_hash as requested
// (transactions_service.go MakeInvoice), and payment_received carries that
// row, credited to the app from metadata.app_id.
func TestLdkParityLightningAddressInvoiceSettlesForSubWallet(t *testing.T) {
	gdb, err := testsdb.NewDB(t)
	if err != nil {
		t.Fatal(err)
	}
	app := db.App{Name: "sub-wallet", AppPubkey: "02aa", Isolated: true}
	if err := gdb.Create(&app).Error; err != nil {
		t.Fatal(err)
	}

	node := newMockNode()
	node.real = newRealInvoices(nodeRoutes())
	node.channelsOverride = twoPrivateChannels(t)
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	pub := &capturePublisher{}
	svc.eventPublisher = pub
	svc.pumpRetryDelay = 100 * time.Millisecond
	txSvc := transactions.NewTransactionsService(gdb, pub)
	hashHex, hash := lnurlHash()
	ctx := context.Background()

	// what Alby's lightning-address server sends: no description, the hash,
	// and the target app in metadata
	meta := map[string]interface{}{"app_id": float64(app.ID)}
	row, err := txSvc.MakeInvoice(ctx, 100_000, "", hashHex, 0, meta, svc, nil, nil, nil)
	if err != nil {
		t.Fatalf("make_invoice: %v", err)
	}
	if row.Description != "" || row.DescriptionHash != hashHex || row.AppId == nil || *row.AppId != app.ID ||
		row.State != constants.TRANSACTION_STATE_PENDING || row.AmountMsat != 100_000 {
		t.Fatalf("DB row differs from LDK semantics: %+v", row)
	}
	if row.ExpiresAt == nil {
		t.Fatal("no expiry")
	}
	if d := time.Until(*row.ExpiresAt); d < 86000*time.Second || d > 86400*time.Second {
		t.Fatalf("expiry 0 must default to 86400s like LDK: %v", d)
	}
	inv := decodeTest(t, row.PaymentRequest)
	if inv.DescriptionHash == nil || *inv.DescriptionHash != hash || inv.Description != nil {
		t.Fatal("invoice must carry the h tag only")
	}
	if n := models.ToNip47Transaction(row); n.Description != "" || n.DescriptionHash != hashHex || n.Invoice != row.PaymentRequest {
		t.Fatalf("NWC make_invoice response differs: %+v", n)
	}

	// payment arrives at the node (it matches by hash + secret, the node's
	// stored invoice still has the placeholder description)
	go svc.waitForInvoices(svc.ctx)
	node.markPaid(row.PaymentHash)
	ev := pub.waitForEvent("nwc_lnclient_payment_received", 3*time.Second)
	if ev == nil {
		t.Fatal("no payment_received from the node pump")
	}
	if ev.Properties.(*lnclient.Transaction).PaymentHash != row.PaymentHash {
		t.Fatal("pump reported another payment hash")
	}
	txSvc.ConsumeEvent(ctx, ev, nil)

	settled := pub.waitForEvent("nwc_payment_received", 3*time.Second)
	if settled == nil {
		t.Fatal("hub did not publish payment_received (Alby's server would not mark the address paid)")
	}
	st := settled.Properties.(*db.Transaction)
	if st.State != constants.TRANSACTION_STATE_SETTLED || st.AppId == nil || *st.AppId != app.ID ||
		st.Description != "" || st.DescriptionHash != hashHex || st.Preimage == nil {
		t.Fatalf("payment_received differs from LDK semantics: %+v", st)
	}
	pre, _ := hex.DecodeString(*st.Preimage)
	if sha256.Sum256(pre) != *inv.PaymentHash {
		t.Fatal("preimage does not match the invoice")
	}
	n := models.ToNip47Transaction(st)
	if n.State != "settled" || n.DescriptionHash != hashHex || n.Description != "" {
		t.Fatalf("NWC notification differs: %+v", n)
	}
	looked, err := txSvc.LookupTransaction(ctx, row.PaymentHash, nil, svc, &app.ID)
	if err != nil || looked.State != constants.TRANSACTION_STATE_SETTLED || looked.DescriptionHash != hashHex {
		t.Fatalf("lookup_invoice differs: %v %+v", err, looked)
	}
}

// description plus hash: LDK puts the description into the d tag; the DB row
// still stores both fields as requested.
func TestLdkParityDescriptionAndHash(t *testing.T) {
	gdb, err := testsdb.NewDB(t)
	if err != nil {
		t.Fatal(err)
	}
	node := newMockNode()
	node.real = newRealInvoices(nodeRoutes())
	node.channelsOverride = twoPrivateChannels(t)
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	txSvc := transactions.NewTransactionsService(gdb, &capturePublisher{})
	hashHex, _ := lnurlHash()
	row, err := txSvc.MakeInvoice(context.Background(), 5_000, "tip", hashHex, 600, nil, svc, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	inv := decodeTest(t, row.PaymentRequest)
	if inv.Description == nil || *inv.Description != "tip" || inv.DescriptionHash != nil {
		t.Fatal("description must win (d tag) like LDK")
	}
	if inv.Expiry() != 600*time.Second || row.Description != "tip" || row.DescriptionHash != hashHex {
		t.Fatalf("expiry or DB fields differ: %v %+v", inv.Expiry(), row)
	}
}
