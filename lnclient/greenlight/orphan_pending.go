package greenlight

import (
	"context"
	"encoding/hex"
	"time"

	"github.com/getAlby/hub/events"
	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/lnclient/cln/clngrpc"
	"github.com/getAlby/hub/logger"
)

func payStatusName(s clngrpc.ListpaysPays_ListpaysPaysStatus) string {
	switch s {
	case clngrpc.ListpaysPays_COMPLETE:
		return "complete"
	case clngrpc.ListpaysPays_PENDING:
		return "pending"
	default:
		return "failed"
	}
}

// publishNodePaysSnapshot lists all node payments and publishes them for the
// transaction service's orphan-pending check. If the listing fails nothing
// is published, so a slow or unreachable node can never cause a pending row
// to be failed.
func (g *GreenlightService) publishNodePaysSnapshot(ctx context.Context) {
	started := time.Now()
	lctx, cancel := context.WithTimeout(ctx, defaultRPCTimeout)
	defer cancel()
	resp, err := g.client.ListPays(lctx, &clngrpc.ListpaysRequest{})
	if err != nil || resp == nil {
		logger.Logger.WithError(err).Debug("greenlight: skipping orphan pending check, listpays failed")
		return
	}
	snap := &lnclient.NodePaysSnapshot{ListStartedAt: started, Pays: make([]lnclient.NodePayRecord, 0, len(resp.Pays))}
	for _, p := range resp.Pays {
		if p == nil {
			continue
		}
		rec := lnclient.NodePayRecord{
			PaymentHash: hex.EncodeToString(p.PaymentHash),
			Status:      payStatusName(p.Status),
			CreatedAt:   time.Unix(int64(p.CreatedAt), 0), // #nosec G115 -- node timestamp
		}
		if p.Label != nil {
			rec.Label = *p.Label
		}
		if p.CompletedAt != nil {
			t := time.Unix(int64(*p.CompletedAt), 0) // #nosec G115 -- node timestamp
			rec.CompletedAt = &t
		}
		snap.Pays = append(snap.Pays, rec)
	}
	g.publish(&events.Event{Event: lnclient.EventNodePaysSnapshot, Properties: snap})
}
