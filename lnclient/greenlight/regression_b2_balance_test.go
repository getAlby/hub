package greenlight

import (
	"testing"

	"github.com/getAlby/hub/lnclient/cln/clngrpc"
)

// Regression B2 (live testnet, 2026-12-03): after a 5,000 sat self-send
// from a 15,057 sat UTXO the balance showed 29,971 sat total. ListFunds
// keeps the spent input (reserved) next to the new unconfirmed outputs.
func TestB2OnchainBalanceDoesNotDoubleCountReservedInputs(t *testing.T) {
	node := newMockNode()
	tx := func(b byte) []byte { h := make([]byte, 32); h[0] = b; return h }
	node.fundsOverride = &clngrpc.ListfundsResponse{Outputs: []*clngrpc.ListfundsOutputs{
		{AmountMsat: &clngrpc.Amount{Msat: 15_057_000}, Status: clngrpc.ListfundsOutputs_CONFIRMED, Reserved: true, Txid: tx(1)},
		{AmountMsat: &clngrpc.Amount{Msat: 5_000_000}, Status: clngrpc.ListfundsOutputs_UNCONFIRMED, Txid: tx(2), Output: 0},
		{AmountMsat: &clngrpc.Amount{Msat: 9_914_000}, Status: clngrpc.ListfundsOutputs_UNCONFIRMED, Txid: tx(2), Output: 1},
	}}
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	b, err := svc.GetOnchainBalance(svc.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if b.TotalSat != 14_914 {
		t.Fatalf("total must be the real wallet value 14914, got %d", b.TotalSat)
	}
	if b.SpendableSat != 0 {
		t.Fatalf("nothing is confirmed and unreserved, spendable must be 0, got %d", b.SpendableSat)
	}
	if b.ReservedSat != 15_057 {
		t.Fatalf("reserved must stay visible, got %d", b.ReservedSat)
	}
}
