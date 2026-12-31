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

	node.mu.Lock()
	prevWithdraw := node.withdrawCalls
	node.mu.Unlock()

	if _, err := svc.OpenChannel(ctx, open); err != nil {
		t.Errorf("channel open should fall back to the node's fee rate: %v", err)
	}
	if _, err := svc.RedeemOnchainFunds(ctx, "bc1qtest", 1000, nil, false); err != nil {
		t.Errorf("withdrawal should fall back to the node's fee rate: %v", err)
	}
	node.mu.Lock()
	defer node.mu.Unlock()
	if node.lastFundFee != nil {
		t.Errorf("channel fallback fee = %v, want no fee rate", node.lastFundFee)
	}
	if node.withdrawCalls != prevWithdraw+1 || node.lastWithdrawFee != nil {
		t.Errorf("withdrawal fallback: calls %d -> %d, fee %v; want one call with no fee rate", prevWithdraw, node.withdrawCalls, node.lastWithdrawFee)
	}
}
