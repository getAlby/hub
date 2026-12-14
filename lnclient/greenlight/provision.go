package greenlight

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/getAlby/hub/logger"
	"github.com/tyler-smith/go-bip39"
)

const (
	seedFileName        = "hsm_secret"
	credentialsFileName = "credentials.gfs"
	deviceCredsDirName  = "device-creds"
)

// provisionTimeout bounds production glcli calls when the caller did not
// supply a shorter deadline. A hung hosted provisioning RPC must not leave
// Hub startup waiting forever.
var provisionTimeout = 2 * time.Minute

type ProvisionOptions struct {
	DataDir        string
	Network        string
	GlcliPath      string
	NobodyCrt      string
	NobodyKey      string
	Mnemonic       string
	ExpectedSHA256 string
}

// reMnemonic matches the rest of a "mnemonic: ..." line (kept for tests;
// sanitizeGlcliOutput is the full filter used on every glcli output).
var reMnemonic = regexp.MustCompile(`mnemonic:\s*\S.*`)

// MnemonicToSeed32 matches gl-cli: mnemonic.to_seed("")[0..32], 12 words only.
func MnemonicToSeed32(mnemonic string) ([]byte, error) {
	mnemonic = canonicalMnemonic(mnemonic)
	if !bip39.IsMnemonicValid(mnemonic) {
		return nil, fmt.Errorf("invalid bip39 mnemonic")
	}
	if words := strings.Fields(mnemonic); len(words) != 12 {
		return nil, fmt.Errorf("greenlight requires a 12-word mnemonic, got %d", len(words))
	}
	full := bip39.NewSeed(mnemonic, "")
	seed := make([]byte, 32)
	copy(seed, full[:32])
	return seed, nil
}

// WriteSeedFile writes raw 32-byte seed as hsm_secret (0600).
func WriteSeedFile(dataDir string, seed []byte) error {
	if len(seed) != 32 {
		return fmt.Errorf("seed must be 32 bytes, got %d", len(seed))
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dataDir, seedFileName), seed, 0o600)
}

func resolveGlcli(glcliPath string) (string, error) { return ResolveGlcli(glcliPath) }

// ResolveGlcli is the single place the hub decides which glcli binary runs
// (provisioning, signer, orphan reaping). glcli reads the plaintext
// hsm_secret, so the choice must be explicit and fail closed:
//   - an explicit path (argument, else GREENLIGHT_GLCLI_PATH) is the only
//     candidate; if it does not exist the call fails instead of silently
//     running some other glcli found on the system;
//   - with nothing configured: "glcli" on PATH, then the cargo install
//     location of the user the hub runs as ($HOME/.cargo/bin), then
//     /usr/local/bin. Never a hardcoded /root path.
func ResolveGlcli(glcliPath string) (string, error) {
	configured := strings.TrimSpace(glcliPath)
	if configured == "" {
		configured = strings.TrimSpace(os.Getenv("GREENLIGHT_GLCLI_PATH"))
	}
	if configured != "" {
		if bin, err := exec.LookPath(configured); err == nil {
			if abs, aerr := filepath.Abs(bin); aerr == nil {
				return abs, nil
			}
			return bin, nil
		}
		return "", fmt.Errorf("configured glcli %q not found or not executable (GREENLIGHT_GLCLI_PATH)", configured)
	}
	if bin, err := exec.LookPath("glcli"); err == nil {
		return bin, nil
	}
	var candidates []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, filepath.Join(home, ".cargo", "bin", "glcli"))
	}
	candidates = append(candidates, "/usr/local/bin/glcli")
	for _, p := range candidates {
		if st, e := os.Stat(p); e == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", fmt.Errorf("glcli not found (set GREENLIGHT_GLCLI_PATH)")
}

// writeFreshSeedFile writes the seed derived from the hub's mnemonic as
// hsm_secret. The hub owns this file (it shreds it on every clean stop), so
// any file already present is a leftover of a crash or power loss: it is
// shredded first rather than trusted, because it may be truncated or stale.
// The directory is tightened to 0700 before the seed is written.
func writeFreshSeedFile(dataDir string, seed []byte) error {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dataDir, 0o700); err != nil {
		return fmt.Errorf("chmod greenlight data dir: %w", err)
	}
	seedPath := filepath.Join(dataDir, seedFileName)
	if old, err := os.ReadFile(seedPath); err == nil { // #nosec G304 -- hub-owned path
		if !bytes.Equal(old, seed) {
			logger.Logger.Warn("greenlight: a leftover hsm_secret did not match the hub mnemonic; replacing it")
		}
	}
	if err := ShredSeedFile(dataDir); err != nil {
		return fmt.Errorf("shred leftover hsm_secret: %w", err)
	}
	return WriteSeedFile(dataDir, seed)
}

// ShredSeedFile overwrites hsm_secret with zeros then removes it.
// Missing file is success: lock must be idempotent.
func ShredSeedFile(dataDir string) error {
	seedPath := filepath.Join(dataDir, seedFileName)
	st, err := os.Stat(seedPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat hsm_secret: %w", err)
	}
	f, err := os.OpenFile(seedPath, os.O_WRONLY, 0)
	if err != nil {
		_ = os.Remove(seedPath)
		return fmt.Errorf("open hsm_secret for shred: %w", err)
	}
	zeros := make([]byte, st.Size())
	if _, err := f.Write(zeros); err != nil {
		_ = f.Close()
		_ = os.Remove(seedPath)
		return fmt.Errorf("overwrite hsm_secret: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(seedPath)
		return fmt.Errorf("sync hsm_secret: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(seedPath)
		return fmt.Errorf("close hsm_secret: %w", err)
	}
	if err := os.Remove(seedPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove hsm_secret: %w", err)
	}
	return nil
}

// MaterializeDeveloperCert writes an uploaded developer certificate pair to
// private files for glcli. The cleanup function removes both files after
// provisioning; the encrypted copy remains in the Hub config for recovery.
func MaterializeDeveloperCert(dataDir, crtPEM, keyPEM string) (string, string, func(), error) {
	if crtPEM == "" || keyPEM == "" {
		return "", "", nil, fmt.Errorf("developer certificate and key are required")
	}
	dir := filepath.Join(dataDir, "developer-cert")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", nil, err
	}
	crtPath := filepath.Join(dir, "client.crt")
	keyPath := filepath.Join(dir, "client-key.pem")
	cleanup := func() {
		_ = os.Remove(keyPath)
		_ = os.Remove(crtPath)
	}
	if err := os.WriteFile(crtPath, []byte(crtPEM), 0o600); err != nil {
		return "", "", nil, err
	}
	if err := os.WriteFile(keyPath, []byte(keyPEM), 0o600); err != nil {
		cleanup()
		return "", "", nil, err
	}
	return crtPath, keyPath, cleanup, nil
}

// EnsureProvisioned writes seed from mnemonic, registers/recovers via glcli if needed,
// extracts device PEMs, and returns (deviceCredsDir, nodeURI).
// VerifyGlcliSHA256 fails closed when an expected SHA-256 is supplied. An empty
// expected hash disables the check for development builds.
func VerifyGlcliSHA256(bin, expected string) error {
	if expected == "" {
		return nil
	}
	want, err := hex.DecodeString(strings.TrimSpace(expected))
	if err != nil || len(want) != sha256.Size {
		return fmt.Errorf("invalid expected glcli SHA-256: %q", expected)
	}
	f, err := os.Open(bin)
	if err != nil {
		return fmt.Errorf("open glcli for checksum: %w", err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("hash glcli: %w", err)
	}
	got := h.Sum(nil)
	if subtle.ConstantTimeCompare(got, want) != 1 {
		return fmt.Errorf("glcli binary SHA-256 mismatch: got %x, want %x", got, want)
	}
	return nil
}

// usableNobodyFiles returns the developer certificate pair only when both
// paths name readable regular files. Otherwise it returns empty strings and
// logs one warning (never file contents), so glcli never sees a dangling path
// from the config or from the inherited environment.
func usableNobodyFiles(crt, key string) (string, string) {
	if crt == "" && key == "" {
		return "", ""
	}
	var bad []string
	if !readableFile(crt) {
		bad = append(bad, "GL_NOBODY_CRT")
	}
	if !readableFile(key) {
		bad = append(bad, "GL_NOBODY_KEY")
	}
	if len(bad) == 0 {
		return crt, key
	}
	logger.Logger.Warnf("greenlight: %s is unset, missing or unreadable; ignoring the developer certificate (registering a new node needs it, existing nodes and restores do not)", strings.Join(bad, " and "))
	return "", ""
}

func readableFile(path string) bool {
	if path == "" {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	return err == nil && st.Mode().IsRegular()
}

func buildGlcliEnv(base []string, network, nobodyCrt, nobodyKey string) []string {
	env := sanitizeGlcliEnv(base, network, false)
	// The pair is passed together or not at all: a value inherited from the
	// process environment must not reach glcli on its own.
	if nobodyCrt != "" && nobodyKey != "" {
		env["GL_NOBODY_CRT"] = nobodyCrt
		env["GL_NOBODY_KEY"] = nobodyKey
	} else {
		delete(env, "GL_NOBODY_CRT")
		delete(env, "GL_NOBODY_KEY")
	}
	return sortedGlcliEnv(env)
}

// BuildSignerGlcliEnv is the environment for the long-running signer. Outside
// regtest it must not inherit scheduler, CA, nobody or testing overrides: the
// signer uses glcli's built-in scheduler and TLS defaults, and a stale regtest
// value could redirect it. Regtest needs the local test server's environment.
func BuildSignerGlcliEnv(base []string, network string) []string {
	return sortedGlcliEnv(sanitizeGlcliEnv(base, network, true))
}

func sanitizeGlcliEnv(base []string, network string, stripNobody bool) map[string]string {
	env := map[string]string{}
	for _, item := range base {
		k, v, ok := strings.Cut(item, "=")
		if !ok {
			continue
		}
		if network != "regtest" {
			if k == "GL_SCHEDULER_GRPC_URI" || k == "GL_CA_CRT" || strings.HasPrefix(k, "GL_TESTING_") {
				continue
			}
			if stripNobody && (k == "GL_NOBODY_CRT" || k == "GL_NOBODY_KEY") {
				continue
			}
		}
		env[k] = v
	}
	return env
}

func sortedGlcliEnv(env map[string]string) []string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}

func EnsureProvisioned(ctx context.Context, opts ProvisionOptions) (credsDir, nodeURI string, err error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, provisionTimeout)
		defer cancel()
	}

	dataDir := opts.DataDir
	network := opts.Network
	glcliPath := opts.GlcliPath
	nobodyCrt := opts.NobodyCrt
	nobodyKey := opts.NobodyKey
	mnemonic := opts.Mnemonic
	expectedSHA256 := opts.ExpectedSHA256

	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return "", "", err
	}

	seed, err := MnemonicToSeed32(mnemonic)
	if err != nil {
		return "", "", err
	}
	if err := writeFreshSeedFile(dataDir, seed); err != nil {
		return "", "", fmt.Errorf("write hsm_secret: %w", err)
	}

	credsBlob := filepath.Join(dataDir, credentialsFileName)
	needRegister := true
	if st, err := os.Stat(credsBlob); err == nil && st.Size() > 0 {
		needRegister = false
	}

	bin, err := resolveGlcli(glcliPath)
	if err != nil {
		return "", "", err
	}
	if err := VerifyGlcliSHA256(bin, expectedSHA256); err != nil {
		return "", "", err
	}

	if nobodyCrt == "" {
		nobodyCrt = os.Getenv("GL_NOBODY_CRT")
	}
	if nobodyKey == "" {
		nobodyKey = os.Getenv("GL_NOBODY_KEY")
	}

	if strings.ContainsAny(nobodyCrt, "\n\r") || strings.ContainsAny(nobodyKey, "\n\r") {
		return "", "", errors.New("GL_NOBODY_CRT/KEY must not contain newlines")
	}

	// glcli panics when GL_NOBODY_CRT/KEY point to a missing or unreadable
	// file, so pass the pair only when both are usable.
	nobodyCrt, nobodyKey = usableNobodyFiles(nobodyCrt, nobodyKey)

	run := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Env = buildGlcliEnv(os.Environ(), network, nobodyCrt, nobodyKey)
		out, err := cmd.CombinedOutput()
		// strip seed/mnemonic from output before it is logged, returned
		// or embedded in an error — callers only ever see sanitized text
		sanitized := strings.TrimSpace(sanitizeGlcliOutput(string(out)))
		if err != nil {
			return sanitized, fmt.Errorf("%w: %s", err, sanitized)
		}
		// glcli (<= 0.1.3) prints RPC failures but still exits 0.
		if glcliReportedFailure(sanitized) {
			return sanitized, fmt.Errorf("glcli reported failure (exit 0): %s", sanitized)
		}
		return sanitized, nil
	}

	if needRegister {
		// A mnemonic restore must not require a developer certificate. Try
		// scheduler recovery first; the certificate is only needed to
		// register a brand-new node.
		logger.Logger.Info("Attempting to recover existing greenlight node")
		out, recErr := run("-d", dataDir, "-n", network, "scheduler", "recover")
		if recErr == nil {
			if _, statErr := os.Stat(credsBlob); statErr != nil {
				recErr = fmt.Errorf("recover left no credentials.gfs: %s", strings.TrimSpace(out))
			}
		}
		if recErr == nil {
			logger.Logger.Info("Recovered greenlight device credentials")
		} else {
			logger.Logger.WithError(recErr).Warn("recover failed")
			if nobodyCrt == "" || nobodyKey == "" {
				return "", "", fmt.Errorf("GL_NOBODY_CRT and GL_NOBODY_KEY required to register a greenlight node (recovery failed: %v)", recErr)
			}

			logger.Logger.Info("Registering greenlight node via glcli")
			out, regErr := run("-d", dataDir, "-n", network, "scheduler", "register")
			// glcli can exit 0 while still printing "Failed to register node"
			// (node already exists). Treat missing credentials.gfs as failure
			// and fall through to recover — that is the mnemonic reinstall path.
			if _, statErr := os.Stat(credsBlob); statErr != nil {
				if regErr == nil {
					regErr = fmt.Errorf("register left no credentials.gfs: %s", strings.TrimSpace(out))
				}
			}
			if regErr != nil {
				logger.Logger.WithError(regErr).Warn("register failed, trying recover")
				out2, recErr2 := run("-d", dataDir, "-n", network, "scheduler", "recover")
				if recErr2 != nil {
					return "", "", fmt.Errorf("register failed (%v); recover failed: %w\nregister: %s\nrecover: %s", regErr, recErr2, out, out2) // outputs are sanitized
				}
				logger.Logger.Info("Recovered greenlight device credentials")
			} else {
				logger.Logger.WithField("out", out).Info("Registered greenlight node") // sanitized
			}
		}
	}

	if _, err := os.Stat(credsBlob); err != nil {
		return "", "", fmt.Errorf("credentials.gfs missing in %s", dataDir)
	}
	if err := os.Chmod(credsBlob, 0o600); err != nil {
		return "", "", fmt.Errorf("chmod credentials.gfs: %w", err)
	}

	// schedule (wake)
	if _, err := run("-d", dataDir, "-n", network, "scheduler", "schedule"); err != nil {
		logger.Logger.WithError(err).Warn("glcli schedule failed (node domain may still wake on connect)")
	}

	credsDir = filepath.Join(dataDir, deviceCredsDirName)
	nodeURI, err = extractDeviceCreds(credsBlob, credsDir)
	if err != nil {
		return "", "", fmt.Errorf("extract device credentials: %w", err)
	}
	if err := hardenPerms(dataDir); err != nil {
		return "", "", fmt.Errorf("harden greenlight data dir permissions: %w", err)
	}
	logger.Logger.WithField("node_uri", nodeURI).Info("Extracted greenlight device credentials")

	// Required PEMs
	for _, f := range []string{"ca.pem", "client.pem", "client-key.pem"} {
		if _, err := os.Stat(filepath.Join(credsDir, f)); err != nil {
			return "", "", fmt.Errorf("missing %s after extract", f)
		}
	}
	return credsDir, nodeURI, nil
}

var reGrpcURI = regexp.MustCompile(`grpc_uri:\s*"([^"]+)"`)

// ScheduleNodeURIForRegtest asks the scheduler (via glcli) where the node
// runs. DEV ONLY: used solely for network "regtest" against a local
// gl-testserver whose nodes get random localhost ports per schedule. On
// real networks the node URI is derived from the device certificate.
func ScheduleNodeURIForRegtest(dataDir, network, glcliPath, expectedSHA256 string) (string, error) {
	if network != "regtest" {
		return "", fmt.Errorf("scheduler node-uri override is regtest-only")
	}
	bin, err := resolveGlcli(glcliPath)
	if err != nil {
		return "", err
	}
	if err := VerifyGlcliSHA256(bin, expectedSHA256); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "-d", dataDir, "-n", network, "scheduler", "schedule").CombinedOutput() // #nosec G204 -- fixed argv
	if err != nil {
		return "", fmt.Errorf("glcli scheduler schedule: %w: %s", err, sanitizeGlcliOutput(string(out)))
	}
	m := reGrpcURI.FindStringSubmatch(string(out))
	if m == nil {
		return "", fmt.Errorf("no grpc_uri in schedule output")
	}
	return strings.TrimPrefix(strings.TrimPrefix(m[1], "https://"), "http://"), nil
}

// glcliReportedFailure detects glcli failures that exit with status 0
// (observed: "Failed to register node: status: ...", "Failed to export node",
// "Error calling method Xpay: RpcError ...").
func glcliReportedFailure(out string) bool {
	for _, line := range strings.Split(out, "\n") {
		l := strings.TrimSpace(line)
		if strings.HasPrefix(l, "Failed to ") || strings.HasPrefix(l, "Error calling method ") ||
			(strings.HasPrefix(l, "status: ") && strings.Contains(l, "message:")) {
			return true
		}
	}
	return false
}

// canonicalMnemonic returns the single-spaced form of a BIP39 phrase: seed
// derivation is defined over the exact string, so stray whitespace would give
// a different node seed for the same words.
func canonicalMnemonic(mnemonic string) string {
	return strings.Join(strings.Fields(mnemonic), " ")
}
