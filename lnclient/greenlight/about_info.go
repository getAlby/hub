package greenlight

import (
	"context"
	"encoding/hex"
	"sort"
	"strings"
	"time"

	"github.com/getAlby/hub/lnclient/cln/clngrpc"
)

// About-page metadata for the Greenlight backend.
//
// The Hub's /api/info and /api/jit-channels-info endpoints ask the active
// backend for these values through small optional interfaces. Keeping the
// answers here means the About page can show the same shape for every backend
// without hardcoding a backend type in the API layer.
//
// gl-plugin records the LSP it selected in the node datastore:
// ["lsps","client",<lsp_pubkey>]. Read that and pair it with the peer's
// netaddr, so Greenlight shows the same pubkey@host:port source as LDK
// instead of a generic label. When no LSP has been selected yet, or the
// datastore is unavailable, fall back to the honest generic label.
const (
	greenlightLiquiditySource = "Greenlight plugin-selected LSP"
	lsps2SourceLookupTimeout  = 3 * time.Second
)

// NOTE: the chain data source is intentionally NOT provided here.
// It is a Hub-level setting (BITCOIND_RPC_HOST / ESPLORA_SERVER /
// ELECTRUM_SERVER) shared by every backend, so api.GetInfo derives it from
// config for Greenlight exactly as it does for LDK. Reporting "hosted" here
// would hide the real electrum/esplora endpoint from the About page.

// GetLiquiditySourceLsps2 implements the api.lsps2SourceProvider capability.
func (g *GreenlightService) GetLiquiditySourceLsps2() string {
	if g.client == nil {
		return greenlightLiquiditySource
	}
	if g.config.Lsps2LspNodeId != "" {
		return g.lsps2SourceForPubkey(g.config.Lsps2LspNodeId)
	}

	ctx, cancel := context.WithTimeout(g.ctx, lsps2SourceLookupTimeout)
	defer cancel()

	// ListDatastore returns the child records when the key is a prefix.
	// The plugin writes one ["lsps","client",<pubkey>] entry per selected LSP.
	resp, err := g.client.ListDatastore(ctx, &clngrpc.ListdatastoreRequest{
		Key: []string{"lsps", "client"},
	})
	if err != nil {
		return greenlightLiquiditySource
	}

	var pubkeys []string
	for _, entry := range resp.GetDatastore() {
		if len(entry.GetKey()) != 3 || entry.GetKey()[0] != "lsps" || entry.GetKey()[1] != "client" {
			continue
		}
		pubkey := entry.GetKey()[2]
		if len(pubkey) == 66 {
			pubkeys = append(pubkeys, pubkey)
		}
	}
	if len(pubkeys) == 0 {
		return greenlightLiquiditySource
	}
	sort.Strings(pubkeys) // deterministic when more than one historical LSP exists
	return g.lsps2SourceForPubkey(pubkeys[0])
}

// lsps2SourceForPubkey returns pubkey@host:port when the selected LSP is a
// connected peer, otherwise the pubkey alone. The About page links the pubkey
// to mempool; including the address makes it match the LDK display.
func (g *GreenlightService) lsps2SourceForPubkey(pubkey string) string {
	if strings.Contains(pubkey, "@") {
		return pubkey
	}

	ctx, cancel := context.WithTimeout(g.ctx, lsps2SourceLookupTimeout)
	defer cancel()

	peers, err := g.client.ListPeers(ctx, &clngrpc.ListpeersRequest{})
	if err == nil {
		for _, peer := range peers.GetPeers() {
			if hex.EncodeToString(peer.GetId()) != pubkey {
				continue
			}
			if netaddrs := peer.GetNetaddr(); len(netaddrs) > 0 && netaddrs[0] != "" {
				return pubkey + "@" + netaddrs[0]
			}
		}
	}
	return pubkey
}

// GetLiquiditySourceLsps2PaymentSizeRangeMsat implements the
// api.lsps2PaymentSizeRangeProvider capability. Greenlight's LspInvoice RPC
// exposes only the fee for one invoice, not a fee menu, so the bounds come
// from the operator's verified configuration. 0 means unknown: returning nil
// keeps the UI from enforcing a number we cannot substantiate.
func (g *GreenlightService) GetLiquiditySourceLsps2PaymentSizeRangeMsat() (*uint64, *uint64) {
	var min, max *uint64
	if g.config.JitMinPaymentSizeMsat > 0 {
		v := g.config.JitMinPaymentSizeMsat
		min = &v
	}
	if g.config.JitMaxPaymentSizeMsat > 0 {
		v := g.config.JitMaxPaymentSizeMsat
		max = &v
	}
	return min, max
}
