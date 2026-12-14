package greenlight

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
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

// A private channel has no gossip address. If the peer link drops before
// the funding locks in, retry the address captured by ConnectPeer (or one
// discovered from the node graph) before suggesting close/reopen.
var lockinReconnectInterval = 2 * time.Minute

const lockinReconnectTimeout = 5 * time.Second
const lockinCloseTimeout = 10 * time.Second

type channelRecord struct {
	PeerId        string `json:"peer_id"`
	State         string `json:"state"`
	ReadySent     bool   `json:"ready_sent,omitempty"`
	ClosedSent    bool   `json:"closed_sent,omitempty"`
	StuckSent     bool   `json:"stuck_sent,omitempty"`
	AutoClosed    bool   `json:"auto_closed,omitempty"`
	Capacity      uint64 `json:"capacity,omitempty"`
	IsOutbound    bool   `json:"is_outbound,omitempty"`
	Public        bool   `json:"public,omitempty"`
	PeerAddress   string `json:"peer_address,omitempty"`
	PeerAddressAt int64  `json:"peer_address_at,omitempty"`
	LastConnectAt int64  `json:"last_connect_at,omitempty"`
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
		if addr, at := g.peerAddressWithTime(rec.PeerId); addr != "" && at.UnixNano() > rec.PeerAddressAt {
			if addr != rec.PeerAddress {
				rec.PeerAddress = addr
				changed = true
			}
			rec.PeerAddressAt = at.UnixNano()
		}
		if rec.PeerAddress == "" {
			rec.PeerAddress = g.peerAddress(rec.PeerId)
			if rec.PeerAddress != "" {
				changed = true
			}
		}
		if c.TotalMsat != nil {
			rec.Capacity = c.TotalMsat.Msat / 1000
		}
		rec.IsOutbound = c.Opener == clngrpc.ChannelSide_LOCAL
		rec.Public = !c.GetPrivate()
		if s := c.State.String(); rec.State != s {
			rec.State = s
			changed = true
		}

		// A private channel whose peer link dropped before lock-in cannot
		// be recovered by the hosted node alone: there is no address to
		// reconnect to. Retry the socket captured at open time (or look it
		// up in the graph) before treating the channel as stuck.
		if isAwaitingLockin(c.State) && !c.PeerConnected {
			if g.reconnectLockinPeer(rctx, rec) {
				changed = true
			}
		}

		if !rec.StuckSent && isAwaitingLockin(c.State) && c.ShortChannelId != nil {
			if confs, required, stuck := g.channelLockinStuck(rctx, c); stuck {
				rec.StuckSent = true
				changed = true
				g.publishLockinStuck(rec, key, confs, required)
			}
		}
		if rec.StuckSent && !rec.AutoClosed && g.config.AutoCloseStuckLockin && isAwaitingLockin(c.State) && c.PeerConnected && rec.IsOutbound && len(c.Htlcs) == 0 {
			// Use a fresh deadline for the close: reconnect attempts share
			// the tick context and can exhaust it before this channel.
			closeCtx, closeCancel := context.WithTimeout(ctx, lockinCloseTimeout)
			if g.autoCloseStuckLockin(closeCtx, c, key) {
				rec.AutoClosed = true // successful attempt; never repeat
				changed = true
			}
			closeCancel()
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

// Funding lock-in watchdog (live testnet B1): a funded channel stayed in
// CHANNELD_AWAITING_LOCKIN with its funding tx 10 blocks deep and
// channel_ready exchanged, because the hosted node never registered the
// funding depth. LDK and CLN have no equivalent check (their own chain
// backends drive lock-in); on Greenlight the chain view is the hosted
// node's, so the hub must not show "opening" forever without saying so.
// The channel is flagged in ListChannels and announced once.

// lockinStuckMargin: blocks past the required depth before a channel that
// is still not locked in is reported. Lock-in normally follows within a
// block of reaching depth.
const lockinStuckMargin = 6

const lockinStuckEvent = "nwc_gl_channel_lockin_stuck"

func isAwaitingLockin(s clngrpc.ChannelState) bool {
	return s == clngrpc.ChannelState_ChanneldAwaitingLockin || s == clngrpc.ChannelState_DualopendAwaitingLockin
}

func lockinStuck(state clngrpc.ChannelState, confirmations, required uint32) bool {
	if !isAwaitingLockin(state) || confirmations == 0 {
		return false
	}
	return confirmations >= required+lockinStuckMargin
}

func lockinStuckMessage(confirmations, required uint32) string {
	return fmt.Sprintf("Funding transaction is %d blocks deep (%d required) but the hosted Greenlight node has not locked the channel in. "+
		"The funds are safe on-chain. The Hub retries a disconnected peer while the channel is waiting; if it stays stuck while the peer is connected, close it cooperatively and open it again. "+
		"If it recurs, report it to Greenlight.", confirmations, required)
}

// reconnectLockinPeer retries the peer socket captured by ConnectPeer (or
// discovered from the node graph) when a channel is waiting to lock in and
// the peer is disconnected. A private channel has no announced address, so
// without this the hosted node can sit in CHANNELD_AWAITING_LOCKIN forever
// after a transient link drop. Returns true when the record changed and
// must be persisted.
func (g *GreenlightService) reconnectLockinPeer(ctx context.Context, rec *channelRecord) bool {
	if rec == nil || rec.PeerId == "" {
		return false
	}
	now := time.Now()
	if rec.LastConnectAt > 0 && now.Sub(time.Unix(rec.LastConnectAt, 0)) < lockinReconnectInterval {
		return false
	}
	rec.LastConnectAt = now.Unix()

	addr := rec.PeerAddress
	if addr == "" {
		addr = g.discoverPeerAddress(ctx, rec.PeerId)
		if addr != "" {
			rec.PeerAddress = addr
		}
	}
	if addr == "" {
		logger.Logger.WithField("counterparty_node_id", rec.PeerId).
			Debug("greenlight: no address for disconnected channel peer; cannot reconnect")
		return true
	}

	cctx, cancel := context.WithTimeout(ctx, lockinReconnectTimeout)
	defer cancel()
	if err := g.connectPeerRPC(cctx, rec.PeerId, addr, lockinReconnectTimeout); err != nil {
		logger.Logger.WithFields(logrus.Fields{
			"counterparty_node_id": rec.PeerId,
			"peer_address":         addr,
		}).WithError(err).Warn("greenlight: reconnect to channel peer failed; will retry")
		return true
	}

	g.rememberPeerAddress(rec.PeerId, addr)
	logger.Logger.WithFields(logrus.Fields{
		"counterparty_node_id": rec.PeerId,
		"peer_address":         addr,
	}).Info("greenlight: reconnected channel peer; waiting for lock-in")
	return true
}

// discoverPeerAddress finds a usable socket for a public peer from the
// node graph. Private peers have no graph entry and rely on ConnectPeer's
// captured address instead.
func (g *GreenlightService) discoverPeerAddress(ctx context.Context, peerID string) string {
	if addr := g.peerAddress(peerID); addr != "" {
		return addr
	}
	pk, err := decodePubkey(peerID)
	if err != nil {
		return ""
	}
	resp, err := g.client.ListNodes(ctx, &clngrpc.ListnodesRequest{Id: pk})
	if err != nil {
		return ""
	}
	fallback := ""
	for _, n := range resp.Nodes {
		if n == nil || hex.EncodeToString(n.Nodeid) != peerID {
			continue
		}
		for _, a := range n.Addresses {
			if a == nil || a.GetAddress() == "" || a.GetPort() == 0 {
				continue
			}
			socket := net.JoinHostPort(a.GetAddress(), strconv.Itoa(int(a.GetPort())))
			switch a.GetItemType() {
			case clngrpc.ListnodesNodesAddresses_IPV4, clngrpc.ListnodesNodesAddresses_IPV6, clngrpc.ListnodesNodesAddresses_DNS:
				g.rememberPeerAddress(peerID, socket)
				return socket
			default:
				// Tor-only peers are a last resort: the hosted node may not
				// have a Tor proxy.
				if fallback == "" {
					fallback = socket
				}
			}
		}
	}
	if fallback != "" {
		g.rememberPeerAddress(peerID, fallback)
	}
	return fallback
}

// channelLockinStuck computes depth from the scid block and the node tip.
func (g *GreenlightService) channelLockinStuck(ctx context.Context, c *clngrpc.ListpeerchannelsChannels) (uint32, uint32, bool) {
	m := regexp.MustCompile(`^(\d+)x`).FindStringSubmatch(c.GetShortChannelId())
	if len(m) < 2 {
		return 0, 0, false
	}
	var block uint32
	if _, err := fmt.Sscanf(m[1], "%d", &block); err != nil {
		return 0, 0, false
	}
	info, err := g.client.Getinfo(ctx, &clngrpc.GetinfoRequest{})
	if err != nil || info.Blockheight < block {
		return 0, 0, false
	}
	confs := info.Blockheight - block + 1
	id := hex.EncodeToString(c.ChannelId)
	if needMore, errStr := confirmationsRequiredFromStatus(c.Status); errStr == nil {
		g.openingConfirmationsRequired(id, confs, needMore, true) // remember the hint
	}
	required := g.lockinRequiredDepth(id)
	return confs, required, lockinStuck(c.State, confs, required)
}

// lockinRequiredDepth is the depth the channel actually needs: the node's
// own hint when one was seen, else a conservative 6 (peers commonly ask for
// 3 or 6). Unlike the display value it never grows with the current depth.
func (g *GreenlightService) lockinRequiredDepth(channelID string) uint32 {
	g.confMtx.Lock()
	defer g.confMtx.Unlock()
	if r, ok := g.confRequired[channelID]; ok && r > 0 {
		return r
	}
	return 6
}

func (g *GreenlightService) publishLockinStuck(rec *channelRecord, channelID string, confs, required uint32) {
	logger.Logger.WithFields(logrus.Fields{
		"channel_id":           channelID,
		"counterparty_node_id": rec.PeerId,
		"confirmations":        confs,
		"required":             required,
	}).Error("greenlight channel funding is confirmed but the hosted node has not locked it in")
	g.publish(&events.Event{
		Event: lockinStuckEvent,
		Properties: map[string]interface{}{
			"channel_id":           channelID,
			"counterparty_node_id": rec.PeerId,
			"confirmations":        confs,
			"required":             required,
			"node_type":            config.GreenlightBackendType,
		},
	})
}

// autoCloseStuckLockin is the opt-in recovery for B1. A cooperative close of a
// channel that was never locked in moves only our own funding output back to
// the wallet (no HTLCs, no state to lose); the live testnet close took 2 s.
func (g *GreenlightService) autoCloseStuckLockin(ctx context.Context, c *clngrpc.ListpeerchannelsChannels, channelID string) bool {
	log := logger.Logger.WithFields(logrus.Fields{"channel_id": channelID, "counterparty_node_id": hex.EncodeToString(c.PeerId)})
	if _, err := g.client.Close(ctx, &clngrpc.CloseRequest{Id: channelID}); err != nil {
		log.WithError(sanitizeNodeError(err)).Error("greenlight: automatic cooperative close of a stuck channel failed; close it manually")
		return false
	}
	log.Warn("greenlight: stuck channel closed cooperatively (GREENLIGHT_AUTO_CLOSE_STUCK_LOCKIN); reopen it")
	return true
}
