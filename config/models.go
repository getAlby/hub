package config

const (
	LNDBackendType        = "LND"
	LDKBackendType        = "LDK"
	PhoenixBackendType    = "PHOENIX"
	CashuBackendType      = "CASHU"
	CLNBackendType        = "CLN"
	BarkBackendType       = "BARK"
	GreenlightBackendType = "GREENLIGHT"
)

const (
	AutoSwapBalanceThresholdKey = "AutoSwapBalanceThreshold"
	AutoSwapAmountKey           = "AutoSwapAmount"
	AutoSwapDestinationKey      = "AutoSwapDestination"
	AutoSwapXpubIndexStart      = "AutoSwapXpubIndexStart"
)

type AppConfig struct {
	Relay                              string `envconfig:"RELAY" default:"wss://relay.getalby.com,wss://relay2.getalby.com"`
	LNBackendType                      string `envconfig:"LN_BACKEND_TYPE"`
	LNDAddress                         string `envconfig:"LND_ADDRESS"`
	LNDCertFile                        string `envconfig:"LND_CERT_FILE"`
	LNDMacaroonFile                    string `envconfig:"LND_MACAROON_FILE"`
	Workdir                            string `envconfig:"WORK_DIR"`
	Port                               string `envconfig:"PORT" default:"8080"`
	DatabaseUri                        string `envconfig:"DATABASE_URI" default:"nwc.db"`
	LogLevel                           string `envconfig:"LOG_LEVEL" default:"4"`
	LogToFile                          bool   `envconfig:"LOG_TO_FILE" default:"true"`
	Network                            string `envconfig:"NETWORK" default:"bitcoin"`
	EsploraServer                      string `envconfig:"ESPLORA_SERVER"`
	ElectrumServer                     string `envconfig:"ELECTRUM_SERVER" default:"ssl://electrum.getalbypro.com:50002"`
	BitcoindRpcHost                    string `envconfig:"BITCOIND_RPC_HOST"`
	BitcoindRpcPort                    string `envconfig:"BITCOIND_RPC_PORT"`
	BitcoindRpcUser                    string `envconfig:"BITCOIND_RPC_USER"`
	BitcoindRpcPassword                string `envconfig:"BITCOIND_RPC_PASSWORD"`
	LDKGossipSource                    string `envconfig:"LDK_GOSSIP_SOURCE"`
	LDKLogLevel                        string `envconfig:"LDK_LOG_LEVEL" default:"3"`
	LDKMaxChannelSaturationPowerOfHalf uint8  `envconfig:"LDK_MAX_CHANNEL_SATURATION" default:"2"`
	LDKMaxPathCount                    uint8  `envconfig:"LDK_MAX_PATH_COUNT" default:"5"`
	LDKChannelMonitorWarningSizeBytes  uint64 `envconfig:"LDK_CHANNEL_MONITOR_WARNING_SIZE_BYTES" default:"5000000"`
	LDKVssUrl                          string `envconfig:"LDK_VSS_URL" default:"https://vss.getalbypro.com/vss"`
	LDKLiquiditySourceLsps2            string `envconfig:"LDK_LSPS2_ADDRESSES"`
	LDKListeningAddresses              string `envconfig:"LDK_LISTENING_ADDRESSES" default:"[::]:9735"`
	LDKAnnouncementAddresses           string `envconfig:"LDK_ANNOUNCEMENT_ADDRESSES"`
	LDKTransientNetworkGraph           bool   `envconfig:"LDK_TRANSIENT_NETWORK_GRAPH" default:"false"`
	RebalanceServiceUrl                string `envconfig:"REBALANCE_SERVICE_URL" default:"https://megalithic.me"`
	MempoolApi                         string `envconfig:"MEMPOOL_API"` // default depends on NETWORK, see DefaultMempoolApi
	AlbyClientId                       string `envconfig:"ALBY_OAUTH_CLIENT_ID" default:"J2PbXS1yOf"`
	AlbyClientSecret                   string `envconfig:"ALBY_OAUTH_CLIENT_SECRET" default:"rABK2n16IWjLTZ9M1uKU"`
	BaseUrl                            string `envconfig:"BASE_URL"`
	FrontendUrl                        string `envconfig:"FRONTEND_URL"`
	SendEventsToAlby                   bool   `envconfig:"SEND_EVENTS_TO_ALBY" default:"true"`
	AutoLinkAlbyAccount                bool   `envconfig:"AUTO_LINK_ALBY_ACCOUNT" default:"true"`
	PhoenixdAddress                    string `envconfig:"PHOENIXD_ADDRESS"`
	PhoenixdAuthorization              string `envconfig:"PHOENIXD_AUTHORIZATION"`
	GoProfilerAddr                     string `envconfig:"GO_PROFILER_ADDR"`
	EnableAdvancedSetup                bool   `envconfig:"ENABLE_ADVANCED_SETUP" default:"true"`
	AutoUnlockPassword                 string `envconfig:"AUTO_UNLOCK_PASSWORD"`
	SetupCode                          string `envconfig:"SETUP_CODE"`
	LogDBQueries                       bool   `envconfig:"LOG_DB_QUERIES" default:"false"`
	BoltzApi                           string `envconfig:"BOLTZ_API"`
	HideUpdateBanner                   bool   `envconfig:"HIDE_UPDATE_BANNER" default:"false"`
	CLNAddress                         string `envconfig:"CLN_ADDRESS"`
	CLNLightningDir                    string `envconfig:"CLN_LIGHTNING_DIR"`
	CLNAddressHold                     string `envconfig:"CLN_ADDRESS_HOLD"`
	BarkServer                         string `envconfig:"BARK_SERVER" default:"https://ark.second.tech"`
	BarkEsploraServer                  string `envconfig:"BARK_ESPLORA_SERVER" default:"https://mempool.second.tech/api"`
	BarkServerAccessToken              string `envconfig:"BARK_SERVER_ACCESS_TOKEN"`
	BarkLogLevel                       string `envconfig:"BARK_LOG_LEVEL" default:"3"`
	// Greenlight: operator/dev cert for register; paths optional for connect-only mode
	GreenlightCredsPath     string `envconfig:"GREENLIGHT_CREDS_PATH"`
	GreenlightNodeURI       string `envconfig:"GREENLIGHT_NODE_URI"`
	GreenlightServerName    string `envconfig:"GREENLIGHT_SERVER_NAME"`
	GreenlightSignerDataDir string `envconfig:"GREENLIGHT_SIGNER_DATA_DIR"`
	GreenlightNobodyCrt     string `envconfig:"GL_NOBODY_CRT"`
	GreenlightNobodyKey     string `envconfig:"GL_NOBODY_KEY"`
	GreenlightGlcliPath     string `envconfig:"GREENLIGHT_GLCLI_PATH"`
	// Optional pinned SHA-256 of glcli. The signer reads hsm_secret, so a
	// mismatched binary must fail closed. Empty disables the check.
	GreenlightGlcliSHA256 string `envconfig:"GREENLIGHT_GLCLI_SHA256"`
	// Optional hard cap on the LSPS2 opening fee the hub accepts for a JIT
	// invoice (sats). 0 = no cap beyond "fee must be below the amount".
	GreenlightJitMaxFeeSat uint64 `envconfig:"GREENLIGHT_JIT_MAX_FEE_SAT"`
	// Maximum LSPS2 opening fee as a percentage of the invoice amount.
	// 0 = default (25%). 100 = only "fee below the amount".
	GreenlightJitMaxFeePercent uint64 `envconfig:"GREENLIGHT_JIT_MAX_FEE_PERCENT"`
	// Opt in to a cooperative close of an outbound channel that is stuck in
	// lock-in (funding deep enough, hosted node never locked it in). Off by
	// default: the operator reopens afterwards.
	// LSP node id (hex) for the hub's own LSPS2 client flow, which lets the hub
	// choose the invoice preimage (Greenlight's LspInvoice never reveals it).
	// Empty = use Greenlight's LspInvoice.
	// Path on this machine to the Greenlight developer certificate zip, read only
	// during first-run setup (see docs/greenlight). Deleted after it is stored.
	GreenlightCertZipPath          string `envconfig:"GREENLIGHT_CERT_ZIP_PATH"`
	GreenlightLsps2LspNodeId       string `envconfig:"GREENLIGHT_LSPS2_LSP_ID"`
	GreenlightAutoCloseStuckLockin bool   `envconfig:"GREENLIGHT_AUTO_CLOSE_STUCK_LOCKIN"`
	// Verified JIT payment-size bounds for the hosted LSP (sats). These are
	// explicit because Greenlight's LspInvoice RPC does not expose a fee menu.
	// 0 = unknown / do not display or enforce in the UI.
	GreenlightJitMinPaymentSizeSat uint64 `envconfig:"GREENLIGHT_JIT_MIN_PAYMENT_SIZE_SAT"`
	GreenlightJitMaxPaymentSizeSat uint64 `envconfig:"GREENLIGHT_JIT_MAX_PAYMENT_SIZE_SAT"`
	// Stop minting JIT invoices after an LSP skims more than it advertised.
	GreenlightRefuseJitAfterLspViolation bool `envconfig:"GREENLIGHT_REFUSE_JIT_AFTER_LSP_VIOLATION"`

	// Deprecated: old names of variables above. They have no default and are
	// used instead of the new name if set, see applyDeprecatedEnv.
	LDKNetwork             string `envconfig:"LDK_NETWORK"`
	LDKEsploraServer       string `envconfig:"LDK_ESPLORA_SERVER"`
	LDKElectrumServer      string `envconfig:"LDK_ELECTRUM_SERVER"`
	LDKBitcoindRpcHost     string `envconfig:"LDK_BITCOIND_RPC_HOST"`
	LDKBitcoindRpcPort     string `envconfig:"LDK_BITCOIND_RPC_PORT"`
	LDKBitcoindRpcUser     string `envconfig:"LDK_BITCOIND_RPC_USER"`
	LDKBitcoindRpcPassword string `envconfig:"LDK_BITCOIND_RPC_PASSWORD"`
}

func (c *AppConfig) IsDefaultClientId() bool {
	return c.AlbyClientId == "J2PbXS1yOf"
}

func (c *AppConfig) GetBaseFrontendUrl() string {
	url := c.FrontendUrl
	if url == "" {
		url = c.BaseUrl
	}
	return url
}

type Config interface {
	Get(key string, encryptionKey string) (string, error)
	SetIgnore(key string, value string, encryptionKey string) error
	SetUpdate(key string, value string, encryptionKey string) error
	LoadJWTSecret(encryptionKey string) error
	GetJWTSecret() (string, error)
	GetRelayUrls() []string
	GetNetwork() string
	GetMempoolUrl() string
	GetEnv() *AppConfig
	CheckUnlockPassword(password string) bool
	IsUnlockPasswordCheckSet() (bool, error)
	ChangeUnlockPassword(currentUnlockPassword string, newUnlockPassword string) error
	SetAutoUnlockPassword(unlockPassword string) error
	SaveUnlockPasswordCheck(encryptionKey string) error
	SetupCompleted() (bool, error)
	GetCurrency() string
	SetCurrency(value string) error
	GetBitcoinDisplayFormat() string
	SetBitcoinDisplayFormat(value string) error
}
