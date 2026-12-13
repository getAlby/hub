package greenlight

import (
	"context"
	"encoding/hex"
	"testing"
	"time"

	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/lnclient/cln/clngrpc"
)

// Live mainnet: a 1,000,000 sat private channel stayed
// CHANNELD_AWAITING_LOCKIN with 9 confirmations and the peer disconnected.
// There is no gossip address for a private channel, so the hosted node
// could not reconnect on its own. Connecting the peer by hand locked the
// channel in immediately. The monitor must do that automatically.

func disconnectedLockinChan(scid, peerHex string) *clngrpc.ListpeerchannelsChannels {
	c := lockinChan(scid)
	c.PeerId = mustHex(peerHex)
	c.PeerConnected = false
	return c
}

func resetConnectCalls(node *mockNode) {
	node.mu.Lock()
	node.connectCalls = 0
	node.connectAddrs = nil
	node.mu.Unlock()
}

func TestB1_ReconnectsDisconnectedLockinPeer(t *testing.T) {
	oldInterval := lockinReconnectInterval
	lockinReconnectInterval = time.Hour
	defer func() { lockinReconnectInterval = oldInterval }()

	node := newMockNode()
	c := disconnectedLockinChan("839989x7x0", validPeer)
	node.channelsOverride = &clngrpc.ListpeerchannelsResponse{
		Channels: []*clngrpc.ListpeerchannelsChannels{c},
	}

	svc, cleanup := newTestService(t, node)
	defer cleanup()
	svc.eventPublisher = &capturePublisher{}

	// This is the normal Hub flow: the user connects the peer before
	// funding the channel. The socket must survive until lock-in.
	if err := svc.ConnectPeer(context.Background(), &lnclient.ConnectPeerRequest{
		Pubkey: validPeer, Address: "44.232.61.181", Port: 9831,
	}); err != nil {
		t.Fatalf("ConnectPeer: %v", err)
	}
	resetConnectCalls(node)

	st, _ := svc.loadChannelState()
	if err := svc.channelMonitorTick(context.Background(), st, false); err != nil {
		t.Fatalf("channelMonitorTick: %v", err)
	}

	key := hex.EncodeToString(c.ChannelId)
	rec := st.Channels[key]
	if rec == nil {
		t.Fatal("channel not recorded")
	}
	if rec.PeerAddress != "44.232.61.181:9831" {
		t.Fatalf("peer address not persisted: %q", rec.PeerAddress)
	}
	if rec.LastConnectAt == 0 {
		t.Fatal("reconnect timestamp not recorded")
	}
	if saved, _ := svc.loadChannelState(); saved.Channels[key] == nil || saved.Channels[key].PeerAddress != "44.232.61.181:9831" {
		t.Fatal("peer address not written to channel_state.json")
	}

	node.mu.Lock()
	calls := node.connectCalls
	addrs := append([]string(nil), node.connectAddrs...)
	node.mu.Unlock()
	if calls != 1 || len(addrs) != 1 || addrs[0] != "44.232.61.181:9831" {
		t.Fatalf("want one reconnect to the saved socket, got calls=%d addrs=%v", calls, addrs)
	}

	// The retry is rate-limited: a second poll must not hammer the peer.
	if err := svc.channelMonitorTick(context.Background(), st, false); err != nil {
		t.Fatalf("second channelMonitorTick: %v", err)
	}
	node.mu.Lock()
	calls = node.connectCalls
	node.mu.Unlock()
	if calls != 1 {
		t.Fatalf("reconnect not rate-limited: %d calls", calls)
	}

	// Once the peer is connected the monitor must leave it alone.
	node.mu.Lock()
	c.PeerConnected = true
	node.mu.Unlock()
	rec.LastConnectAt = 0
	if err := svc.channelMonitorTick(context.Background(), st, false); err != nil {
		t.Fatalf("connected-peer channelMonitorTick: %v", err)
	}
	node.mu.Lock()
	calls = node.connectCalls
	node.mu.Unlock()
	if calls != 1 {
		t.Fatalf("reconnected an already-connected peer: %d calls", calls)
	}
}

func TestB1_DiscoversPeerAddressForDisconnectedLockin(t *testing.T) {
	oldInterval := lockinReconnectInterval
	lockinReconnectInterval = time.Hour
	defer func() { lockinReconnectInterval = oldInterval }()

	node := newMockNode()
	c := disconnectedLockinChan("839989x7x0", validPeer)
	node.channelsOverride = &clngrpc.ListpeerchannelsResponse{
		Channels: []*clngrpc.ListpeerchannelsChannels{c},
	}

	svc, cleanup := newTestService(t, node)
	defer cleanup()
	svc.eventPublisher = &capturePublisher{}

	st, _ := svc.loadChannelState()
	if err := svc.channelMonitorTick(context.Background(), st, false); err != nil {
		t.Fatalf("channelMonitorTick: %v", err)
	}

	key := hex.EncodeToString(c.ChannelId)
	rec := st.Channels[key]
	if rec == nil {
		t.Fatal("channel not recorded")
	}
	if rec.PeerAddress != "1.2.3.4:9735" {
		t.Fatalf("graph address not discovered: %q", rec.PeerAddress)
	}

	node.mu.Lock()
	calls := node.connectCalls
	addrs := append([]string(nil), node.connectAddrs...)
	node.mu.Unlock()
	if calls != 1 || len(addrs) != 1 || addrs[0] != "1.2.3.4:9735" {
		t.Fatalf("want one reconnect to the graph address, got calls=%d addrs=%v", calls, addrs)
	}
}
