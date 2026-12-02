package greenlight

import (
	"testing"

	"github.com/getAlby/hub/lnclient/cln/clngrpc"
)

// Regression B3 (live testnet): an opening channel whose status reads
// "Sent reestablish, waiting for theirs" reported the error "Could not
// find status indicating number of confirmations required" and 6 required.
func TestB3OpeningChannelWithoutConfirmationHint(t *testing.T) {
	node := newMockNode()
	scid := "839998x7x0" // mock tip 840000: depth 3
	priv := true
	mk := func(status string) *clngrpc.ListpeerchannelsResponse {
		return &clngrpc.ListpeerchannelsResponse{Channels: []*clngrpc.ListpeerchannelsChannels{{
			ChannelId: mustHex("ab01cd02ef030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e"),
			PeerId:    mustHex("02f1d2e5f1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d"),
			State:     clngrpc.ChannelState_ChanneldAwaitingLockin, ShortChannelId: &scid, Private: &priv,
			Status: []string{status}, ToUsMsat: &clngrpc.Amount{Msat: 120_000_000}, TotalMsat: &clngrpc.Amount{Msat: 120_000_000},
		}}}
	}
	node.channelsOverride = mk("CHANNELD_AWAITING_LOCKIN:Sent reestablish, waiting for theirs")
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	chs, err := svc.ListChannels(svc.ctx)
	if err != nil || len(chs) != 1 {
		t.Fatalf("list: %v %d", err, len(chs))
	}
	c := chs[0]
	if c.Error != nil {
		t.Fatalf("a missing hint is not an error: %s", *c.Error)
	}
	if *c.Confirmations != 3 || *c.ConfirmationsRequired != 3 {
		t.Fatalf("depth reached, awaiting peer: want 3/3 got %d/%d", *c.Confirmations, *c.ConfirmationsRequired)
	}
}

func TestB3OpeningChannelHintIsAbsoluteAndRemembered(t *testing.T) {
	node := newMockNode()
	scid := "840000x7x0" // depth 1
	mk := func(status string) *clngrpc.ListpeerchannelsResponse {
		return &clngrpc.ListpeerchannelsResponse{Channels: []*clngrpc.ListpeerchannelsChannels{{
			ChannelId: mustHex("cd01cd02ef030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e"),
			PeerId:    mustHex("02f1d2e5f1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d"),
			State:     clngrpc.ChannelState_ChanneldAwaitingLockin, ShortChannelId: &scid,
			Status: []string{status},
		}}}
	}
	node.channelsOverride = mk("CHANNELD_AWAITING_LOCKIN:Funding needs 2 more confirmations to be ready.")
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	chs, _ := svc.ListChannels(svc.ctx)
	if *chs[0].Confirmations != 1 || *chs[0].ConfirmationsRequired != 3 {
		t.Fatalf("want 1/3 got %d/%d", *chs[0].Confirmations, *chs[0].ConfirmationsRequired)
	}
	node.channelsOverride = mk("CHANNELD_AWAITING_LOCKIN:Sent reestablish, waiting for theirs")
	chs, _ = svc.ListChannels(svc.ctx)
	if chs[0].Error != nil || *chs[0].ConfirmationsRequired != 3 {
		t.Fatalf("remembered requirement must survive a status change, got %d err=%v", *chs[0].ConfirmationsRequired, chs[0].Error)
	}
}
