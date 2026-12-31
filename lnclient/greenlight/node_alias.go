package greenlight

import (
	"context"
	"encoding/hex"
	"strings"
	"time"

	"github.com/getAlby/hub/lnclient/cln/clngrpc"
)

// Node aliases for the Hub UI.
//
// The channels and peers screens show a peer's name from mempool's
// /v1/lightning/nodes/<pubkey>. api.RequestMempoolApi asks the backend for an
// alias through this optional interface when mempool has no answer, so a peer
// whose name the node knows from gossip is not shown as "Unknown".

const nodeAliasLookupTimeout = 3 * time.Second

// Same peers as TESTNET_ONCHAIN_PEERS in frontend/src/hooks/useChannelPeerSuggestions.ts.
// Greenlight's testnet gossip may not contain these nodes.
var testnetPeerAliases = map[string]string{
	"02312627fdf07fbdd7e5ddb136611bdde9b00d26821d14d94891395452f67af248": "1ML.com node ALPHA",
	"038863cf8ab91046230f561cd5b386cbff8309fa02e3f0c3ed161a3aeb64a643b9": "aranguren.org",
	"0225ff2ae6a3d9722b625072503c2f64f6eddb78d739379d2ee55a16b3b0ed0a17": "STRANGEIRON",
	"024422aef49e4ac025a7ffe238f5ce9b66b391f0df231a18d2649755cc960908d6": "testnet.coinbin.org",
}

// GetNodeAlias implements the api node alias fallback capability. It returns
// the alias the node knows for pubkey from gossip, or the name of a listed
// testnet peer, or "".
func (g *GreenlightService) GetNodeAlias(pubkey string) string {
	id, err := decodePubkey(strings.ToLower(pubkey))
	if err != nil {
		return ""
	}
	key := hex.EncodeToString(id)
	known := ""
	if g.config.Network == "testnet" || g.config.Network == "testnet3" {
		known = testnetPeerAliases[key]
	}
	if g.client == nil {
		return known
	}
	parent := g.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, nodeAliasLookupTimeout)
	defer cancel()

	nodes, err := g.client.ListNodes(ctx, &clngrpc.ListnodesRequest{Id: id})
	if err != nil {
		return known
	}
	for _, node := range nodes.GetNodes() {
		if hex.EncodeToString(node.GetNodeid()) == key {
			if alias := strings.TrimSpace(node.GetAlias()); alias != "" {
				return alias
			}
			break
		}
	}
	return known
}
