package swaps

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BoltzExchange/boltz-client/v2/pkg/boltz"
	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
	"github.com/getAlby/hub/config"
	"github.com/getAlby/hub/constants"
	"github.com/getAlby/hub/db"
	"github.com/getAlby/hub/events"
	"github.com/getAlby/hub/logger"
	"github.com/getAlby/hub/service/keys"
	testsdb "github.com/getAlby/hub/tests/db"
	"github.com/gorilla/websocket"
	"github.com/lightningnetwork/lnd/input"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
)

// testSwapChain is the swap provider and the chain source of a swap. It keeps
// broadcast transactions in its mempool until they are dropped or confirmed.
type testSwapChain struct {
	*httptest.Server

	lock       sync.Mutex
	mempool    map[string]string
	confirmed  map[string]bool
	broadcasts []string
	// providerLookups counts transaction lookups at the swap provider, which
	// fail while providerDown is set
	providerLookups int
	providerDown    bool
}

func newTestSwapChain(t *testing.T) *testSwapChain {
	t.Helper()

	c := &testSwapChain{mempool: map[string]string{}, confirmed: map[string]bool{}}
	mux := http.NewServeMux()

	mux.HandleFunc("GET /v2/ws", func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
			if err := conn.WriteJSON(map[string]any{"event": "subscribe", "channel": "swap.update"}); err != nil {
				return
			}
		}
	})
	mux.HandleFunc("GET /v2/chain/BTC/transaction/{txid}", func(w http.ResponseWriter, r *http.Request) {
		c.lock.Lock()
		defer c.lock.Unlock()
		txId := r.PathValue("txid")
		c.providerLookups++
		txHex, ok := c.mempool[txId]
		if !ok || c.providerDown {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error": "no transaction found"}`))
			return
		}
		confirmations := 0
		if c.confirmed[txId] {
			confirmations = 1
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"hex": txHex, "confirmations": confirmations})
	})
	mux.HandleFunc("POST /v2/chain/BTC/transaction", func(w http.ResponseWriter, r *http.Request) {
		var request boltz.BroadcastTransactionRequest
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &request)
		tx, err := boltz.NewTxFromHex(boltz.CurrencyBtc, request.Hex, nil)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		c.lock.Lock()
		defer c.lock.Unlock()
		c.mempool[tx.Hash()] = request.Hex
		c.broadcasts = append(c.broadcasts, tx.Hash())
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": tx.Hash()})
	})
	mux.HandleFunc("GET /tx/{txid}/hex", func(w http.ResponseWriter, r *http.Request) {
		c.lock.Lock()
		defer c.lock.Unlock()
		txHex, ok := c.mempool[r.PathValue("txid")]
		if !ok {
			http.Error(w, "Transaction not found", http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(txHex))
	})

	c.Server = httptest.NewServer(mux)
	t.Cleanup(c.Close)
	return c
}

func (c *testSwapChain) drop(txId string) {
	c.lock.Lock()
	defer c.lock.Unlock()
	delete(c.mempool, txId)
}

func (c *testSwapChain) confirm(txId string) {
	c.lock.Lock()
	defer c.lock.Unlock()
	c.confirmed[txId] = true
}

func (c *testSwapChain) setProviderDown(down bool) {
	c.lock.Lock()
	defer c.lock.Unlock()
	c.providerDown = down
	c.providerLookups = 0
}

func (c *testSwapChain) providerLookupCount() int {
	c.lock.Lock()
	defer c.lock.Unlock()
	return c.providerLookups
}

func (c *testSwapChain) broadcastTxIds() []string {
	c.lock.Lock()
	defer c.lock.Unlock()
	return append([]string{}, c.broadcasts...)
}

type testSwapKeys struct {
	keys.Keys
	swapKey *btcec.PrivateKey
}

func (k *testSwapKeys) GetSwapKey(swapID uint) (*btcec.PrivateKey, error) { return k.swapKey, nil }

// createLockedSwapOut saves a swap out whose lockup transaction is in the
// mempool of the chain and whose claim transaction was not broadcast yet.
func createLockedSwapOut(t *testing.T, chain *testSwapChain) (*swapsService, *db.Swap) {
	t.Helper()
	logger.Init("4")

	gormDB, err := testsdb.NewDB(t)
	require.NoError(t, err)
	t.Cleanup(func() { testsdb.CloseDB(gormDB) })

	ourKey, err := btcec.NewPrivateKey()
	require.NoError(t, err)
	boltzKey, err := btcec.NewPrivateKey()
	require.NoError(t, err)

	const timeoutBlockHeight = 1000
	preimage := make([]byte, 32)
	preimage[0] = 1
	preimageHash := sha256.Sum256(preimage)

	claimScript, err := txscript.NewScriptBuilder().
		AddOp(txscript.OP_SIZE).AddInt64(32).AddOp(txscript.OP_EQUALVERIFY).
		AddOp(txscript.OP_HASH160).AddData(input.Ripemd160H(preimageHash[:])).AddOp(txscript.OP_EQUALVERIFY).
		AddData(ourKey.PubKey().SerializeCompressed()[1:]).AddOp(txscript.OP_CHECKSIG).
		Script()
	require.NoError(t, err)
	refundScript, err := txscript.NewScriptBuilder().
		AddData(boltzKey.PubKey().SerializeCompressed()[1:]).AddOp(txscript.OP_CHECKSIGVERIFY).
		AddInt64(timeoutBlockHeight).AddOp(txscript.OP_CHECKLOCKTIMEVERIFY).
		Script()
	require.NoError(t, err)

	serializedTree := boltz.SerializedTree{
		ClaimLeaf:  boltz.SerializedLeaf{Version: txscript.BaseLeafVersion, Output: claimScript},
		RefundLeaf: boltz.SerializedLeaf{Version: txscript.BaseLeafVersion, Output: refundScript},
	}
	tree := serializedTree.Deserialize()
	require.NoError(t, tree.Init(boltz.CurrencyBtc, true, ourKey, boltzKey.PubKey()))
	lockupAddress, err := tree.Address(boltz.Regtest, nil)
	require.NoError(t, err)

	decodedLockupAddress, err := btcutil.DecodeAddress(lockupAddress, &chaincfg.RegressionNetParams)
	require.NoError(t, err)
	lockupScript, err := txscript.PayToAddrScript(decodedLockupAddress)
	require.NoError(t, err)
	lockupTx := wire.NewMsgTx(wire.TxVersion)
	lockupTx.AddTxIn(wire.NewTxIn(&wire.OutPoint{Index: 1}, nil, nil))
	lockupTx.AddTxOut(wire.NewTxOut(100_300, lockupScript))
	var lockupTxHex strings.Builder
	require.NoError(t, lockupTx.Serialize(hex.NewEncoder(&lockupTxHex)))
	chain.mempool[lockupTx.TxHash().String()] = lockupTxHex.String()

	treeJson, err := json.Marshal(serializedTree)
	require.NoError(t, err)
	swap := &db.Swap{
		SwapId:             "swap-out",
		Type:               constants.SWAP_TYPE_OUT,
		State:              constants.SWAP_STATE_PENDING,
		DestinationAddress: "bcrt1qw508d6qejxtdg4y5r3zarvary0c5xw7kygt080",
		PaymentHash:        hex.EncodeToString(preimageHash[:]),
		Preimage:           hex.EncodeToString(preimage),
		ReceiveAmountSat:   100_000,
		LockupAddress:      lockupAddress,
		LockupTxId:         lockupTx.TxHash().String(),
		TimeoutBlockHeight: timeoutBlockHeight,
		BoltzPubkey:        hex.EncodeToString(boltzKey.PubKey().SerializeCompressed()),
		SwapTree:           datatypes.JSON(treeJson),
	}
	require.NoError(t, gormDB.Create(swap).Error)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	boltzApi := &boltz.Api{URL: chain.URL}
	return &swapsService{
		ctx:            ctx,
		cfg:            &testConfig{env: &config.AppConfig{EsploraServer: chain.URL}, network: "regtest"},
		db:             gormDB,
		keys:           &testSwapKeys{swapKey: ourKey},
		eventPublisher: events.NewEventPublisher(),
		boltzApi:       boltzApi,
		boltzWs:        boltzApi.NewWebsocket(),
		swapListeners:  make(map[string]chan boltz.SwapUpdate),
	}, swap
}

// startClaimedSwapOut runs the listener of a swap out until its claim
// transaction is broadcast and saved. The returned channel is closed when the
// listener stops.
func startClaimedSwapOut(t *testing.T, chain *testSwapChain) (*swapsService, string, <-chan struct{}) {
	t.Helper()
	originalInterval := claimPollInterval
	claimPollInterval = 50 * time.Millisecond
	svc, swap := createLockedSwapOut(t, chain)

	ctx, cancel := context.WithCancel(svc.ctx)
	svc.ctx = ctx
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.startSwapOutListener(swap)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		claimPollInterval = originalInterval
	})

	var claimTxId string
	require.Eventually(t, func() bool {
		saved, err := svc.GetSwap("swap-out")
		if err != nil {
			return false
		}
		claimTxId = saved.ClaimTxId
		return claimTxId != ""
	}, 10*time.Second, 10*time.Millisecond)
	require.Equal(t, []string{claimTxId}, chain.broadcastTxIds())

	return svc, claimTxId, done
}

func TestSwapOutRebroadcastsDroppedClaim(t *testing.T) {
	chain := newTestSwapChain(t)
	svc, claimTxId, done := startClaimedSwapOut(t, chain)

	chain.drop(claimTxId)
	require.Eventually(t, func() bool { return len(chain.broadcastTxIds()) == 2 }, 10*time.Second, 10*time.Millisecond,
		"a dropped claim transaction should be broadcast again")

	chain.confirm(claimTxId)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		require.Fail(t, "swap out did not finish")
	}

	assert.Equal(t, []string{claimTxId, claimTxId}, chain.broadcastTxIds())
	saved, err := svc.GetSwap("swap-out")
	require.NoError(t, err)
	assert.Equal(t, constants.SWAP_STATE_SUCCESS, saved.State)
	assert.Equal(t, uint64(100_000), saved.ReceiveAmountSat)
}

func TestSwapOutKeepsClaimWhenProviderLookupFails(t *testing.T) {
	chain := newTestSwapChain(t)
	_, claimTxId, _ := startClaimedSwapOut(t, chain)

	// the chain source still knows the claim transaction
	chain.setProviderDown(true)
	require.Eventually(t, func() bool { return chain.providerLookupCount() >= 5 }, 10*time.Second, 10*time.Millisecond)

	assert.Equal(t, []string{claimTxId}, chain.broadcastTxIds())
}
