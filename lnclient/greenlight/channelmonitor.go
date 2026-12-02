package greenlight

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/getAlby/hub/config"
	"github.com/getAlby/hub/events"
	"github.com/getAlby/hub/lnclient/cln/clngrpc"
	"github.com/getAlby/hub/logger"
	"github.com/sirupsen/logrus"
)

// Channel lifecycle events (nwc_channel_ready / nwc_channel_closed).
//
// LDK publishes them from its event loop (ChannelReady / ChannelClosed) and
// the CLN backend from SubscribeChannelStateChanged. Greenlight's gl-plugin
// does not serve the Subscribe* streams, so the same events are derived by
// polling listpeerchannels. The last state of every channel is persisted
// (channel_state.json), so a transition that happens while the hub is down
// is still published exactly once after restart, and existing channels are
// not re-announced on every boot. On the very first run the current state
// is recorded silently (a fresh state file must not replay history).

const channelStateFile = "channel_state.json"

var channelMonitorInterval = 30 * time.Second

type channelRecord struct {
	PeerId     string `json:"peer_id"`
	State      string `json:"state"`
	ReadySent  bool   `json:"ready_sent,omitempty"`
	ClosedSent bool   `json:"closed_sent,omitempty"`
	Capacity   uint64 `json:"capacity,omitempty"`
	IsOutbound bool   `json:"is_outbound,omitempty"`
	Public     bool   `json:"public,omitempty"`
}

type channelMonitorState struct {
	Channels map[string]*channelRecord `json:"channels"`
}

func channelKey(c *clngrpc.ListpeerchannelsChannels) string {
	if len(c.ChannelId) > 0 {
		return hex.EncodeToString(c.ChannelId)
	}
	if len(c.FundingTxid) > 0 && c.FundingOutnum != nil {
		return fmt.Sprintf("%x:%d", c.FundingTxid, *c.FundingOutnum)
	}
	return ""
}

func isClosedState(s clngrpc.ChannelState) bool {
	switch s {
	case clngrpc.ChannelState_Onchain, clngrpc.ChannelState_FundingSpendSeen,
		clngrpc.ChannelState_ClosingdComplete:
		return true
	}
	return false
}

func (g *GreenlightService) loadChannelState() (*channelMonitorState, bool) {
	st := &channelMonitorState{Channels: map[string]*channelRecord{}}
	if g.workDir == "" {
		return st, false
	}
	data, err := os.ReadFile(filepath.Join(g.workDir, channelStateFile)) // #nosec G304 -- hub workdir
	if err != nil {
		return st, false
	}
	if json.Unmarshal(data, st) != nil || st.Channels == nil {
		return &channelMonitorState{Channels: map[string]*channelRecord{}}, false
	}
	return st, true
}

func (g *GreenlightService) saveChannelState(st *channelMonitorState) {
	if g.workDir == "" {
		return
	}
	data, err := json.Marshal(st)
	if err != nil {
		return
	}
	p := filepath.Join(g.workDir, channelStateFile)
	if err := os.WriteFile(p+".tmp", data, 0o600); err == nil {
		err = os.Rename(p+".tmp", p)
		if err == nil {
			return
		}
	}
	logger.Logger.Warn("greenlight: failed to persist channel state")
}

func (g *GreenlightService) runChannelMonitor(ctx context.Context) {
	st, existed := g.loadChannelState()
	seeding := !existed
	b := newBackoff(5*time.Second, maxReconnectBackoff)
	for {
		wait := channelMonitorInterval
		if err := g.channelMonitorTick(ctx, st, seeding); err != nil {
			if ctx.Err() != nil {
				return
			}
			logger.Logger.WithError(err).Debug("greenlight: channel monitor poll failed")
			wait = b.next()
		} else {
			b.reset()
			seeding = false
		}
		if !sleepOrDone(ctx, wait) {
			return
		}
	}
}

// channelMonitorTick polls once and publishes transitions. With seed=true
// it only records state.
func (g *GreenlightService) channelMonitorTick(ctx context.Context, st *channelMonitorState, seed bool) error {
	rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := g.client.ListPeerChannels(rctx, &clngrpc.ListpeerchannelsRequest{})
	if err != nil {
		return err
	}
	changed := seed
	present := map[string]bool{}
	for _, c := range resp.Channels {
		if c == nil {
			continue
		}
		key := channelKey(c)
		if key == "" {
			continue
		}
		present[key] = true
		rec := st.Channels[key]
		if rec == nil {
			rec = &channelRecord{}
			st.Channels[key] = rec
			changed = true
		}
		rec.PeerId = hex.EncodeToString(c.PeerId)
		if c.TotalMsat != nil {
			rec.Capacity = c.TotalMsat.Msat / 1000
		}
		rec.IsOutbound = c.Opener == clngrpc.ChannelSide_LOCAL
		rec.Public = !c.GetPrivate()
		if s := c.State.String(); rec.State != s {
			rec.State = s
			changed = true
		}

		switch {
		case c.State == clngrpc.ChannelState_ChanneldNormal && !rec.ReadySent:
			rec.ReadySent = true
			changed = true
			if !seed {
				g.publishChannelReady(rec)
			}
		case isClosedState(c.State) && !rec.ClosedSent:
			rec.ClosedSent = true
			rec.ReadySent = true // a closed channel is never "ready" again
			changed = true
			if !seed {
				g.publishChannelClosed(rec, c.Status)
			}
		}
	}
	// channels that vanished from the node (forgotten after close) and were
	// never reported closed
	for key, rec := range st.Channels {
		if present[key] {
			continue
		}
		if !rec.ClosedSent && !seed && rec.ReadySent {
			g.publishChannelClosed(rec, []string{"channel no longer listed by node"})
		}
		delete(st.Channels, key)
		changed = true
	}
	if changed {
		g.saveChannelState(st)
	}
	return nil
}

func (g *GreenlightService) publishChannelReady(rec *channelRecord) {
	logger.Logger.WithFields(logrus.Fields{
		"counterparty_node_id": rec.PeerId,
		"public":               rec.Public,
		"capacity":             rec.Capacity,
		"is_outbound":          rec.IsOutbound,
	}).Info("Channel opened")
	g.publish(&events.Event{
		Event: "nwc_channel_ready",
		Properties: map[string]interface{}{
			"counterparty_node_id": rec.PeerId,
			"node_type":            config.GreenlightBackendType,
			"public":               rec.Public,
			"capacity":             rec.Capacity,
			"is_outbound":          rec.IsOutbound,
		},
	})
}

func (g *GreenlightService) publishChannelClosed(rec *channelRecord, reason []string) {
	logger.Logger.WithFields(logrus.Fields{
		"counterparty_node_id": rec.PeerId,
		"reason":               reason,
	}).Info("Channel closed")
	g.publish(&events.Event{
		Event: "nwc_channel_closed",
		Properties: map[string]interface{}{
			"counterparty_node_id":  rec.PeerId,
			"counterparty_node_url": "https://amboss.space/node/" + rec.PeerId,
			"reason":                reason,
			"node_type":             config.GreenlightBackendType,
		},
	})
}
