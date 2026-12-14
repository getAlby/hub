package greenlight

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/kelseyhightower/envconfig"

	"github.com/getAlby/hub/config"
	"github.com/getAlby/hub/events"
	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/logger"
)

// Env is the Greenlight configuration. It is read here rather than in the
// shared config package, which only knows the backend type.
type Env struct {
	// Enabled gates the backend: LN_BACKEND_TYPE=GREENLIGHT fails to start
	// unless GREENLIGHT_ENABLED=true.
	Enabled bool `envconfig:"GREENLIGHT_ENABLED"`
	// Developer certificate for registering a new node (PEM text or file
	// paths). Not needed once the node is registered.
	NobodyCrt string `envconfig:"GL_NOBODY_CRT"`
	NobodyKey string `envconfig:"GL_NOBODY_KEY"`
	// glcli runs the local signer; its SHA-256 is pinned because the signer
	// reads hsm_secret.
	GlcliPath   string `envconfig:"GREENLIGHT_GLCLI_PATH"`
	GlcliSHA256 string `envconfig:"GREENLIGHT_GLCLI_SHA256"`
	// Connect-only (development) mode, without a mnemonic in the hub.
	CredsPath     string `envconfig:"GREENLIGHT_CREDS_PATH"`
	NodeURI       string `envconfig:"GREENLIGHT_NODE_URI"`
	ServerName    string `envconfig:"GREENLIGHT_SERVER_NAME"`
	SignerDataDir string `envconfig:"GREENLIGHT_SIGNER_DATA_DIR"`
	// ConnectOnly selects the preconfigured path even when the Hub has a
	// mnemonic (shared key initialization creates one during setup). Without
	// it, existing GREENLIGHT_CREDS_PATH/GREENLIGHT_NODE_URI also select the
	// preconfigured path; product provisioning remains the default for a
	// mnemonic-only setup.
	ConnectOnly bool `envconfig:"GREENLIGHT_CONNECT_ONLY"`
	// LSPS2 JIT channel limits (see Config).
	JitMaxFeeSat               uint64 `envconfig:"GREENLIGHT_JIT_MAX_FEE_SAT"`
	JitMaxFeePercent           uint64 `envconfig:"GREENLIGHT_JIT_MAX_FEE_PERCENT"`
	JitMinPaymentSizeSat       uint64 `envconfig:"GREENLIGHT_JIT_MIN_PAYMENT_SIZE_SAT"`
	JitMaxPaymentSizeSat       uint64 `envconfig:"GREENLIGHT_JIT_MAX_PAYMENT_SIZE_SAT"`
	Lsps2LspNodeId             string `envconfig:"GREENLIGHT_LSPS2_LSP_ID"`
	RefuseJitAfterLspViolation bool   `envconfig:"GREENLIGHT_REFUSE_JIT_AFTER_LSP_VIOLATION"`
	AutoCloseStuckLockin       bool   `envconfig:"GREENLIGHT_AUTO_CLOSE_STUCK_LOCKIN"`
}

const signerStartTimeout = 15 * time.Second

// Enabled reports whether the Greenlight backend may be offered: the operator
// set GREENLIGHT_ENABLED=true and the OS is Linux. The hub reports it in
// /api/info so the setup screen lists Greenlight only when it can start.
func Enabled() bool {
	var env Env
	if err := envconfig.Process("", &env); err != nil {
		return false
	}
	return env.Enabled && runtime.GOOS == "linux"
}

// errLinuxOnly is returned on every OS except Linux, where the signer supervisor
// (process groups, procfs) is not available.
var errLinuxOnly = errors.New("Greenlight is supported on Linux only")

// Launch starts the Greenlight backend: it registers or recovers the node
// (first start), runs the local signer and connects to the node. The signer
// is stopped, and its seed file shredded, when the returned client shuts down.
func Launch(ctx context.Context, cfg config.Config, eventPublisher events.EventPublisher, encryptionKey string) (lnclient.LNClient, error) {
	var env Env
	if err := envconfig.Process("", &env); err != nil {
		return nil, fmt.Errorf("greenlight env: %w", err)
	}
	if !env.Enabled {
		return nil, errors.New("the Greenlight backend is disabled: set GREENLIGHT_ENABLED=true")
	}
	if runtime.GOOS != "linux" {
		return nil, errLinuxOnly
	}
	glNet, err := greenlightNetwork(cfg.GetNetwork())
	if err != nil {
		return nil, err
	}

	workdir := filepath.Join(cfg.GetEnv().Workdir, "greenlight")
	mnemonic, _ := cfg.Get("Mnemonic", encryptionKey)
	product := useProductProvisioning(mnemonic, env)
	signerDir := workdir
	if !product && env.SignerDataDir != "" {
		signerDir = env.SignerDataDir
	}
	credsPath, _ := cfg.Get("GreenlightCredsPath", encryptionKey)
	nodeURI, _ := cfg.Get("GreenlightNodeURI", encryptionKey)
	if !product {
		if credsPath == "" {
			credsPath = env.CredsPath
		}
		if nodeURI == "" {
			nodeURI = env.NodeURI
		}
	}

	var signer *GreenlightSignerService
	if product {
		if strings.TrimSpace(env.GlcliSHA256) == "" {
			return nil, errors.New("greenlight: GREENLIGHT_GLCLI_SHA256 is required")
		}
		crt, key := env.NobodyCrt, env.NobodyKey
		var certCleanup func()
		if strings.Contains(crt, "-----BEGIN CERTIFICATE-----") && strings.Contains(key, "PRIVATE KEY") {
			crt, key, certCleanup, err = MaterializeDeveloperCert(workdir, crt, key)
			if err != nil {
				return nil, fmt.Errorf("materialize greenlight developer cert: %w", err)
			}
		}
		dir, uri, err := EnsureProvisioned(ctx, ProvisionOptions{
			DataDir:        signerDir,
			Network:        glNet,
			GlcliPath:      env.GlcliPath,
			NobodyCrt:      crt,
			NobodyKey:      key,
			Mnemonic:       mnemonic,
			ExpectedSHA256: env.GlcliSHA256,
		})
		if certCleanup != nil {
			certCleanup()
		}
		if err != nil {
			return nil, fmt.Errorf("greenlight provision: %w", err)
		}
		credsPath = dir
		if nodeURI == "" {
			nodeURI = uri
		}
		_ = cfg.SetUpdate("GreenlightCredsPath", credsPath, "")
		_ = cfg.SetUpdate("GreenlightNodeURI", nodeURI, "")
		if signer, err = startSigner(ctx, signerDir, glNet, env, eventPublisher); err != nil {
			return nil, errors.Join(err, stopSigner(signer, signerDir, env.GlcliPath, true))
		}
	} else {
		if credsPath == "" || nodeURI == "" {
			return nil, errors.New("greenlight requires a mnemonic (setup) or GREENLIGHT_CREDS_PATH and GREENLIGHT_NODE_URI")
		}
		if _, statErr := os.Stat(filepath.Join(signerDir, "hsm_secret")); statErr == nil {
			if signer, err = startSigner(ctx, signerDir, glNet, env, eventPublisher); err != nil {
				return nil, errors.Join(err, stopSigner(signer, signerDir, env.GlcliPath, false))
			}
		} else {
			logger.Logger.Info("No hsm_secret in the greenlight signer dir; assuming an external signer")
		}
	}

	c := Config{
		CredsPath:                  credsPath,
		NodeURI:                    nodeURI,
		ServerName:                 env.ServerName,
		Network:                    glNet,
		SignerDataDir:              signerDir,
		RefuseJitAfterLspViolation: env.RefuseJitAfterLspViolation,
		JitMaxFeePercent:           env.JitMaxFeePercent,
		Lsps2LspNodeId:             env.Lsps2LspNodeId,
		AutoCloseStuckLockin:       env.AutoCloseStuckLockin,
		JitMaxFeeMsat:              env.JitMaxFeeSat * 1000,
		JitMinPaymentSizeMsat:      env.JitMinPaymentSizeSat * 1000,
		JitMaxPaymentSizeMsat:      env.JitMaxPaymentSizeSat * 1000,
		JitChannelsEnabled: func() bool {
			v, _ := cfg.Get("JitChannelsEnabled", "")
			return v != "false"
		},
	}
	if signer != nil {
		c.SignerStatusProvider = signer.Status
		c.OnShutdown = func() error { return stopSigner(signer, signerDir, env.GlcliPath, product) }
	}
	svc, err := NewGreenlightService(ctx, eventPublisher, workdir, c)
	if err != nil {
		if c.OnShutdown != nil {
			err = errors.Join(err, c.OnShutdown())
		}
		return nil, err
	}
	return svc, nil
}

// useProductProvisioning decides whether Launch should register/recover a
// node from the Hub mnemonic. Existing connect credentials take precedence:
// setup creates a mnemonic even in the preconfigured path, so mnemonic
// presence alone is not a safe mode selector.
func useProductProvisioning(mnemonic string, env Env) bool {
	if mnemonic == "" {
		return false
	}
	return !env.ConnectOnly && env.CredsPath == "" && env.NodeURI == ""
}

func startSigner(ctx context.Context, dir, network string, env Env, pub events.EventPublisher) (*GreenlightSignerService, error) {
	s := NewGreenlightSignerService()
	if err := s.Start(ctx, dir, network, env.GlcliPath, env.GlcliSHA256, pub); err != nil {
		return s, fmt.Errorf("start greenlight signer: %w", err)
	}
	if !waitForSignerRunning(s, signerStartTimeout) {
		msg := s.LastError()
		if msg == "" {
			msg = "signer process not running"
		}
		return s, fmt.Errorf("start greenlight signer: %s", msg)
	}
	return s, nil
}

// stopSigner stops the supervised signer and any orphan for the same data
// dir. With shred, the seed file is removed: the hub re-derives it from the
// encrypted mnemonic on the next unlock.
func stopSigner(s *GreenlightSignerService, dir, glcliPath string, shred bool) error {
	var errs []error
	if s != nil {
		errs = append(errs, s.StopProcess())
	}
	if err := reapGreenlightSigner(dir, glcliPath); err != nil {
		return errors.Join(append(errs, err)...)
	}
	if shred {
		errs = append(errs, ShredSeedFile(dir))
	}
	return errors.Join(errs...)
}

func greenlightNetwork(network string) (string, error) {
	switch network {
	case "mainnet", "bitcoin":
		return "bitcoin", nil
	case "testnet", "testnet3":
		return "testnet", nil
	case "regtest", "signet":
		return network, nil
	case "":
		return "signet", nil
	}
	return "", fmt.Errorf("greenlight: unsupported network %q (use bitcoin, testnet, signet or regtest)", network)
}
