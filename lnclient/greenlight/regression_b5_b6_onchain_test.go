package greenlight

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/getAlby/hub/lnclient/cln/clngrpc"
)

// B5 (live testnet): on-chain tx timestamps were re-estimated on every call
// (now - depth*600), so a tx's time moved between calls and jumped when it
// confirmed. Times must be fixed at first sighting and survive a restart.
func TestB5_OnchainTxTimesAreStable(t *testing.T) {
	node := newMockNode()
	node.bkprErr = errUnknownBkpr()
	txid := "5555555555555555555555555555555555555555555555555555555555555555"
	node.fundsOverride = &clngrpc.ListfundsResponse{Outputs: []*clngrpc.ListfundsOutputs{
		{Txid: mustHex(txid), Output: 0, AmountMsat: &clngrpc.Amount{Msat: 20_000_000}, Status: clngrpc.ListfundsOutputs_UNCONFIRMED},
	}}
	node.walletTxs = &clngrpc.ListtransactionsResponse{Transactions: []*clngrpc.ListtransactionsTransactions{
		{Hash: mustHex(txid), Outputs: []*clngrpc.ListtransactionsTransactionsOutputs{{Index: 0, AmountMsat: &clngrpc.Amount{Msat: 20_000_000}}}},
	}}
	workDir := t.TempDir()
	svc, cleanup := newTestServiceWithWorkDir(t, node, workDir)

	first := onchainTime(t, svc, txid)
	time.Sleep(1100 * time.Millisecond)

	// the tx confirms
	node.mu.Lock()
	node.walletTxs.Transactions[0].Blockheight = 839999
	node.fundsOverride.Outputs[0].Status = clngrpc.ListfundsOutputs_CONFIRMED
	node.mu.Unlock()
	if got := onchainTime(t, svc, txid); got != first {
		t.Fatalf("tx time moved after confirmation/time passing: %d -> %d", first, got)
	}
	cleanup()

	// restart: same workdir, same time
	svc2, cleanup2 := newTestServiceWithWorkDir(t, node, workDir)
	defer cleanup2()
	if got := onchainTime(t, svc2, txid); got != first {
		t.Fatalf("tx time changed across restart: %d -> %d", first, got)
	}
}

func onchainTime(t *testing.T, svc *GreenlightService, txid string) uint64 {
	t.Helper()
	txs, err := svc.ListOnchainTransactions(context.Background())
	if err != nil {
		t.Fatalf("ListOnchainTransactions: %v", err)
	}
	for _, tx := range txs {
		if tx.TxId == txid {
			return tx.CreatedAt
		}
	}
	t.Fatalf("tx %s not listed: %+v", txid, txs)
	return 0
}

// B6 (live testnet): every "unused address" call minted a new address. LDK
// returns the same address until it is used; so must Greenlight, also
// across restarts, and it must rotate once funds arrive.
func TestB6_UnusedAddressIsStableUntilUsed(t *testing.T) {
	node := newMockNode()
	workDir := t.TempDir()
	svc, cleanup := newTestServiceWithWorkDir(t, node, workDir)
	ctx := context.Background()

	a1, err := svc.GetUnusedOnchainAddress(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a2, _ := svc.GetUnusedOnchainAddress(ctx)
	if a1 != a2 {
		t.Fatalf("unused address changed without use: %s -> %s", a1, a2)
	}
	cleanup()

	svc2, cleanup2 := newTestServiceWithWorkDir(t, node, workDir)
	defer cleanup2()
	if a3, _ := svc2.GetUnusedOnchainAddress(ctx); a3 != a1 {
		t.Fatalf("unused address changed across restart: %s -> %s", a1, a3)
	}

	// funds arrive at a1 -> a fresh address
	addr := a1
	node.mu.Lock()
	node.fundsOverride = &clngrpc.ListfundsResponse{Outputs: []*clngrpc.ListfundsOutputs{
		{Txid: mustHex("66" + a1Pad()), Output: 0, Address: &addr, AmountMsat: &clngrpc.Amount{Msat: 1_000_000}, Status: clngrpc.ListfundsOutputs_UNCONFIRMED},
	}}
	node.mu.Unlock()
	a4, err := svc2.GetUnusedOnchainAddress(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if a4 == a1 {
		t.Fatalf("used address %s handed out again", a1)
	}
	// explicit "new address" always mints
	n1, _ := svc2.GetNewOnchainAddress(ctx)
	n2, _ := svc2.GetNewOnchainAddress(ctx)
	if n1 == n2 {
		t.Fatalf("GetNewOnchainAddress must always be fresh")
	}
}

func a1Pad() string { return "00000000000000000000000000000000000000000000000000000000000000"[:62] }

func errUnknownBkpr() error {
	return errors.New(`Error calling method BkprListAccountEvents: RpcError { code: Some(-32601), message: "Unknown command 'bkpr-listaccountevents'", data: None }`)
}
