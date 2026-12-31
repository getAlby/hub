package greenlight

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/getAlby/hub/events"
	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/lnclient/cln/clngrpc"
	"github.com/getAlby/hub/logger"
	"github.com/getAlby/hub/nip47/models"
	"github.com/sirupsen/logrus"
)

func TestMain(m *testing.M) {
	logger.Init(strconv.Itoa(int(logrus.WarnLevel)))
	os.Exit(m.Run())
}

// mockNode implements the cln.Node gRPC surface served by Greenlight nodes,
// backed by in-memory state. Only the RPCs the backend actually calls are
// implemented; everything else falls through to UnimplementedNodeServer.
type mockNode struct {
	lastFundFee     *clngrpc.Feerate
	lastWithdrawFee *clngrpc.Feerate
	closeIDs        []string
	clngrpc.UnimplementedNodeServer

	invoiceCalls  int
	delCalls      int
	delErr        error
	createErr     error
	createdBolt11 []string
	signedBolt11  []string // invoices passed to SignInvoice
	signErr       error
	deletedKeys   [][]string    // keys passed to DelDatastore
	real          *realInvoices // when set, invoices are real node-signed BOLT 11 strings (mock_bolt11_test.go)

	mu            sync.Mutex
	addrCount     int
	withdrawCalls int
	signCalls     int
	invoices      map[string]*clngrpc.ListinvoicesInvoices // key: payment hash hex
	preimages     map[string][]byte                        // key: payment hash hex
	nextPayIndex  uint64
	keysendCh     chan []byte // raw IncomingPayment payloads pushed by tests
	getinfoErr    error       // when set, Getinfo fails (simulates a wedged node)
	receivable    *uint64     // when set, overrides mock inbound for JIT tests
	xpayErr       error       // when set, Xpay fails with this error
	keysendErr    error
	pays          []*clngrpc.ListpaysPays
	xpayCalls     int
	xpayPreimage  []byte // preimage Xpay reports (tests set sha256 = invoice hash)
	xpayInvstring string // last invstring passed to Xpay
	bkprErr       error  // when set, BkprListAccountEvents fails (Greenlight has no bookkeeper)
	walletTxs     *clngrpc.ListtransactionsResponse

	// BOLT12 offer payment mock controls
	fetchInvoiceCalls  int
	fetchInvoiceErr    error
	fetchInvoiceAmount uint64
	fetchInvoiceNote   string
	bolt12Invoice      string
	bolt12Hash         []byte
	bolt12AmountMsat   uint64

	// hostile-node hooks (adversarial_test.go)
	fundsOverride    *clngrpc.ListfundsResponse
	channelsOverride *clngrpc.ListpeerchannelsResponse
	getinfoDelay     time.Duration
	withdrawErr      error // when set, Withdraw fails with this error
	connectBlock     bool  // when set, ConnectPeer blocks until the deadline
	connectCalls     int
	connectAddrs     []string

	// LSPS2 / LspInvoice mock controls
	lspInvoiceOK  bool   // when false, LspInvoice returns Unimplemented (default)
	lspOpeningFee uint64 // advertised opening_fee_msat returned by LspInvoice
	lspInvoiceErr error

	// About-page LSPS2 source lookup controls
	lspsClients []string        // keys under ["lsps","client",...]
	jitRecords  []mockJitRecord // gl-plugin records under ["gl","jit_channels",<label>]
	peerID      []byte          // overrides the ListPeers id
	peerNetaddr string          // overrides the ListPeers netaddr
}

func newMockNode() *mockNode {
	return &mockNode{
		invoices:  map[string]*clngrpc.ListinvoicesInvoices{},
		preimages: map[string][]byte{},
		keysendCh: make(chan []byte, 10),
	}
}

func (m *mockNode) Getinfo(ctx context.Context, req *clngrpc.GetinfoRequest) (*clngrpc.GetinfoResponse, error) {
	m.mu.Lock()
	d := m.getinfoDelay
	m.mu.Unlock()
	if d > 0 {
		select {
		case <-time.After(d):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.getinfoErr != nil {
		return nil, m.getinfoErr
	}
	return &clngrpc.GetinfoResponse{
		Id:          mustHex("02f1d2e5f1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d"),
		Alias:       "mock-greenlight-node",
		Color:       mustHex("02f1d2"),
		Network:     "bitcoin",
		Blockheight: 840000,
		Version:     "v26.06",
	}, nil
}

func (m *mockNode) Decode(ctx context.Context, req *clngrpc.DecodeRequest) (*clngrpc.DecodeResponse, error) {
	now := uint64(time.Now().Unix())
	lower := strings.ToLower(req.String_)
	m.mu.Lock()
	bolt12Invoice := m.bolt12Invoice
	hash := append([]byte(nil), m.bolt12Hash...)
	amount := m.bolt12AmountMsat
	m.mu.Unlock()
	if strings.HasPrefix(lower, "lno1") {
		desc := "mock bolt12 offer"
		return &clngrpc.DecodeResponse{
			ItemType:         clngrpc.DecodeResponse_BOLT12_OFFER,
			Valid:            true,
			OfferDescription: &desc,
		}, nil
	}
	if strings.HasPrefix(lower, "lni1") || (bolt12Invoice != "" && lower == strings.ToLower(bolt12Invoice)) {
		if len(hash) == 0 {
			sum := sha256.Sum256([]byte("mock-bolt12-preimage"))
			hash = sum[:]
		}
		return &clngrpc.DecodeResponse{
			ItemType:           clngrpc.DecodeResponse_BOLT12_INVOICE,
			Valid:              true,
			InvoiceCreatedAt:   &now,
			InvoicePaymentHash: hash,
			InvoiceAmountMsat:  &clngrpc.Amount{Msat: amount},
		}, nil
	}
	// bolt11 only: "lnbc<amount>...<paymenthash>"
	amountMsat := uint64(0)
	parts := strings.Split(req.String_, ":")
	if len(parts) == 2 {
		amountMsat, _ = strconv.ParseUint(parts[0][5:], 10, 64)
	}
	descHash := sha256.Sum256([]byte("mock invoice"))
	return &clngrpc.DecodeResponse{
		ItemType:        clngrpc.DecodeResponse_BOLT11_INVOICE,
		Valid:           true,
		CreatedAt:       &now,
		DescriptionHash: descHash[:],
		AmountMsat:      &clngrpc.Amount{Msat: amountMsat},
	}, nil
}

func (m *mockNode) FetchInvoice(ctx context.Context, req *clngrpc.FetchinvoiceRequest) (*clngrpc.FetchinvoiceResponse, error) {
	m.mu.Lock()
	m.fetchInvoiceCalls++
	if req.AmountMsat != nil {
		m.fetchInvoiceAmount = req.AmountMsat.Msat
	}
	m.fetchInvoiceNote = ""
	if req.PayerNote != nil {
		m.fetchInvoiceNote = *req.PayerNote
	}
	err := m.fetchInvoiceErr
	invoice := m.bolt12Invoice
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if invoice == "" {
		invoice = "lni1mockbolt12invoice"
	}
	return &clngrpc.FetchinvoiceResponse{Invoice: invoice}, nil
}

func (m *mockNode) Xpay(ctx context.Context, req *clngrpc.XpayRequest) (*clngrpc.XpayResponse, error) {
	m.mu.Lock()
	m.xpayCalls++
	m.xpayInvstring = req.Invstring
	xerr := m.xpayErr
	preimage := append([]byte(nil), m.xpayPreimage...)
	bolt12Amount := m.bolt12AmountMsat
	m.mu.Unlock()
	if xerr != nil {
		return nil, xerr
	}
	if preimage == nil {
		preimage = []byte("mock-preimage-0123456789abcdef")
	}
	amount := uint64(1000)
	if req.AmountMsat != nil {
		amount = req.AmountMsat.Msat
	} else if bolt12Amount > 0 {
		amount = bolt12Amount
	}
	return &clngrpc.XpayResponse{
		PaymentPreimage: preimage,
		AmountMsat:      &clngrpc.Amount{Msat: amount},
		AmountSentMsat:  &clngrpc.Amount{Msat: amount + 10},
	}, nil
}

func (m *mockNode) ListPays(ctx context.Context, req *clngrpc.ListpaysRequest) (*clngrpc.ListpaysResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*clngrpc.ListpaysPays
	for _, p := range m.pays {
		if len(req.PaymentHash) > 0 && string(p.PaymentHash) != string(req.PaymentHash) {
			continue
		}
		out = append(out, p)
	}
	return &clngrpc.ListpaysResponse{Pays: out}, nil
}

func (m *mockNode) KeySend(ctx context.Context, req *clngrpc.KeysendRequest) (*clngrpc.KeysendResponse, error) {
	m.mu.Lock()
	kerr := m.keysendErr
	m.mu.Unlock()
	if kerr != nil {
		return nil, kerr
	}
	kpre := []byte("mock-keysend-preimage-1234567890")
	kh := sha256.Sum256(kpre)
	return &clngrpc.KeysendResponse{
		PaymentPreimage: kpre,
		PaymentHash:     kh[:],
		AmountMsat:      &clngrpc.Amount{Msat: req.AmountMsat.Msat},
		AmountSentMsat:  &clngrpc.Amount{Msat: req.AmountMsat.Msat + 5},
	}, nil
}

func (m *mockNode) Invoice(ctx context.Context, req *clngrpc.InvoiceRequest) (*clngrpc.InvoiceResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	preimage := req.Preimage
	paymentHash := sha256.Sum256(preimage)
	phHex := hex.EncodeToString(paymentHash[:])
	amountMsat := uint64(0)
	if req.AmountMsat.GetAmount() != nil {
		amountMsat = req.AmountMsat.GetAmount().Msat
	}
	expiry := uint64(3600)
	if req.Expiry != nil {
		expiry = *req.Expiry
	}
	bolt11 := fmt.Sprintf("lnbc%s...%s", strconv.FormatUint(amountMsat/1000, 10), phHex)
	desc := ""
	if req.Description != "" {
		desc = req.Description
	}
	now := time.Now().Unix()
	secret := sha256.Sum256(append([]byte("secret"), paymentHash[:]...))
	if m.real != nil {
		bolt11 = m.real.invoice(req.Description, req.GetDeschashonly(), paymentHash, secret, amountMsat, expiry, time.Unix(now, 0))
	}

	m.invoices[phHex] = &clngrpc.ListinvoicesInvoices{
		Label:       req.Label,
		Description: &desc,
		PaymentHash: paymentHash[:],
		Status:      clngrpc.ListinvoicesInvoices_UNPAID,
		ExpiresAt:   uint64(now) + expiry,
		AmountMsat:  &clngrpc.Amount{Msat: amountMsat},
		Bolt11:      &bolt11,
	}
	m.preimages[phHex] = preimage

	m.invoiceCalls++
	return &clngrpc.InvoiceResponse{
		Bolt11:        bolt11,
		PaymentHash:   paymentHash[:],
		ExpiresAt:     uint64(now) + expiry,
		PaymentSecret: secret[:],
	}, nil
}

func (m *mockNode) DelInvoice(ctx context.Context, req *clngrpc.DelinvoiceRequest) (*clngrpc.DelinvoiceResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.delCalls++
	if m.delErr != nil {
		return nil, m.delErr
	}
	for h, inv := range m.invoices {
		if inv.Label == req.Label {
			delete(m.invoices, h)
		}
	}
	return &clngrpc.DelinvoiceResponse{Label: req.Label}, nil
}

func (m *mockNode) CreateInvoice(ctx context.Context, req *clngrpc.CreateinvoiceRequest) (*clngrpc.CreateinvoiceResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.createErr != nil {
		return nil, m.createErr
	}
	m.createdBolt11 = append(m.createdBolt11, req.Invstring)
	h := sha256.Sum256(req.Preimage)
	phHex := hex.EncodeToString(h[:])
	b := req.Invstring
	if m.real != nil {
		var err error
		if b, err = m.real.resign(b); err != nil {
			return nil, err
		}
	}
	m.invoices[phHex] = &clngrpc.ListinvoicesInvoices{Label: req.Label, PaymentHash: h[:], Status: clngrpc.ListinvoicesInvoices_UNPAID,
		ExpiresAt: uint64(time.Now().Unix()) + 3600, Bolt11: &b}
	m.preimages[phHex] = req.Preimage
	return &clngrpc.CreateinvoiceResponse{Bolt11: &b, PaymentHash: h[:], ExpiresAt: uint64(time.Now().Unix()) + 3600}, nil
}

func (m *mockNode) ListInvoices(ctx context.Context, req *clngrpc.ListinvoicesRequest) (*clngrpc.ListinvoicesResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	results := []*clngrpc.ListinvoicesInvoices{}
	// Return copies, like a real RPC response. Tests change stored invoices
	// under m.mu while the pump reads earlier results, so sharing the stored
	// objects would be a data race.
	if len(req.PaymentHash) > 0 {
		if inv, ok := m.invoices[hex.EncodeToString(req.PaymentHash)]; ok {
			results = append(results, proto.Clone(inv).(*clngrpc.ListinvoicesInvoices))
		}
	} else {
		for _, inv := range m.invoices {
			results = append(results, proto.Clone(inv).(*clngrpc.ListinvoicesInvoices))
		}
	}
	return &clngrpc.ListinvoicesResponse{Invoices: results}, nil
}

// markPaid simulates the node receiving a payment for the invoice.
func (m *mockNode) markPaid(paymentHashHex string) {
	m.markPaidReceived(paymentHashHex, 0) // 0 → full invoice amount
}

// markPaidReceived settles an invoice. receivedMsat 0 means credit the full
// invoice amount (non-JIT). For JIT skim tests pass the actual received amount.
func (m *mockNode) markPaidReceived(paymentHashHex string, receivedMsat uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()

	inv, ok := m.invoices[paymentHashHex]
	if !ok {
		return
	}
	m.nextPayIndex++
	payIndex := m.nextPayIndex
	paidAt := uint64(time.Now().Unix())
	inv.Status = clngrpc.ListinvoicesInvoices_PAID
	inv.PaidAt = &paidAt
	if receivedMsat == 0 && inv.AmountMsat != nil {
		receivedMsat = inv.AmountMsat.Msat
	}
	inv.AmountReceivedMsat = &clngrpc.Amount{Msat: receivedMsat}
	inv.PaymentPreimage = m.preimages[paymentHashHex]
	inv.PayIndex = &payIndex
}

func (m *mockNode) WaitAnyInvoice(ctx context.Context, req *clngrpc.WaitanyinvoiceRequest) (*clngrpc.WaitanyinvoiceResponse, error) {
	// cap the wait so tests don't block on the pump's 30s timeout
	wait := 500 * time.Millisecond
	deadline := time.Now().Add(wait)
	for {
		m.mu.Lock()
		var best *clngrpc.ListinvoicesInvoices
		var bestIndex uint64
		for _, inv := range m.invoices {
			if inv.PayIndex == nil || inv.Status != clngrpc.ListinvoicesInvoices_PAID {
				continue
			}
			if *inv.PayIndex > lastpayIndexOrZero(req) && (best == nil || *inv.PayIndex < bestIndex) {
				best = inv
				bestIndex = *inv.PayIndex
			}
		}
		if best != nil {
			resp := &clngrpc.WaitanyinvoiceResponse{
				Label:              best.Label,
				Description:        best.Description,
				PaymentHash:        best.PaymentHash,
				Status:             clngrpc.WaitanyinvoiceResponse_PAID,
				ExpiresAt:          best.ExpiresAt,
				AmountMsat:         best.AmountMsat,
				Bolt11:             best.Bolt11,
				Bolt12:             best.Bolt12,
				PayIndex:           best.PayIndex,
				AmountReceivedMsat: best.AmountReceivedMsat,
				PaidAt:             best.PaidAt,
				PaymentPreimage:    best.PaymentPreimage,
			}
			m.mu.Unlock()
			return resp, nil
		}
		m.mu.Unlock()

		if time.Now().After(deadline) {
			return nil, fmt.Errorf("waitanyinvoice timed out")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func lastpayIndexOrZero(req *clngrpc.WaitanyinvoiceRequest) uint64 {
	if req.LastpayIndex != nil {
		return *req.LastpayIndex
	}
	return 0
}

func (m *mockNode) ListPeerChannels(ctx context.Context, req *clngrpc.ListpeerchannelsRequest) (*clngrpc.ListpeerchannelsResponse, error) {
	m.mu.Lock()
	override := m.channelsOverride
	m.mu.Unlock()
	if override != nil {
		return override, nil
	}
	scid := "800000x1x0"
	state := clngrpc.ChannelState_ChanneldNormal
	toUs := uint64(150000)
	total := uint64(200000)
	spendable := uint64(145000)
	receivable := uint64(49000000)
	if m.receivable != nil {
		receivable = *m.receivable
	}
	opener := clngrpc.ChannelSide_LOCAL
	private := false
	connected := true
	feeBase := uint64(1000)
	feePPM := uint32(1)

	updates := &clngrpc.ListpeerchannelsChannelsUpdates{
		Local: &clngrpc.ListpeerchannelsChannelsUpdatesLocal{
			FeeBaseMsat:               &clngrpc.Amount{Msat: feeBase},
			FeeProportionalMillionths: feePPM,
		},
	}

	ch := &clngrpc.ListpeerchannelsChannels{
		ChannelId:        mustHex("ab01cd02ef030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e"),
		PeerId:           mustHex("02f1d2e5f1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d"),
		FundingTxid:      mustHex("0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"),
		FundingOutnum:    uint32Ptr(1),
		ShortChannelId:   &scid,
		State:            state,
		PeerConnected:    connected,
		ToUsMsat:         &clngrpc.Amount{Msat: toUs},
		TotalMsat:        &clngrpc.Amount{Msat: total},
		SpendableMsat:    &clngrpc.Amount{Msat: spendable},
		ReceivableMsat:   &clngrpc.Amount{Msat: receivable},
		Opener:           opener,
		Private:          &private,
		OurReserveMsat:   &clngrpc.Amount{Msat: 5000},
		TheirReserveMsat: &clngrpc.Amount{Msat: 5000},
		Updates:          updates,
	}

	return &clngrpc.ListpeerchannelsResponse{Channels: []*clngrpc.ListpeerchannelsChannels{ch}}, nil
}

func (m *mockNode) ListFunds(ctx context.Context, req *clngrpc.ListfundsRequest) (*clngrpc.ListfundsResponse, error) {
	if m.fundsOverride != nil {
		return m.fundsOverride, nil
	}
	return &clngrpc.ListfundsResponse{
		Outputs: []*clngrpc.ListfundsOutputs{
			{
				AmountMsat: &clngrpc.Amount{Msat: 5000000},
				Status:     clngrpc.ListfundsOutputs_CONFIRMED,
				Reserved:   false,
				Txid:       mustHex("0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"),
				Output:     0,
			},
		},
		Channels: []*clngrpc.ListfundsChannels{
			{
				OurAmountMsat: &clngrpc.Amount{Msat: 150000},
				State:         clngrpc.ChannelState_ChanneldNormal,
				ChannelId:     mustHex("ab01cd02ef030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e"),
				PeerId:        mustHex("02f1d2e5f1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d"),
			},
		},
	}, nil
}

func (m *mockNode) BkprListAccountEvents(ctx context.Context, req *clngrpc.BkprlistaccounteventsRequest) (*clngrpc.BkprlistaccounteventsResponse, error) {
	if m.bkprErr != nil {
		return nil, m.bkprErr
	}
	blockheight := uint32(840000)
	return &clngrpc.BkprlistaccounteventsResponse{
		Events: []*clngrpc.BkprlistaccounteventsEvents{
			{
				ItemType:    clngrpc.BkprlistaccounteventsEvents_CHAIN,
				CreditMsat:  &clngrpc.Amount{Msat: 1000000},
				DebitMsat:   nil,
				Blockheight: &blockheight,
				Txid:        mustHex("0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"),
				Timestamp:   1717000000,
			},
		},
	}, nil
}

func (m *mockNode) Withdraw(ctx context.Context, req *clngrpc.WithdrawRequest) (*clngrpc.WithdrawResponse, error) {
	m.mu.Lock()
	m.lastWithdrawFee = req.Feerate
	m.withdrawCalls++
	werr := m.withdrawErr
	m.mu.Unlock()
	if werr != nil {
		return nil, werr
	}
	return &clngrpc.WithdrawResponse{
		Txid: mustHex("0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"),
	}, nil
}

func (m *mockNode) FundChannel(ctx context.Context, req *clngrpc.FundchannelRequest) (*clngrpc.FundchannelResponse, error) {
	m.mu.Lock()
	m.lastFundFee = req.Feerate
	m.mu.Unlock()
	return &clngrpc.FundchannelResponse{
		Txid: mustHex("0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"),
	}, nil
}

func (m *mockNode) Close(ctx context.Context, req *clngrpc.CloseRequest) (*clngrpc.CloseResponse, error) {
	m.mu.Lock()
	m.closeIDs = append(m.closeIDs, req.Id)
	m.mu.Unlock()
	return &clngrpc.CloseResponse{}, nil
}

func (m *mockNode) SetChannel(ctx context.Context, req *clngrpc.SetchannelRequest) (*clngrpc.SetchannelResponse, error) {
	return &clngrpc.SetchannelResponse{}, nil
}

func (m *mockNode) ConnectPeer(ctx context.Context, req *clngrpc.ConnectRequest) (*clngrpc.ConnectResponse, error) {
	m.mu.Lock()
	m.connectCalls++
	if req.Host != nil {
		m.connectAddrs = append(m.connectAddrs, *req.Host)
	}
	block := m.connectBlock
	m.mu.Unlock()
	if block {
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	return &clngrpc.ConnectResponse{}, nil
}

func (m *mockNode) Disconnect(ctx context.Context, req *clngrpc.DisconnectRequest) (*clngrpc.DisconnectResponse, error) {
	return &clngrpc.DisconnectResponse{}, nil
}

func (m *mockNode) Offer(ctx context.Context, req *clngrpc.OfferRequest) (*clngrpc.OfferResponse, error) {
	return &clngrpc.OfferResponse{
		Bolt12: "lno1mockoffertest1234567890",
	}, nil
}

func (m *mockNode) NewAddr(ctx context.Context, req *clngrpc.NewaddrRequest) (*clngrpc.NewaddrResponse, error) {
	m.mu.Lock()
	m.addrCount++
	addr := fmt.Sprintf("bc1qmockaddress%04d", m.addrCount)
	m.mu.Unlock()
	return &clngrpc.NewaddrResponse{
		Bech32: &addr,
	}, nil
}

func (m *mockNode) ListPeers(ctx context.Context, req *clngrpc.ListpeersRequest) (*clngrpc.ListpeersResponse, error) {
	id := m.peerID
	if id == nil {
		id = mustHex("02f1d2e5f1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d")
	}
	var netaddr []string
	if m.peerNetaddr != "" {
		netaddr = []string{m.peerNetaddr}
	}
	return &clngrpc.ListpeersResponse{
		Peers: []*clngrpc.ListpeersPeers{
			{
				Id:          id,
				NumChannels: 1,
				Connected:   true,
				Netaddr:     netaddr,
			},
		},
	}, nil
}

type mockJitRecord struct {
	label string
	lsp   string
	gen   uint64
}

func (m *mockNode) ListDatastore(ctx context.Context, req *clngrpc.ListdatastoreRequest) (*clngrpc.ListdatastoreResponse, error) {
	if len(req.Key) == 2 && req.Key[0] == "gl" && req.Key[1] == "jit_channels" {
		var entries []*clngrpc.ListdatastoreDatastore
		for _, rec := range m.jitRecords {
			v := "{\"label\":\"" + rec.label + "\",\"lsp_id\":\"" + rec.lsp + "\"}"
			gen := rec.gen
			entries = append(entries, &clngrpc.ListdatastoreDatastore{
				Key:        []string{"gl", "jit_channels", rec.label},
				String_:    &v,
				Generation: &gen,
			})
		}
		return &clngrpc.ListdatastoreResponse{Datastore: entries}, nil
	}
	if len(req.Key) != 2 || req.Key[0] != "lsps" || req.Key[1] != "client" {
		return &clngrpc.ListdatastoreResponse{}, nil
	}
	entries := make([]*clngrpc.ListdatastoreDatastore, 0, len(m.lspsClients))
	for _, pubkey := range m.lspsClients {
		entries = append(entries, &clngrpc.ListdatastoreDatastore{
			Key: []string{"lsps", "client", pubkey},
		})
	}
	return &clngrpc.ListdatastoreResponse{Datastore: entries}, nil
}

func (m *mockNode) ListNodes(ctx context.Context, req *clngrpc.ListnodesRequest) (*clngrpc.ListnodesResponse, error) {
	addr := "1.2.3.4"
	alias := "mock-peer"
	return &clngrpc.ListnodesResponse{
		Nodes: []*clngrpc.ListnodesNodes{
			{
				Nodeid: mustHex("02f1d2e5f1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d"),
				Alias:  &alias,
				Color:  mustHex("02f1d2"),
				Addresses: []*clngrpc.ListnodesNodesAddresses{
					{
						ItemType: clngrpc.ListnodesNodesAddresses_IPV4,
						Address:  &addr,
						Port:     9735,
					},
				},
				Features: mustHex("02aa"),
			},
		},
	}, nil
}

func (m *mockNode) ListChannels(ctx context.Context, req *clngrpc.ListchannelsRequest) (*clngrpc.ListchannelsResponse, error) {
	scid := "800000x1x0"
	active := true
	public := true
	return &clngrpc.ListchannelsResponse{
		Channels: []*clngrpc.ListchannelsChannels{
			{
				ShortChannelId: scid,
				Direction:      0,
				Source:         mustHex("02f1d2e5f1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d"),
				Destination:    mustHex("02f1d2e5f1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d"),
				AmountMsat:     &clngrpc.Amount{Msat: 200000},
				Active:         active,
				Public:         public,
			},
		},
	}, nil
}

func (m *mockNode) SignMessage(ctx context.Context, req *clngrpc.SignmessageRequest) (*clngrpc.SignmessageResponse, error) {
	m.mu.Lock()
	m.signCalls++
	m.mu.Unlock()
	return &clngrpc.SignmessageResponse{
		Zbase: "mockzbase0123456789",
	}, nil
}

func (m *mockNode) SubscribeChannelStateChanged(req *clngrpc.StreamChannelStateChangedRequest, srv clngrpc.Node_SubscribeChannelStateChangedServer) error {
	<-srv.Context().Done()
	return nil
}

// --- test helpers ---

func mustHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

func uint32Ptr(v uint32) *uint32 {
	return &v
}

func startMockNode(t *testing.T, node *mockNode) (clngrpc.NodeClient, *grpc.ClientConn, func()) {
	t.Helper()

	lis := bufconn.Listen(1024 * 1024)
	// rawCodec on the server handles both the generated cln.Node messages
	// (via the proto.Message fallback) and the raw StreamIncoming payloads.
	srv := grpc.NewServer(grpc.ForceServerCodec(rawCodec{}))
	clngrpc.RegisterNodeServer(srv, node)

	// register the greenlight.Node StreamIncoming stream (no generated
	// bindings; the server handler passes raw IncomingPayment bytes through)
	srv.RegisterService(&grpc.ServiceDesc{
		ServiceName: "greenlight.Node",
		HandlerType: (*interface{})(nil),
		Methods: []grpc.MethodDesc{{
			MethodName: "LspInvoice",
			Handler:    lspInvoiceUnaryHandler(node),
		}},
		Streams: []grpc.StreamDesc{{
			StreamName:    "StreamIncoming",
			Handler:       streamIncomingServerHandler(node),
			ServerStreams: true,
		}},
		Metadata: "greenlight.proto",
	}, nil)

	go func() {
		if err := srv.Serve(lis); err != nil {
			logger.Logger.WithError(err).Error("mock node server stopped")
		}
	}()

	conn, err := grpc.NewClient("passthrough:///bufconn",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("failed to dial mock node: %v", err)
	}

	client := clngrpc.NewNodeClient(conn)

	cleanup := func() {
		conn.Close()
		srv.Stop()
		lis.Close()
	}

	return client, conn, cleanup
}

// lspInvoiceUnaryHandler serves /greenlight.Node/LspInvoice with rawCodec bytes.
func lspInvoiceUnaryHandler(node *mockNode) grpc.MethodHandler {
	return func(srv interface{}, ctx context.Context, dec func(interface{}) error, _ grpc.UnaryServerInterceptor) (interface{}, error) {
		req := &rawBytesMessage{}
		if err := dec(req); err != nil {
			return nil, err
		}
		node.mu.Lock()
		errLSP := node.lspInvoiceErr
		ok := node.lspInvoiceOK
		fee := node.lspOpeningFee
		node.mu.Unlock()
		if errLSP != nil {
			return nil, errLSP
		}
		if !ok {
			return nil, status.Error(codes.Unimplemented, "LspInvoice not available")
		}
		// decode amount_msat (field 3) from the request
		amountMsat := uint64(0)
		data := req.data
		for len(data) > 0 {
			num, typ, n := protowire.ConsumeTag(data)
			if n < 0 {
				break
			}
			data = data[n:]
			if num == 3 && typ == protowire.VarintType {
				v, n := protowire.ConsumeVarint(data)
				if n < 0 {
					break
				}
				amountMsat = v
				data = data[n:]
				continue
			}
			n = protowire.ConsumeFieldValue(num, typ, data)
			if n < 0 {
				break
			}
			data = data[n:]
		}
		preimage := make([]byte, 32)
		for i := range preimage {
			preimage[i] = byte(i + 1)
		}
		paymentHash := sha256.Sum256(preimage)
		phHex := hex.EncodeToString(paymentHash[:])
		bolt11 := fmt.Sprintf("lnbc%s...%s", strconv.FormatUint(amountMsat/1000, 10), phHex)
		now := time.Now().Unix()
		desc := "jit"
		node.mu.Lock()
		node.invoices[phHex] = &clngrpc.ListinvoicesInvoices{
			Label:       "jit-" + phHex[:8],
			Description: &desc,
			PaymentHash: paymentHash[:],
			Status:      clngrpc.ListinvoicesInvoices_UNPAID,
			ExpiresAt:   uint64(now) + 3600,
			AmountMsat:  &clngrpc.Amount{Msat: amountMsat},
			Bolt11:      &bolt11,
		}
		node.preimages[phHex] = preimage
		node.mu.Unlock()

		var b []byte
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendString(b, bolt11)
		b = protowire.AppendTag(b, 3, protowire.VarintType)
		b = protowire.AppendVarint(b, uint64(now+3600))
		b = protowire.AppendTag(b, 4, protowire.BytesType)
		b = protowire.AppendBytes(b, paymentHash[:])
		b = protowire.AppendTag(b, 6, protowire.VarintType)
		b = protowire.AppendVarint(b, fee)
		return &rawBytesMessage{data: b}, nil
	}
}

// streamIncomingServerHandler delivers raw IncomingPayment payloads pushed by
// tests via mockNode.keysendCh, then blocks until the stream is cancelled.
func streamIncomingServerHandler(node *mockNode) grpc.StreamHandler {
	return func(srv interface{}, stream grpc.ServerStream) error {
		req := &emptyMessage{}
		if err := stream.RecvMsg(req); err != nil {
			return err
		}
		for {
			select {
			case <-stream.Context().Done():
				return nil
			case payload := <-node.keysendCh:
				if err := stream.SendMsg(payload); err != nil {
					return err
				}
			}
		}
	}
}

// encodeIncomingPaymentForTest builds the raw protobuf wire bytes of a
// greenlight.IncomingPayment{ offchain { ... } } message.
func encodeIncomingPaymentForTest(preimage, paymentHash []byte, amountMsat uint64, tlvType uint64, tlvValue []byte, bolt11 string) []byte {
	off := protowire.AppendTag(nil, 1, protowire.BytesType)
	off = protowire.AppendString(off, "test-keysend")
	off = protowire.AppendTag(off, 2, protowire.BytesType)
	off = protowire.AppendBytes(off, preimage)
	amt := protowire.AppendTag(nil, 1, protowire.VarintType)
	amt = protowire.AppendVarint(amt, amountMsat)
	off = protowire.AppendTag(off, 3, protowire.BytesType)
	off = protowire.AppendBytes(off, amt)
	if tlvType != 0 {
		tf := protowire.AppendTag(nil, 1, protowire.VarintType)
		tf = protowire.AppendVarint(tf, tlvType)
		tf = protowire.AppendTag(tf, 2, protowire.BytesType)
		tf = protowire.AppendBytes(tf, tlvValue)
		off = protowire.AppendTag(off, 4, protowire.BytesType)
		off = protowire.AppendBytes(off, tf)
	}
	off = protowire.AppendTag(off, 5, protowire.BytesType)
	off = protowire.AppendBytes(off, paymentHash)
	if bolt11 != "" {
		off = protowire.AppendTag(off, 6, protowire.BytesType)
		off = protowire.AppendString(off, bolt11)
	}
	// outer IncomingPayment: oneof details { OffChainPayment offchain = 1; }
	msg := protowire.AppendTag(nil, 1, protowire.BytesType)
	return protowire.AppendBytes(msg, off)
}

func newTestService(t *testing.T, node *mockNode) (*GreenlightService, func()) {
	t.Helper()
	return newTestServiceWithWorkDir(t, node, t.TempDir())
}

func newTestServiceWithWorkDir(t *testing.T, node *mockNode, workDir string) (*GreenlightService, func()) {
	t.Helper()

	client, conn, cleanup := startMockNode(t, node)
	ctx, cancel := context.WithCancel(context.Background())

	svc := &GreenlightService{
		ctx:     ctx,
		cancel:  cancel,
		client:  client,
		conn:    conn,
		config:  Config{Network: "testnet"},
		workDir: workDir,
	}

	info, err := svc.GetInfo(ctx)
	if err != nil {
		cleanup()
		t.Fatalf("GetInfo failed: %v", err)
	}
	svc.pubkey = info.Pubkey

	return svc, func() {
		cancel()
		cleanup()
	}
}

type capturePublisher struct {
	mu     sync.Mutex
	events []*events.Event
}

func (c *capturePublisher) RegisterSubscriber(listener events.EventSubscriber) {}
func (c *capturePublisher) RemoveSubscriber(listener events.EventSubscriber)   {}
func (c *capturePublisher) Publish(e *events.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, e)
}

func (c *capturePublisher) PublishSync(e *events.Event) {
	c.Publish(e)
}

func (c *capturePublisher) SetGlobalProperty(key string, value interface{}) {}

func (c *capturePublisher) waitForEvent(eventName string, timeout time.Duration) *events.Event {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		for i, e := range c.events {
			if e.Event == eventName {
				c.events = append(c.events[:i], c.events[i+1:]...)
				c.mu.Unlock()
				return e
			}
		}
		c.mu.Unlock()
		time.Sleep(25 * time.Millisecond)
	}
	return nil
}

// --- tests ---

func TestGetInfo(t *testing.T) {
	node := newMockNode()
	svc, cleanup := newTestService(t, node)
	defer cleanup()

	info, err := svc.GetInfo(context.Background())
	if err != nil {
		t.Fatalf("GetInfo failed: %v", err)
	}
	if info.Network != "bitcoin" {
		t.Errorf("unexpected network: %s", info.Network)
	}
	if len(info.Pubkey) != 66 {
		t.Errorf("unexpected pubkey length: %s", info.Pubkey)
	}
	if svc.GetPubkey() != info.Pubkey {
		t.Errorf("pubkey mismatch")
	}
}

func TestSendPaymentSync(t *testing.T) {
	node := newMockNode()
	node.xpayPreimage = []byte("0123456789abcdef0123456789abcdef")
	hash := sha256.Sum256(node.xpayPreimage)
	svc, cleanup := newTestService(t, node)
	defer cleanup()

	resp, err := svc.SendPaymentSync(makeTestInvoice(t, testInvoiceOpts{amountMsat: 1000, paymentHash: &hash}), nil)
	if err != nil {
		t.Fatalf("SendPaymentSync failed: %v", err)
	}
	if resp.Preimage == "" {
		t.Errorf("expected preimage")
	}
	if resp.FeeMsat != 10 {
		t.Errorf("expected fee 10, got %d", resp.FeeMsat)
	}
}

func TestSendKeysend(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()

	// empty preimage: original path
	resp, err := svc.SendKeysend(1000, "02f1d2e5f1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d", nil, "")
	if err != nil {
		t.Fatalf("SendKeysend failed: %v", err)
	}
	if resp.FeeMsat != 5 {
		t.Errorf("expected fee 5, got %d", resp.FeeMsat)
	}

	// non-empty preimage: the hub's transactions service always passes one,
	// so it must be accepted (CLN derives its own) — not rejected like the
	// upstream CLN backend bug that broke every NIP-47 pay_keysend.
	resp2, err := svc.SendKeysend(2000, "02f1d2e5f1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d", nil, "1111111111111111111111111111111111111111111111111111111111111111")
	if err != nil {
		t.Fatalf("SendKeysend with caller preimage failed: %v", err)
	}
	if resp2.FeeMsat != 5 {
		t.Errorf("expected fee 5, got %d", resp2.FeeMsat)
	}
}

func TestMakeAndLookupInvoice(t *testing.T) {
	node := newMockNode()
	svc, cleanup := newTestService(t, node)
	defer cleanup()

	tx, err := svc.MakeInvoice(context.Background(), 100000, "test invoice", "", 3600, nil)
	if err != nil {
		t.Fatalf("MakeInvoice failed: %v", err)
	}
	if tx.PaymentHash == "" {
		t.Errorf("expected payment hash")
	}
	if tx.Preimage == "" {
		t.Errorf("expected preimage")
	}
	if tx.Invoice == "" {
		t.Errorf("expected bolt11")
	}

	// lookup before payment: unpaid
	lookedUp, err := svc.LookupInvoice(context.Background(), tx.PaymentHash)
	if err != nil {
		t.Fatalf("LookupInvoice failed: %v", err)
	}
	if lookedUp.AmountMsat != 100000 {
		t.Errorf("expected 100000 msat, got %d", lookedUp.AmountMsat)
	}
	if lookedUp.SettledAt != nil {
		t.Errorf("expected unpaid invoice")
	}

	// simulate node receiving payment, lookup again: settled
	node.markPaid(tx.PaymentHash)
	lookedUp, err = svc.LookupInvoice(context.Background(), tx.PaymentHash)
	if err != nil {
		t.Fatalf("LookupInvoice failed: %v", err)
	}
	if lookedUp.SettledAt == nil {
		t.Errorf("expected settled invoice")
	}
	if lookedUp.Preimage != tx.Preimage {
		t.Errorf("preimage mismatch")
	}
}

func TestMakeInvoiceWithDescriptionHash(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()

	// matching hash: ok
	tx, err := svc.MakeInvoice(context.Background(), 1000, "desc", "97864e878fe129a3d4c35681c3ad4b12743f04f7cd705643f2fa1142dfede601", 3600, nil)
	if err != nil {
		t.Fatalf("MakeInvoice with valid hash failed: %v", err)
	}
	if tx.DescriptionHash == "" {
		t.Errorf("expected description hash")
	}

	// LDK parity: with a description the hash is not used for the invoice
	// (d tag) and is not checked against it
	_, err = svc.MakeInvoice(context.Background(), 1000, "desc", "0000000000000000000000000000000000000000000000000000000000000000", 3600, nil)
	if err != nil {
		t.Errorf("description plus any hash must succeed like LDK: %v", err)
	}
}

func TestGetBalances(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()

	balances, err := svc.GetBalances(context.Background(), false)
	if err != nil {
		t.Fatalf("GetBalances failed: %v", err)
	}
	if balances.Onchain.TotalSat != 5000 {
		t.Errorf("expected onchain total 5000, got %d", balances.Onchain.TotalSat)
	}
	if balances.Lightning.TotalSpendableMsat != 145000 {
		t.Errorf("expected spendable 145000, got %d", balances.Lightning.TotalSpendableMsat)
	}
	if balances.Lightning.NextMaxSpendableMsat != 145000 {
		t.Errorf("expected next max spendable 145000, got %d", balances.Lightning.NextMaxSpendableMsat)
	}
	if balances.Lightning.TotalReceivableMsat != 49000000 {
		t.Errorf("expected receivable 49000000, got %d", balances.Lightning.TotalReceivableMsat)
	}
}

func TestListChannels(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()

	channels, err := svc.ListChannels(context.Background())
	if err != nil {
		t.Fatalf("ListChannels failed: %v", err)
	}
	if len(channels) != 1 {
		t.Fatalf("expected 1 channel, got %d", len(channels))
	}
	ch := channels[0]
	if !ch.Active {
		t.Errorf("expected active channel")
	}
	if !ch.IsOutbound {
		t.Errorf("expected outbound channel")
	}
	if ch.LocalBalanceMsat != 150000 {
		t.Errorf("expected local balance 150000, got %d", ch.LocalBalanceMsat)
	}
	if ch.RemoteBalanceMsat != 50000 {
		t.Errorf("expected remote balance 50000, got %d", ch.RemoteBalanceMsat)
	}
	if ch.Confirmations == nil || *ch.Confirmations != 40001 {
		t.Errorf("unexpected confirmations: %v", ch.Confirmations)
	}
}

func TestListOnchainTransactions(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()

	txs, err := svc.ListOnchainTransactions(context.Background())
	if err != nil {
		t.Fatalf("ListOnchainTransactions failed: %v", err)
	}
	if len(txs) != 1 {
		t.Fatalf("expected 1 tx, got %d", len(txs))
	}
	if txs[0].Type != "incoming" {
		t.Errorf("expected incoming, got %s", txs[0].Type)
	}
	if txs[0].AmountSat != 1000 {
		t.Errorf("expected 1000 sats, got %d", txs[0].AmountSat)
	}
}

func (m *mockNode) ListTransactions(ctx context.Context, req *clngrpc.ListtransactionsRequest) (*clngrpc.ListtransactionsResponse, error) {
	if m.walletTxs != nil {
		return m.walletTxs, nil
	}
	return &clngrpc.ListtransactionsResponse{}, nil
}

// Greenlight has no bookkeeper plugin: the list is built from the wallet.
func TestListOnchainTransactions_NoBookkeeperFallback(t *testing.T) {
	node := newMockNode()
	node.bkprErr = errors.New(`Error calling method BkprListAccountEvents: RpcError { code: Some(-32601), message: "Unknown command 'bkpr-listaccountevents'", data: None }`)
	fundingTx := "1111111111111111111111111111111111111111111111111111111111111111"
	sendTx := "2222222222222222222222222222222222222222222222222222222222222222"
	node.fundsOverride = &clngrpc.ListfundsResponse{Outputs: []*clngrpc.ListfundsOutputs{
		{Txid: mustHex(fundingTx), Output: 1, AmountMsat: &clngrpc.Amount{Msat: 50_000_000}, Status: clngrpc.ListfundsOutputs_SPENT},
		{Txid: mustHex(sendTx), Output: 1, AmountMsat: &clngrpc.Amount{Msat: 9_696_000}, Status: clngrpc.ListfundsOutputs_UNCONFIRMED},
	}}
	node.walletTxs = &clngrpc.ListtransactionsResponse{Transactions: []*clngrpc.ListtransactionsTransactions{
		{Hash: mustHex(fundingTx), Blockheight: 839990,
			Inputs:  []*clngrpc.ListtransactionsTransactionsInputs{{Txid: mustHex("33" + fundingTx[2:]), Index: 0}},
			Outputs: []*clngrpc.ListtransactionsTransactionsOutputs{{Index: 0, AmountMsat: &clngrpc.Amount{Msat: 1}}, {Index: 1, AmountMsat: &clngrpc.Amount{Msat: 50_000_000}}}},
		{Hash: mustHex(sendTx),
			Inputs:  []*clngrpc.ListtransactionsTransactionsInputs{{Txid: mustHex(fundingTx), Index: 1}},
			Outputs: []*clngrpc.ListtransactionsTransactionsOutputs{{Index: 0, AmountMsat: &clngrpc.Amount{Msat: 40_000_000}}, {Index: 1, AmountMsat: &clngrpc.Amount{Msat: 9_696_000}}}},
		{Hash: mustHex("44" + fundingTx[2:])}, // not ours
	}}
	svc, cleanup := newTestService(t, node)
	defer cleanup()

	txs, err := svc.ListOnchainTransactions(context.Background())
	if err != nil {
		t.Fatalf("ListOnchainTransactions failed: %v", err)
	}
	if len(txs) != 2 {
		t.Fatalf("expected 2 txs, got %d: %+v", len(txs), txs)
	}
	byID := map[string]lnclient.OnchainTransaction{}
	for _, tx := range txs {
		byID[tx.TxId] = tx
	}
	in, out := byID[fundingTx], byID[sendTx]
	if in.Type != "incoming" || in.AmountSat != 50_000 || in.State != "confirmed" || in.NumConfirmations == 0 {
		t.Errorf("unexpected incoming tx: %+v", in)
	}
	// 50,000 in - 9,696 change = 40,304 (40,000 sent + 304 fee)
	if out.Type != "outgoing" || out.AmountSat != 40_304 || out.State != "unconfirmed" {
		t.Errorf("unexpected outgoing tx: %+v", out)
	}
}

func TestRedeemOnchainFunds(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()

	txid, err := svc.RedeemOnchainFunds(context.Background(), "bc1qtest", 1000, nil, false)
	if err != nil {
		t.Fatalf("RedeemOnchainFunds failed: %v", err)
	}
	if len(txid) != 64 {
		t.Errorf("expected txid, got %s", txid)
	}

	// sendAll
	_, err = svc.RedeemOnchainFunds(context.Background(), "bc1qtest", 0, nil, true)
	if err != nil {
		t.Fatalf("RedeemOnchainFunds(sendAll) failed: %v", err)
	}
}

func TestSignMessage(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()

	// SignMessage is deliberately unsupported: the Greenlight signer
	// intentionally blocks signmessage (GL#739; see SignMessage).
	_, err := svc.SignMessage(context.Background(), "hello")
	if err == nil || err.Error() != "Greenlight doesn't support message signing yet" {
		t.Fatalf("expected clear unsupported error, got %v", err)
	}
}

func TestMakeOffer(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()

	offer, err := svc.MakeOffer(context.Background(), "test offer")
	if err != nil {
		t.Fatalf("MakeOffer failed: %v", err)
	}
	if !strings.HasPrefix(offer, "lno1") {
		t.Errorf("expected bolt12 offer, got %s", offer)
	}
}

func TestHoldInvoicesUnsupported(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()

	const want = "Greenlight doesn't support hold invoices yet"
	if _, err := svc.MakeHoldInvoice(context.Background(), 1000, "hold", "", 3600, "00", nil); err == nil || err.Error() != want {
		t.Errorf("MakeHoldInvoice: want %q, got %v", want, err)
	}
	if err := svc.SettleHoldInvoice(context.Background(), "00"); err == nil || err.Error() != want {
		t.Errorf("SettleHoldInvoice: want %q, got %v", want, err)
	}
	if err := svc.CancelHoldInvoice(context.Background(), "00"); err == nil || err.Error() != want {
		t.Errorf("CancelHoldInvoice: want %q, got %v", want, err)
	}
}

func TestSupportedMethodsAndNotifications(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()

	methods := svc.GetSupportedNIP47Methods()
	if len(methods) == 0 {
		t.Errorf("expected supported methods")
	}
	for _, m := range methods {
		if m == models.SIGN_MESSAGE_METHOD {
			t.Errorf("sign_message must not be advertised: it freezes the node (see SignMessage)")
		}
	}
	// push tier: pump covers incoming payments with persisted index catch-up
	notifications := svc.GetSupportedNIP47NotificationTypes()
	if len(notifications) != 2 || notifications[0] != "payment_received" || notifications[1] != "payment_sent" {
		t.Errorf("expected payment_received notification type, got %v", notifications)
	}
}

func TestWaitAnyInvoicePump(t *testing.T) {
	node := newMockNode()
	svc, cleanup := newTestService(t, node)
	defer cleanup()

	cap := &capturePublisher{}
	svc.eventPublisher = cap
	svc.pumpRetryDelay = 100 * time.Millisecond
	go svc.waitForInvoices(svc.ctx)

	tx, err := svc.MakeInvoice(context.Background(), 100000, "pump test", "", 3600, nil)
	if err != nil {
		t.Fatalf("MakeInvoice failed: %v", err)
	}

	// no event before payment
	if event := cap.waitForEvent("nwc_lnclient_payment_received", 300*time.Millisecond); event != nil {
		t.Fatalf("unexpected event before payment")
	}

	node.markPaid(tx.PaymentHash)

	event := cap.waitForEvent("nwc_lnclient_payment_received", 3*time.Second)
	if event == nil {
		t.Fatal("expected nwc_lnclient_payment_received event")
	}
	propTx, ok := event.Properties.(*lnclient.Transaction)
	if !ok {
		t.Fatalf("expected *lnclient.Transaction properties, got %T", event.Properties)
	}
	if propTx.PaymentHash != tx.PaymentHash {
		t.Errorf("payment hash mismatch: %s != %s", propTx.PaymentHash, tx.PaymentHash)
	}
	if propTx.SettledAt == nil {
		t.Errorf("expected settled transaction")
	}
	if propTx.AmountMsat != 100000 {
		t.Errorf("expected 100000 msat, got %d", propTx.AmountMsat)
	}

	// state persisted (after publish) so a restart resumes from this index
	var state uint64
	var err2 error
	for i := 0; i < 50; i++ {
		if state, err2 = svc.loadPumpState(); err2 == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	err = err2
	if err != nil {
		t.Fatalf("failed to load pump state: %v", err)
	}
	if state == 0 {
		t.Errorf("expected persisted pay index > 0")
	}
}

func TestWaitAnyInvoicePumpRestartCatchUp(t *testing.T) {
	node := newMockNode()
	workDir := t.TempDir()

	// "first run": invoice 1 was paid and processed (pay index 1), then the hub went down
	svc1, cleanup1 := newTestServiceWithWorkDir(t, node, workDir)
	tx1, err := svc1.MakeInvoice(context.Background(), 10000, "processed 1", "", 3600, nil)
	if err != nil {
		t.Fatalf("MakeInvoice failed: %v", err)
	}
	node.markPaid(tx1.PaymentHash) // pay index 1
	if err := svc1.savePumpState(1); err != nil {
		t.Fatalf("failed to save pump state: %v", err)
	}
	// while down, two more invoices got paid (indexes 2 and 3)
	tx2, err := svc1.MakeInvoice(context.Background(), 20000, "catchup 2", "", 3600, nil)
	if err != nil {
		t.Fatalf("MakeInvoice failed: %v", err)
	}
	tx3, err := svc1.MakeInvoice(context.Background(), 30000, "catchup 3", "", 3600, nil)
	if err != nil {
		t.Fatalf("MakeInvoice failed: %v", err)
	}
	node.markPaid(tx2.PaymentHash)
	node.markPaid(tx3.PaymentHash)
	cleanup1()

	// "restart": fresh service, same workdir, pump resumes from index 1
	svc2, cleanup2 := newTestServiceWithWorkDir(t, node, workDir)
	defer cleanup2()

	cap := &capturePublisher{}
	svc2.eventPublisher = cap
	svc2.pumpRetryDelay = 100 * time.Millisecond
	go svc2.waitForInvoices(svc2.ctx)

	// both missed payments must be replayed, in order
	event2 := cap.waitForEvent("nwc_lnclient_payment_received", 3*time.Second)
	if event2 == nil {
		t.Fatal("expected catch-up event for first missed payment")
	}
	if propTx, ok := event2.Properties.(*lnclient.Transaction); !ok || propTx.PaymentHash != tx2.PaymentHash {
		t.Fatalf("expected payment hash %s in first catch-up event", tx2.PaymentHash)
	}

	event3 := cap.waitForEvent("nwc_lnclient_payment_received", 3*time.Second)
	if event3 == nil {
		t.Fatal("expected catch-up event for second missed payment")
	}
	if propTx, ok := event3.Properties.(*lnclient.Transaction); !ok || propTx.PaymentHash != tx3.PaymentHash {
		t.Fatalf("expected payment hash %s in second catch-up event", tx3.PaymentHash)
	}

	// index advanced past both
	state, err := svc2.loadPumpState()
	if err != nil {
		t.Fatalf("failed to load pump state: %v", err)
	}
	if state < 3 {
		t.Errorf("expected pump state >= 3, got %d", state)
	}
}

func TestStreamIncomingKeysend(t *testing.T) {
	node := newMockNode()
	svc, cleanup := newTestService(t, node)
	defer cleanup()

	cap := &capturePublisher{}
	svc.eventPublisher = cap
	go svc.streamIncoming(svc.ctx)

	// give the subscription a moment to establish
	time.Sleep(300 * time.Millisecond)

	preimage := make([]byte, 32)
	for i := range preimage {
		preimage[i] = byte(i)
	}
	hash := sha256.Sum256(preimage)
	paymentHash := hash[:]
	appPubkey := []byte("02f1d2e5f1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d")

	// keysend with app-specific TLV record (NIP-47 apps use type 5482373484)
	node.keysendCh <- encodeIncomingPaymentForTest(preimage, paymentHash, 4242, 5482373484, appPubkey, "")

	event := cap.waitForEvent("nwc_lnclient_payment_received", 3*time.Second)
	if event == nil {
		t.Fatal("expected keysend payment event")
	}
	tx, ok := event.Properties.(*lnclient.Transaction)
	if !ok {
		t.Fatalf("expected *lnclient.Transaction properties, got %T", event.Properties)
	}
	if tx.PaymentHash != hex.EncodeToString(paymentHash) {
		t.Errorf("payment hash mismatch: %s", tx.PaymentHash)
	}
	if tx.Preimage != hex.EncodeToString(preimage) {
		t.Errorf("preimage mismatch: %s", tx.Preimage)
	}
	if tx.AmountMsat != 4242 {
		t.Errorf("expected 4242 msat, got %d", tx.AmountMsat)
	}
	if tx.Type != "incoming" {
		t.Errorf("expected incoming transaction, got %s", tx.Type)
	}
	tlvRecords, ok := tx.Metadata["tlv_records"].([]lnclient.TLVRecord)
	if !ok || len(tlvRecords) != 1 {
		t.Fatalf("expected one tlv record, got %#v", tx.Metadata["tlv_records"])
	}
	if tlvRecords[0].Type != 5482373484 {
		t.Errorf("expected tlv type 5482373484, got %d", tlvRecords[0].Type)
	}
	if tlvRecords[0].Value != hex.EncodeToString(appPubkey) {
		t.Errorf("tlv value mismatch: %s", tlvRecords[0].Value)
	}

	// invoice payments (non-empty bolt11) must NOT be published here:
	// they belong to the WaitAnyInvoice pump, publishing both would create
	// duplicate transactions in the hub
	node.keysendCh <- encodeIncomingPaymentForTest(preimage, paymentHash, 999, 0, nil, "lnbc999...")
	if event := cap.waitForEvent("nwc_lnclient_payment_received", 500*time.Millisecond); event != nil {
		t.Fatal("invoice payment must not be published by the keysend stream")
	}
}

func TestGetNodeConnectionInfoAndStatus(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()

	connInfo, err := svc.GetNodeConnectionInfo(context.Background())
	if err != nil {
		t.Fatalf("GetNodeConnectionInfo failed: %v", err)
	}
	if len(connInfo.Pubkey) != 66 {
		t.Errorf("unexpected pubkey: %s", connInfo.Pubkey)
	}

	status, err := svc.GetNodeStatus(context.Background())
	if err != nil {
		t.Fatalf("GetNodeStatus failed: %v", err)
	}
	if !status.IsReady {
		t.Errorf("expected node ready")
	}
}

func TestListPeersAndNetworkGraph(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()

	peers, err := svc.ListPeers(context.Background())
	if err != nil {
		t.Fatalf("ListPeers failed: %v", err)
	}
	if len(peers) != 1 {
		t.Fatalf("expected 1 peer, got %d", len(peers))
	}
	if peers[0].Address != "1.2.3.4" {
		t.Errorf("unexpected peer address: %s", peers[0].Address)
	}

	graph, err := svc.GetNetworkGraph(context.Background(), []string{"02f1d2e5f1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d"})
	if err != nil {
		t.Fatalf("GetNetworkGraph failed: %v", err)
	}
	if graphMap, ok := graph.(map[string]interface{}); !ok || len(graphMap) == 0 {
		t.Errorf("expected network graph")
	}
}

func TestConnectionManagement(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()

	if err := svc.ConnectPeer(context.Background(), &lnclient.ConnectPeerRequest{
		Pubkey:  "02f1d2e5f1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d",
		Address: "1.2.3.4",
		Port:    9735,
	}); err != nil {
		t.Fatalf("ConnectPeer failed: %v", err)
	}
	if err := svc.DisconnectPeer(context.Background(), "02f1d2e5f1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d"); err != nil {
		t.Fatalf("DisconnectPeer failed: %v", err)
	}
}

func TestLoadTLSCredentials(t *testing.T) {
	dir := t.TempDir()

	// generate a self-signed CA + client cert/key
	caPEM := genCert(t, dir, "ca", true)
	_ = genCert(t, dir, "client", false)

	serverCA, err := os.ReadFile(filepath.Join(dir, "ca.pem"))
	if err != nil {
		t.Fatalf("failed to read ca.pem: %v", err)
	}
	if !strings.Contains(string(serverCA), "BEGIN CERTIFICATE") {
		t.Errorf("unexpected ca.pem content")
	}
	_ = caPEM

	tlsConfig, err := loadTLSCredentials(dir, "gl1mocknode.gl.blckstrm.com")
	if err != nil {
		t.Fatalf("loadTLSCredentials failed: %v", err)
	}
	if tlsConfig.ServerName != "gl1mocknode.gl.blckstrm.com" {
		t.Errorf("unexpected server name: %s", tlsConfig.ServerName)
	}
	if len(tlsConfig.Certificates) != 1 {
		t.Errorf("expected 1 client certificate, got %d", len(tlsConfig.Certificates))
	}

	// missing files -> error
	if _, err := loadTLSCredentials(t.TempDir(), "cln"); err == nil {
		t.Errorf("expected error for missing creds")
	}
}

func TestHostOf(t *testing.T) {
	cases := map[string]string{
		"gl1abc.gl.blckstrm.com:443": "gl1abc.gl.blckstrm.com",
		"10.0.0.1:21000":             "10.0.0.1",
		"user@host.example.com:9735": "host.example.com",
	}
	for uri, want := range cases {
		if got := hostOf(uri); got != want {
			t.Errorf("hostOf(%s) = %s, want %s", uri, got, want)
		}
	}
}

func TestNormalizeNodeURI(t *testing.T) {
	cases := map[string]string{
		"gl1abc.gl.blckstrm.com:443":         "gl1abc.gl.blckstrm.com:443",
		"https://gl1abc.gl.blckstrm.com:443": "gl1abc.gl.blckstrm.com:443",
		"http://localhost:45813":             "localhost:45813",
		"https://gl1abc.gl.blckstrm.com":     "gl1abc.gl.blckstrm.com",
		"localhost:36511":                    "localhost:36511",
	}
	for uri, want := range cases {
		if got := normalizeNodeURI(uri); got != want {
			t.Errorf("normalizeNodeURI(%s) = %s, want %s", uri, got, want)
		}
	}
}

func genCert(t *testing.T, dir string, name string, isCA bool) []byte {
	t.Helper()
	args := []string{"req", "-x509", "-newkey", "rsa:2048", "-keyout", filepath.Join(dir, name+"-key.pem"),
		"-out", filepath.Join(dir, name+".pem"), "-days", "1", "-nodes", "-subj", "/CN=" + name}
	out, err := exec.Command("openssl", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("openssl failed: %v: %s", err, out)
	}
	pem, err := os.ReadFile(filepath.Join(dir, name+".pem"))
	if err != nil {
		t.Fatalf("failed to read generated cert: %v", err)
	}
	if isCA {
		// reuse the same cert as CA for the test
		if err := os.WriteFile(filepath.Join(dir, "ca.pem"), pem, 0o600); err != nil {
			t.Fatalf("failed to write ca.pem: %v", err)
		}
	} else {
		if err := os.WriteFile(filepath.Join(dir, "client.pem"), pem, 0o600); err != nil {
			t.Fatalf("failed to write client.pem: %v", err)
		}
		key, err := os.ReadFile(filepath.Join(dir, name+"-key.pem"))
		if err != nil {
			t.Fatalf("failed to read client key: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "client-key.pem"), key, 0o600); err != nil {
			t.Fatalf("failed to write client-key.pem: %v", err)
		}
	}
	return pem
}

func TestChannelManagement(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()

	resp, err := svc.OpenChannel(context.Background(), &lnclient.OpenChannelRequest{
		Pubkey:     "02f1d2e5f1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d",
		AmountSats: 100000,
		Public:     true,
	})
	if err != nil {
		t.Fatalf("OpenChannel failed: %v", err)
	}
	if len(resp.FundingTxId) != 64 {
		t.Errorf("expected funding txid, got %s", resp.FundingTxId)
	}

	if err := svc.CloseChannel(context.Background(), &lnclient.CloseChannelRequest{
		ChannelId: "ab01cd02ef030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e",
		Force:     false,
	}); err != nil {
		t.Fatalf("CloseChannel failed: %v", err)
	}

	if err := svc.UpdateChannel(context.Background(), &lnclient.UpdateChannelRequest{
		ChannelId:                           "ab01cd02ef030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e",
		ForwardingFeeBaseMsat:               1000,
		ForwardingFeeProportionalMillionths: 1,
	}); err != nil {
		t.Fatalf("UpdateChannel failed: %v", err)
	}
}

func TestConfirmationsRequiredFromStatus(t *testing.T) {
	n, errStr := confirmationsRequiredFromStatus([]string{"CHANNELD_AWAITING_LOCKIN:Funding needs 2 more confirmations to be ready."})
	if errStr != nil || n != 2 {
		t.Fatalf("want 2, nil; got %d, %v", n, errStr)
	}
	n, errStr = confirmationsRequiredFromStatus([]string{
		"CHANNELD_AWAITING_LOCKIN:Reconnected, and reestablished.",
		"CHANNELD_AWAITING_LOCKIN:Channel ready for use.",
	})
	if errStr != nil || n != 0 {
		t.Fatalf("want 0, nil after channel_ready; got %d, %v", n, errStr)
	}
	if _, errStr = confirmationsRequiredFromStatus([]string{"CHANNELD_AWAITING_LOCKIN:Sent reestablish, waiting for theirs"}); errStr == nil {
		t.Fatal("want an error when no confirmation status is present")
	}
}

func (m *mockNode) SignInvoice(ctx context.Context, req *clngrpc.SigninvoiceRequest) (*clngrpc.SigninvoiceResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.signErr != nil {
		return nil, m.signErr
	}
	m.signedBolt11 = append(m.signedBolt11, req.Invstring)
	if m.real != nil {
		b, err := m.real.resign(req.Invstring)
		if err != nil {
			return nil, err
		}
		return &clngrpc.SigninvoiceResponse{Bolt11: b}, nil
	}
	return &clngrpc.SigninvoiceResponse{Bolt11: req.Invstring}, nil
}

func (m *mockNode) DelDatastore(ctx context.Context, req *clngrpc.DeldatastoreRequest) (*clngrpc.DeldatastoreResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deletedKeys = append(m.deletedKeys, req.Key)
	return &clngrpc.DeldatastoreResponse{}, nil
}
