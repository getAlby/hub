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

// GetNodeAlias implements the api node alias fallback capability. It returns
// the alias the node knows for pubkey from gossip, or "".
func (g *GreenlightService) GetNodeAlias(pubkey string) string {
	if g.client == nil {
		return ""
	}
	id, err := decodePubkey(strings.ToLower(pubkey))
	if err != nil {
		return ""
	}
	parent := g.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, nodeAliasLookupTimeout)
	defer cancel()

	nodes, err := g.client.ListNodes(ctx, &clngrpc.ListnodesRequest{Id: id})
	if err != nil {
		return ""
	}
	for _, node := range nodes.GetNodes() {
		if hex.EncodeToString(node.GetNodeid()) == hex.EncodeToString(id) {
			return strings.TrimSpace(node.GetAlias())
		}
	}
	return ""
}
