package greenlight

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/lnclient/cln/clngrpc"
)

func TestOnchainFeesUseMempool(t *testing.T) {
	var fail atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/testnet/api/v1/fees/recommended" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if fail.Load() {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("{\"fastestFee\":2,\"halfHourFee\":1}"))
	}))
	defer server.Close()

	node := newMockNode()
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	svc.config.MempoolApi = server.URL + "/testnet/api"
	ctx := context.Background()
	open := &lnclient.OpenChannelRequest{
		Pubkey:     "02f1d2e5f1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d",
		AmountSats: 100000,
	}

	if _, err := svc.OpenChannel(ctx, open); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RedeemOnchainFunds(ctx, "bc1qtest", 1000, nil, false); err != nil {
		t.Fatal(err)
	}
	node.mu.Lock()
	fund, withdraw := node.lastFundFee, node.lastWithdrawFee
	node.lastFundFee, node.lastWithdrawFee = nil, nil
	node.mu.Unlock()
	if got, ok := fund.GetStyle().(*clngrpc.Feerate_Perkb); !ok || got.Perkb != 2000 {
		t.Errorf("channel fee = %v, want 2 sat/vB", fund)
	}
	if got, ok := withdraw.GetStyle().(*clngrpc.Feerate_Perkb); !ok || got.Perkb != 2000 {
		t.Errorf("withdrawal fee = %v, want 2 sat/vB", withdraw)
	}

	fail.Store(true)
	userRate := uint64(5)
	if _, err := svc.RedeemOnchainFunds(ctx, "bc1qtest", 1000, &userRate, false); err != nil {
		t.Fatalf("user-specified withdrawal fee should not need mempool: %v", err)
	}
	node.mu.Lock()
	withdraw = node.lastWithdrawFee
	node.lastWithdrawFee = nil
	node.mu.Unlock()
	if got, ok := withdraw.GetStyle().(*clngrpc.Feerate_Perkb); !ok || got.Perkb != 5000 {
		t.Errorf("user withdrawal fee = %v, want 5 sat/vB", withdraw)
	}

	if _, err := svc.OpenChannel(ctx, open); err == nil {
		t.Error("expected channel open to fail without a fee estimate")
	}
	if _, err := svc.RedeemOnchainFunds(ctx, "bc1qtest", 1000, nil, false); err == nil {
		t.Error("expected withdrawal to fail without a fee estimate")
	}
	node.mu.Lock()
	defer node.mu.Unlock()
	if node.lastFundFee != nil || node.lastWithdrawFee != nil {
		t.Error("no transaction should be sent without a fee estimate")
	}
}
