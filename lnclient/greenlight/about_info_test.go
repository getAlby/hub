package greenlight

import "testing"

func TestGetLiquiditySourceLsps2ReadsPluginSelectedLsp(t *testing.T) {
	node := newMockNode()
	lsp := "034066e29e402d9cf55af1ae1026cc5adf92eed1e0e421785442f53717ad1453b0"
	node.lspsClients = []string{lsp}
	node.peerID = mustHex(lsp)
	node.peerNetaddr = "64.23.159.177:9735"
	svc, cleanup := newTestService(t, node)
	defer cleanup()

	if got, want := svc.GetLiquiditySourceLsps2(), lsp+"@64.23.159.177:9735"; got != want {
		t.Fatalf("source: got %q, want %q", got, want)
	}
}

func TestGetLiquiditySourceLsps2Fallback(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()

	if got := svc.GetLiquiditySourceLsps2(); got != "" {
		t.Fatalf("source: got %q, want empty", got)
	}
}

func TestGetLiquiditySourceLsps2PaymentSizeRangeMsat(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()

	min, max := svc.GetLiquiditySourceLsps2PaymentSizeRangeMsat()
	if min != nil || max != nil {
		t.Fatalf("unconfigured bounds must be nil, got min=%v max=%v", min, max)
	}

	svc.config.JitMinPaymentSizeMsat = 2_501_000
	svc.config.JitMaxPaymentSizeMsat = 16_000_000_000
	min, max = svc.GetLiquiditySourceLsps2PaymentSizeRangeMsat()
	if min == nil || *min != 2_501_000 {
		t.Fatalf("min: got %v, want 2501000", min)
	}
	if max == nil || *max != 16_000_000_000 {
		t.Fatalf("max: got %v, want 16000000000", max)
	}
}

func TestGetLiquiditySourceLsps2ReadsPluginJitRecord(t *testing.T) {
	node := newMockNode()
	lsp := "034066e29e402d9cf55af1ae1026cc5adf92eed1e0e421785442f53717ad1453b0"
	node.jitRecords = []mockJitRecord{{label: "a", lsp: lsp, gen: 1}}
	node.peerID = mustHex(lsp)
	node.peerNetaddr = "64.23.159.177:9735"
	svc, cleanup := newTestService(t, node)
	defer cleanup()

	if got, want := svc.GetLiquiditySourceLsps2(), lsp+"@64.23.159.177:9735"; got != want {
		t.Fatalf("source: got %q, want %q", got, want)
	}
}

func TestGetNodeAlias(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()

	if got := svc.GetNodeAlias("02f1d2e5f1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d"); got != "mock-peer" {
		t.Fatalf("alias: got %q, want mock-peer", got)
	}
	if got := svc.GetNodeAlias("034066e29e402d9cf55af1ae1026cc5adf92eed1e0e421785442f53717ad1453b0"); got != "" {
		t.Fatalf("alias for another node: got %q, want empty", got)
	}
	if got := svc.GetNodeAlias("not-a-pubkey"); got != "" {
		t.Fatalf("invalid pubkey: got %q, want empty", got)
	}
}

func TestGetNodeAliasKnownTestnetPeers(t *testing.T) {
	for _, network := range []string{"testnet", "testnet3", "bitcoin", "mainnet", "regtest", ""} {
		svc, cleanup := newTestService(t, newMockNode())
		svc.config.Network = network
		for pubkey, name := range testnetPeerAliases {
			want := ""
			if network == "testnet" || network == "testnet3" {
				want = name
			}
			if got := svc.GetNodeAlias(pubkey); got != want {
				t.Errorf("%s: alias for %s = %q, want %q", network, pubkey, got, want)
			}
		}
		if got := svc.GetNodeAlias("02f1d2e5f1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d"); got != "mock-peer" {
			t.Errorf("%s: gossip alias = %q, want mock-peer", network, got)
		}
		if got := svc.GetNodeAlias("034066e29e402d9cf55af1ae1026cc5adf92eed1e0e421785442f53717ad1453b0"); got != "" {
			t.Errorf("%s: unknown alias = %q, want empty", network, got)
		}
		cleanup()
	}
	svc := &GreenlightService{config: Config{Network: "testnet"}}
	if got := svc.GetNodeAlias("02312627FDF07FBDD7E5DDB136611BDDE9B00D26821D14D94891395452F67AF248"); got != "1ML.com node ALPHA" {
		t.Errorf("alias without client = %q", got)
	}
}
