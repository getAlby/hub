package greenlight

import (
	"context"
	"testing"
	"time"

	"github.com/getAlby/hub/lnclient/cln/clngrpc"
)

// Parity gap P1: LDK (event loop) and CLN (SubscribeChannelStateChanged)
// publish nwc_channel_ready / nwc_channel_closed; Greenlight published
// neither because gl-plugin has no Subscribe* streams. The polling monitor
// must emit each transition exactly once, survive restarts without
// re-announcing, and catch transitions that happened while down.

func monChan(id byte, peer byte, state clngrpc.ChannelState) *clngrpc.ListpeerchannelsChannels {
	cid := make([]byte, 32)
	cid[0] = id
	pk := make([]byte, 33)
	pk[0] = 2
	pk[1] = peer
	return &clngrpc.ListpeerchannelsChannels{
		ChannelId: cid, PeerId: pk, State: state,
		TotalMsat: &clngrpc.Amount{Msat: 100_000_000}, Opener: clngrpc.ChannelSide_LOCAL,
		Status: []string{state.String() + ":test"},
	}
}

func TestP1_ChannelMonitorTransitions(t *testing.T) {
	node := newMockNode()
	workDir := t.TempDir()
	pub := &capturePublisher{}
	ctx := context.Background()

	a := monChan(1, 1, clngrpc.ChannelState_ChanneldNormal)
	node.channelsOverride = &clngrpc.ListpeerchannelsResponse{Channels: []*clngrpc.ListpeerchannelsChannels{a}}

	svc, cleanup := newTestServiceWithWorkDir(t, node, workDir)
	svc.eventPublisher = pub
	st, existed := svc.loadChannelState()
	if existed {
		t.Fatal("fresh workdir must not have channel state")
	}
	// first run seeds silently
	if err := svc.channelMonitorTick(ctx, st, true); err != nil {
		t.Fatal(err)
	}
	if n := countEvents(pub, "nwc_channel_ready"); n != 0 {
		t.Fatalf("seed run announced %d existing channels", n)
	}

	// a new channel opens
	b := monChan(2, 2, clngrpc.ChannelState_ChanneldAwaitingLockin)
	node.channelsOverride.Channels = append(node.channelsOverride.Channels, b)
	_ = svc.channelMonitorTick(ctx, st, false)
	if n := countEvents(pub, "nwc_channel_ready"); n != 0 {
		t.Fatalf("ready emitted before lock-in")
	}
	b.State = clngrpc.ChannelState_ChanneldNormal
	_ = svc.channelMonitorTick(ctx, st, false)
	_ = svc.channelMonitorTick(ctx, st, false)
	if n := countEvents(pub, "nwc_channel_ready"); n != 1 {
		t.Fatalf("expected exactly 1 nwc_channel_ready, got %d", n)
	}
	ev := pub.waitForEvent("nwc_channel_ready", time.Second)
	props, _ := ev.Properties.(map[string]interface{})
	if props["node_type"] != "GREENLIGHT" || props["capacity"] != uint64(100_000) || props["is_outbound"] != true {
		t.Fatalf("unexpected ready properties: %+v", props)
	}
	cleanup()

	// restart: nothing re-announced; a close that happened while down is
	// published once
	a.State = clngrpc.ChannelState_Onchain
	svc2, cleanup2 := newTestServiceWithWorkDir(t, node, workDir)
	defer cleanup2()
	pub2 := &capturePublisher{}
	svc2.eventPublisher = pub2
	st2, existed := svc2.loadChannelState()
	if !existed {
		t.Fatal("channel state not persisted")
	}
	_ = svc2.channelMonitorTick(ctx, st2, false)
	_ = svc2.channelMonitorTick(ctx, st2, false)
	if n := countEvents(pub2, "nwc_channel_ready"); n != 0 {
		t.Fatalf("restart re-announced %d channels", n)
	}
	if n := countEvents(pub2, "nwc_channel_closed"); n != 1 {
		t.Fatalf("expected 1 nwc_channel_closed after restart, got %d", n)
	}

	// channel b disappears from the node entirely
	node.channelsOverride.Channels = []*clngrpc.ListpeerchannelsChannels{a}
	_ = svc2.channelMonitorTick(ctx, st2, false)
	if n := countEvents(pub2, "nwc_channel_closed"); n != 2 {
		t.Fatalf("vanished channel not reported closed (closed events=%d)", n)
	}
}

func TestP1_ChannelMonitorRunsAndStops(t *testing.T) {
	old := channelMonitorInterval
	channelMonitorInterval = 20 * time.Millisecond
	defer func() { channelMonitorInterval = old }()

	node := newMockNode()
	b := monChan(3, 3, clngrpc.ChannelState_ChanneldAwaitingLockin)
	node.mu.Lock()
	node.channelsOverride = &clngrpc.ListpeerchannelsResponse{Channels: []*clngrpc.ListpeerchannelsChannels{b}}
	node.mu.Unlock()
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	pub := &capturePublisher{}
	svc.eventPublisher = pub

	ctx, cancel := context.WithCancel(context.Background())
	svc.goBackground(ctx, "channel monitor", svc.runChannelMonitor)
	time.Sleep(100 * time.Millisecond)
	node.mu.Lock()
	node.channelsOverride = &clngrpc.ListpeerchannelsResponse{Channels: []*clngrpc.ListpeerchannelsChannels{monChan(3, 3, clngrpc.ChannelState_ChanneldNormal)}}
	node.mu.Unlock()
	if pub.waitForEvent("nwc_channel_ready", 2*time.Second) == nil {
		t.Fatal("running monitor did not publish nwc_channel_ready")
	}
	cancel()
	if !waitGroupTimeout(&svc.bg, 2*time.Second) {
		t.Fatal("channel monitor did not stop on cancel")
	}
}
