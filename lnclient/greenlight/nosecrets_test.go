package greenlight

import (
	"bytes"
	"context"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/getAlby/hub/logger"
)

// I6: no secret reaches the logs, an error, or an API response, even when
// the signer tool or the node echo it back. Every path that carries
// third-party text (glcli output, node errors, the signer log) is driven
// with a mnemonic, the derived seed and a device private key embedded, and
// the captured log stream plus every returned value is scanned.
func TestI6_NoSecretsInLogsErrorsOrResponses(t *testing.T) {
	var buf bytes.Buffer
	oldOut := logger.Logger.Out
	logger.Logger.SetOutput(&buf)
	defer logger.Logger.SetOutput(oldOut)

	seed, err := MnemonicToSeed32(provisionTestMnemonic)
	if err != nil {
		t.Fatal(err)
	}
	seedHex := hex.EncodeToString(seed)
	pemBody := "MC4CAQAwBQYDK2VwBCIEIJ+DYvh6SEqVTm50DFtMDoQikTmiCqirVv9mWG9qfSnF"
	echo := "echo 'New seed generated from mnemonic: " + provisionTestMnemonic + "'\n" +
		"echo '" + provisionTestMnemonic + "' >&2\n" +
		"echo 'hsm_secret " + seedHex + "'\n" +
		"echo '-----BEGIN PRIVATE KEY-----'\necho '" + pemBody + "'\necho '-----END PRIVATE KEY-----'\n"
	var outputs []string

	// 1. provisioning: glcli echoes secrets and fails
	bin := provisionTestGlcli(t, "#!/bin/sh\n"+echo+"echo 'Failed to register node: status: Internal, message: \"x\"'\nexit 1\n")
	_, _, perr := EnsureProvisioned(context.Background(), ProvisionOptions{
		DataDir: t.TempDir(), Network: "testnet", GlcliPath: bin,
		NobodyCrt: nobodyTestFile(t, "client.crt"), NobodyKey: nobodyTestFile(t, "client-key.pem"), Mnemonic: provisionTestMnemonic,
	})
	if perr == nil {
		t.Fatal("expected provisioning failure")
	}
	outputs = append(outputs, perr.Error())

	// 2. node errors echoing secrets
	node := newMockNode()
	node.withdrawErr = status.Error(codes.Internal, "bad request "+provisionTestMnemonic+" hsm "+seedHex+" key "+pemBody)
	svc, cleanup := newTestService(t, node)
	defer cleanup()
	if _, werr := svc.RedeemOnchainFunds(context.Background(), "bc1qmockaddress0001", 1000, nil, false); werr != nil {
		outputs = append(outputs, werr.Error())
	}

	// 3. signer log served through GetLogOutput
	dir := t.TempDir()
	svc.config.SignerDataDir = dir
	_ = os.WriteFile(filepath.Join(dir, "signer.log"), []byte(strings.ReplaceAll(echo, "echo '", "")), 0o600)
	logOut, _ := svc.GetLogOutput(context.Background(), 0)
	outputs = append(outputs, string(logOut))

	outputs = append(outputs, buf.String())
	for i, o := range outputs {
		for _, secret := range []string{provisionTestMnemonic, seedHex, pemBody, "abandon abandon abandon"} {
			if strings.Contains(o, secret) {
				t.Errorf("output %d leaks %q...: %.300q", i, secret[:12], o)
			}
		}
	}
}
