package greenlight

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/getAlby/hub/lnclient"
)

// Every LNClient method has at least one direct test; these cover the ones
// that previously had none, plus fail-fast guarantees for the unsupported
// methods (they must not reach the node, so a wedged node cannot hang them).

func TestCoverage_ResetRouterIsNoopLikeCLN(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()
	if err := svc.ResetRouter("any"); err != nil {
		t.Fatalf("ResetRouter must be a no-op like the CLN backend: %v", err)
	}
}

func TestCoverage_UpdateLastWalletSyncRequestIsNoop(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()
	svc.UpdateLastWalletSyncRequest() // hosted node syncs itself; must not panic
}

func TestCoverage_GetStorageDirPrefersExistingSignerDir(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()
	signer := t.TempDir()
	svc.config.SignerDataDir = signer
	if d, err := svc.GetStorageDir(); err != nil || d != signer {
		t.Fatalf("GetStorageDir = %q, %v; want signer dir", d, err)
	}
	svc.config.SignerDataDir = filepath.Join(signer, "missing")
	svc.config.CredsPath = ""
	if d, _ := svc.GetStorageDir(); d != svc.workDir {
		t.Fatalf("GetStorageDir fallback = %q; want workdir", d)
	}
}

func TestCoverage_CustomNodeCommands(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()
	defs := svc.GetCustomNodeCommandDefinitions()
	if len(defs) != 2 || defs[0].Name != "resolve-payment" || defs[1].Name != nodeCommandPayBOLT12Offer {
		t.Fatalf("unexpected command definitions: %+v", defs)
	}
	if _, err := svc.ExecuteCustomNodeCommand(context.Background(), nil); err != lnclient.ErrUnknownCustomNodeCommand {
		t.Fatalf("nil command: %v", err)
	}
	if _, err := svc.ExecuteCustomNodeCommand(context.Background(), &lnclient.CustomNodeCommandRequest{Name: "rm-rf"}); err != lnclient.ErrUnknownCustomNodeCommand {
		t.Fatalf("unknown command: %v", err)
	}
	if _, err := svc.ExecuteCustomNodeCommand(context.Background(), &lnclient.CustomNodeCommandRequest{
		Name: "resolve-payment", Args: []lnclient.CustomNodeCommandArg{{Name: "payment_hash", Value: "zz"}},
	}); err == nil {
		t.Fatal("invalid hash accepted")
	}
}

// L1: GetLogOutput passed the whole (up to 1 MiB) signer log tail through
// sanitizeGlcliOutput, which keeps only the first 4 KiB: the newest log
// lines - the ones needed for support - were always cut off.
func TestL1_GetLogOutputKeepsNewestLinesAndRedacts(t *testing.T) {
	svc, cleanup := newTestService(t, newMockNode())
	defer cleanup()
	dir := t.TempDir()
	svc.config.SignerDataDir = dir
	var b strings.Builder
	for i := 0; i < 2000; i++ {
		b.WriteString("INFO signer: request handled ok\n")
	}
	b.WriteString("DEBUG loaded mnemonic abandon abandon\n")
	b.WriteString("legal winner thank year wave sausage worth useful legal winner thank yellow\n")
	b.WriteString("INFO newest line marker\n")
	if err := os.WriteFile(filepath.Join(dir, "signer.log"), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := svc.GetLogOutput(context.Background(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if !strings.Contains(s, "newest line marker") {
		t.Fatalf("newest log lines dropped (got %d bytes)", len(s))
	}
	if strings.Contains(s, "abandon") || strings.Contains(s, "sausage") {
		t.Fatal("secret material leaked in log output")
	}
}

func TestFailFast_UnsupportedMethodsDoNotTouchNode(t *testing.T) {
	node := newMockNode()
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	ctx := context.Background()
	start := time.Now()
	if _, err := svc.SignMessage(ctx, "hi"); err == nil {
		t.Fatal("SignMessage must fail")
	}
	if _, err := svc.MakeHoldInvoice(ctx, 1000, "h", "", 60, strings.Repeat("00", 32), nil); err == nil {
		t.Fatal("MakeHoldInvoice must fail")
	}
	if err := svc.SettleHoldInvoice(ctx, strings.Repeat("00", 32)); err == nil {
		t.Fatal("SettleHoldInvoice must fail")
	}
	if err := svc.CancelHoldInvoice(ctx, strings.Repeat("00", 32)); err == nil {
		t.Fatal("CancelHoldInvoice must fail")
	}
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Fatalf("unsupported methods took %v; must fail fast", d)
	}
	node.mu.Lock()
	n := node.signCalls
	node.mu.Unlock()
	if n != 0 {
		t.Fatalf("SignMessage reached the node %d times", n)
	}
}
