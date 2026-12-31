package greenlight

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strconv"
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
// The About page expects pubkey@host:port, like LDK returns. It splits on "@"
// to link the pubkey to mempool and prints the whole value below. A value
// without "@" is printed as plain text, twice. So this never returns a label:
// it returns pubkey@host:port, or "" when no LSP is known, which hides the
// entry.
//
// Where the LSP comes from, in order:
//  1. GREENLIGHT_LSPS2_LSP_ID, when the operator pins the LSP.
//  2. ["lsps","client",<lsp>], written by the hub-side LSPS2 client. It is
//     removed again once the JIT invoice settles, so it is often absent.
//  3. ["gl","jit_channels",<label>], written by gl-plugin for every JIT
//     invoice it negotiates (LspInvoice). It records the lsp_id and stays.
const (
	lsps2SourceLookupTimeout = 3 * time.Second
)

// NOTE: the chain data source is intentionally NOT provided here.
// It is a Hub-level setting (BITCOIND_RPC_HOST / ESPLORA_SERVER /
// ELECTRUM_SERVER) shared by every backend, so api.GetInfo derives it from
// config for Greenlight exactly as it does for LDK. Reporting "hosted" here
// would hide the real electrum/esplora endpoint from the About page.

// GetLiquiditySourceLsps2 implements the api.lsps2SourceProvider capability.
func (g *GreenlightService) GetLiquiditySourceLsps2() string {
	if g.client == nil {
		return ""
	}
	if g.config.Lsps2LspNodeId != "" {
		return g.lsps2SourceForPubkey(g.config.Lsps2LspNodeId)
	}

	ctx, cancel := context.WithTimeout(g.ctx, lsps2SourceLookupTimeout)
	defer cancel()

	if pubkey := g.lspFromApprovals(ctx); pubkey != "" {
		return g.lsps2SourceForPubkey(pubkey)
	}
	if pubkey := g.lspFromPluginJitRecords(ctx); pubkey != "" {
		return g.lsps2SourceForPubkey(pubkey)
	}
	return ""
}

// lspFromApprovals returns the LSP recorded in ["lsps","client",<pubkey>], or "".
func (g *GreenlightService) lspFromApprovals(ctx context.Context) string {
	// ListDatastore returns the child records when the key is a prefix.
	resp, err := g.client.ListDatastore(ctx, &clngrpc.ListdatastoreRequest{
		Key: []string{"lsps", "client"},
	})
	if err != nil {
		return ""
	}
	var pubkeys []string
	for _, entry := range resp.GetDatastore() {
		if len(entry.GetKey()) != 3 || entry.GetKey()[0] != "lsps" || entry.GetKey()[1] != "client" {
			continue
		}
		if pubkey := entry.GetKey()[2]; validPubkeyHex(pubkey) {
			pubkeys = append(pubkeys, pubkey)
		}
	}
	if len(pubkeys) == 0 {
		return ""
	}
	sort.Strings(pubkeys) // deterministic when more than one historical LSP exists
	return pubkeys[0]
}

// lspFromPluginJitRecords returns the LSP of the most recent JIT invoice that
// gl-plugin negotiated, or "".
func (g *GreenlightService) lspFromPluginJitRecords(ctx context.Context) string {
	resp, err := g.client.ListDatastore(ctx, &clngrpc.ListdatastoreRequest{
		Key: []string{"gl", "jit_channels"},
	})
	if err != nil {
		return ""
	}
	best, bestGen := "", uint64(0)
	for _, entry := range resp.GetDatastore() {
		key := entry.GetKey()
		if len(key) != 3 || key[0] != "gl" || key[1] != "jit_channels" {
			continue
		}
		var meta struct {
			LspID string `json:"lsp_id"`
		}
		if json.Unmarshal([]byte(entry.GetString_()), &meta) != nil || !validPubkeyHex(meta.LspID) {
			continue
		}
		gen := entry.GetGeneration()
		if best == "" || gen > bestGen || (gen == bestGen && meta.LspID < best) {
			best, bestGen = strings.ToLower(meta.LspID), gen
		}
	}
	return best
}

func validPubkeyHex(s string) bool {
	if len(s) != 66 {
		return false
	}
	_, err := decodePubkey(s)
	return err == nil
}

// lsps2SourceForPubkey returns pubkey@host:port. The address comes from the
// connected peer, else from the node's gossip data, else from an address the
// hub remembered for that peer. Without any address it returns the pubkey.
func (g *GreenlightService) lsps2SourceForPubkey(pubkey string) string {
	if strings.Contains(pubkey, "@") {
		return pubkey
	}
	pubkey = strings.ToLower(pubkey)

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

	if id, err := decodePubkey(pubkey); err == nil {
		nodes, err := g.client.ListNodes(ctx, &clngrpc.ListnodesRequest{Id: id})
		if err == nil {
			for _, node := range nodes.GetNodes() {
				if hex.EncodeToString(node.GetNodeid()) != pubkey {
					continue
				}
				for _, a := range node.GetAddresses() {
					if a.GetAddress() != "" && a.GetPort() != 0 &&
						(a.GetItemType() == clngrpc.ListnodesNodesAddresses_IPV4 || a.GetItemType() == clngrpc.ListnodesNodesAddresses_IPV6) {
						return pubkey + "@" + a.GetAddress() + ":" + strconv.FormatUint(uint64(a.GetPort()), 10)
					}
				}
			}
		}
	}

	if addr := g.peerAddress(pubkey); addr != "" {
		return pubkey + "@" + addr
	}
	if st, _ := g.loadChannelState(); st != nil {
		for _, rec := range st.Channels {
			if strings.EqualFold(rec.PeerId, pubkey) && rec.PeerAddress != "" {
				return pubkey + "@" + rec.PeerAddress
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
