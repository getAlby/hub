package greenlight

import (
	"context"
	"strings"
	"testing"

	"github.com/getAlby/hub/lnclient/cln/clngrpc"
)

// B1 (live testnet): a channel stayed CHANNELD_AWAITING_LOCKIN with its
// funding 10 blocks deep because the hosted node never saw the depth
// change. The hub showed "opening" forever. It must flag the channel in
// ListChannels and publish one alert; a normal opening must not be flagged.
func lockinChan(scid string) *clngrpc.ListpeerchannelsChannels {
	c := monChan(9, 9, clngrpc.ChannelState_ChanneldAwaitingLockin)
	c.ShortChannelId = &scid
	c.Status = []string{"CHANNELD_AWAITING_LOCKIN:Sent reestablish, waiting for theirs"}
	c.PeerConnected = true
	return c
}

func TestB1_StuckLockinIsSurfaced(t *testing.T) {
	node := newMockNode()                                                                                                              // tip 840000
	node.channelsOverride = &clngrpc.ListpeerchannelsResponse{Channels: []*clngrpc.ListpeerchannelsChannels{lockinChan("839989x7x0")}} // 12 confs, no depth hint (live: status had none)
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	pub := &capturePublisher{}
	svc.eventPublisher = pub

	chans, err := svc.ListChannels(context.Background())
	if err != nil || len(chans) != 1 {
		t.Fatalf("ListChannels: %v %d", err, len(chans))
	}
	if chans[0].Error == nil || !strings.Contains(*chans[0].Error, "has not locked the channel in") {
		t.Fatalf("stuck lock-in not surfaced: %+v", chans[0].Error)
	}

	st, _ := svc.loadChannelState()
	_ = svc.channelMonitorTick(context.Background(), st, true) // seed: still alerts (a problem, not history)
	_ = svc.channelMonitorTick(context.Background(), st, false)
	if n := countEvents(pub, lockinStuckEvent); n != 1 {
		t.Fatalf("expected one %s event, got %d", lockinStuckEvent, n)
	}
}

func TestB1_NormalOpeningNotFlagged(t *testing.T) {
	node := newMockNode()
	node.channelsOverride = &clngrpc.ListpeerchannelsResponse{Channels: []*clngrpc.ListpeerchannelsChannels{lockinChan("839997x7x0")}} // 4 confs
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	pub := &capturePublisher{}
	svc.eventPublisher = pub
	chans, _ := svc.ListChannels(context.Background())
	if len(chans) != 1 || chans[0].Error != nil {
		t.Fatalf("normal opening flagged: %+v", chans)
	}
	st, _ := svc.loadChannelState()
	_ = svc.channelMonitorTick(context.Background(), st, false)
	if n := countEvents(pub, lockinStuckEvent); n != 0 {
		t.Fatalf("normal opening alerted")
	}
}

func TestB1_AutoCloseStuckLockinIsOptInAndOnce(t *testing.T) {
	for _, on := range []bool{false, true} {
		node := newMockNode()
		node.channelsOverride = &clngrpc.ListpeerchannelsResponse{Channels: []*clngrpc.ListpeerchannelsChannels{lockinChan("839989x7x0")}}
		svc, cleanup := newTestService(t, node)
		svc.config.AutoCloseStuckLockin = on
		svc.eventPublisher = &capturePublisher{}
		st, _ := svc.loadChannelState()
		for i := 0; i < 3; i++ {
			_ = svc.channelMonitorTick(context.Background(), st, i == 0)
		}
		want := 0
		if on {
			want = 1 // exactly one attempt, never repeated
		}
		if len(node.closeIDs) != want {
			t.Fatalf("auto-close=%v: %d close calls, want %d", on, len(node.closeIDs), want)
		}
		cleanup()
	}
}

func TestB1_AutoCloseSkipsNormalOpening(t *testing.T) {
	node := newMockNode()
	node.channelsOverride = &clngrpc.ListpeerchannelsResponse{Channels: []*clngrpc.ListpeerchannelsChannels{lockinChan("839997x7x0")}}
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	svc.config.AutoCloseStuckLockin = true
	svc.eventPublisher = &capturePublisher{}
	st, _ := svc.loadChannelState()
	_ = svc.channelMonitorTick(context.Background(), st, false)
	if len(node.closeIDs) != 0 {
		t.Fatal("closed a channel that is only 4 blocks deep")
	}
}
