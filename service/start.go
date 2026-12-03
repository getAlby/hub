package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/getAlby/hub/db"
	"github.com/getAlby/hub/nip47/models"
	"github.com/getAlby/hub/swaps"
	"github.com/getAlby/hub/version"

	"github.com/getAlby/go-nostr"
	"github.com/getAlby/go-nostr/nip19"
	"github.com/sirupsen/logrus"

	"github.com/getAlby/hub/config"
	"github.com/getAlby/hub/constants"
	"github.com/getAlby/hub/events"
	"github.com/getAlby/hub/lnclient"
	"github.com/getAlby/hub/lnclient/bark"
	"github.com/getAlby/hub/lnclient/cashu"
	"github.com/getAlby/hub/lnclient/cln"
	"github.com/getAlby/hub/lnclient/greenlight"
	"github.com/getAlby/hub/lnclient/ldk"
	"github.com/getAlby/hub/lnclient/lnd"
	"github.com/getAlby/hub/lnclient/phoenixd"
	"github.com/getAlby/hub/logger"
)

func (svc *service) startNostr(ctx context.Context) error {
	relayUrls := svc.cfg.GetRelayUrls()
	if len(relayUrls) == 0 {
		return errors.New("no relay URLs found")
	}

	npub, err := nip19.EncodePublicKey(svc.keys.GetNostrPublicKey())
	if err != nil {
		logger.Logger.WithError(err).Error("Error converting nostr privkey to pubkey")
		return err
	}

	logger.Logger.WithFields(logrus.Fields{
		"npub":       npub,
		"hex":        svc.keys.GetNostrPublicKey(),
		"version":    version.Tag,
		"relay_urls": relayUrls,
	}).Info("Starting Alby Hub")

	// To debug go-nostr, run with -tags "debug dev" (dev tag so LND build doesn't break with debug tag set)
	// go run -tags "debug dev" -ldflags="-X 'github.com/getAlby/hub/version.Tag=v1.20.0'" cmd/http/main.go
	if logger.Logger.GetLevel() >= logrus.DebugLevel {
		nostr.InfoLogger.SetOutput(logger.Logger.Out)
		nostr.DebugLogger.SetOutput(logger.Logger.Out)
	}

	// Start infinite loop which will be only broken by canceling ctx (SIGINT)
	pool := nostr.NewSimplePool(ctx, nostr.WithRelayOptions(
		nostr.WithNoticeHandler(svc.noticeHandler),
		nostr.WithRequestHeader(http.Header{
			"User-Agent": {"AlbyHub/" + version.Tag},
		}),
	))

	// initially try connect to relays (if hub has no apps, pool won't connect to relays by default)
	for _, relayUrl := range svc.cfg.GetRelayUrls() {
		_, err := pool.EnsureRelay(relayUrl)
		if err != nil {
			logger.Logger.WithError(err).WithField("relay_url", relayUrl).Error("failed to initially connect to relay")
		}
	}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			default:
				svc.relayStatuses = nil
				for _, relayUrl := range svc.cfg.GetRelayUrls() {
					relay, ok := pool.Relays.Load(relayUrl)
					svc.relayStatuses = append(svc.relayStatuses, RelayStatus{
						Url:    relayUrl,
						Online: ok && relay != nil && relay.IsConnected(),
					})
				}
				time.Sleep(10 * time.Second)
			}
		}
	}()

	svc.nip47Service.StartNotifier(ctx, pool)
	svc.nip47Service.StartNip47InfoPublisher(ctx, pool, svc.GetLNClient())

	// register a subscriber for events of "nwc_app_created" which handles creation of nostr subscription for new app
	createAppEventListener := &createAppConsumer{svc: svc, pool: pool}
	svc.eventPublisher.RegisterSubscriber(createAppEventListener)

	// register a subscriber for events of "nwc_app_updated" which handles re-publishing of nip47 event info
	updateAppEventListener := &updateAppConsumer{svc: svc}
	svc.eventPublisher.RegisterSubscriber(updateAppEventListener)

	// start each app wallet subscription which have a child derived wallet key
	svc.startAllExistingAppsWalletSubscriptions(ctx, pool)

	// check if there are still legacy apps in DB
	var legacyAppCount int64
	result := svc.db.Model(&db.App{}).Where("wallet_pubkey IS NULL").Count(&legacyAppCount)
	if result.Error != nil {
		logger.Logger.WithError(result.Error).Error("Failed to count Legacy Apps")
	}
	if legacyAppCount > 0 {
		go func() {
			logger.Logger.WithField("legacy_app_count", legacyAppCount).Info("Starting legacy app subscription")
			// legacy single wallet subscription - only subscribe once for all legacy apps
			// to ensure we do not get duplicate events
			svc.startAppWalletSubscription(ctx, pool, svc.keys.GetNostrPublicKey())
		}()
	}

	go func() {
		<-ctx.Done()
		logger.Logger.Info("Main context cancelled, exiting...")

		pool.Close("exiting")
		logger.Logger.Info("Relay subroutine ended")

		svc.eventPublisher.RemoveSubscriber(createAppEventListener)
		svc.eventPublisher.RemoveSubscriber(updateAppEventListener)
	}()

	return nil
}

// In case the relay somehow loses events or the hub updates with
// new capabilities, we re-publish info events for all apps on startup
// to ensure that they are retrievable for all connections
func (svc *service) publishAllAppInfoEvents() {
	func() {
		var legacyAppCount int64
		result := svc.db.Model(&db.App{}).Where("wallet_pubkey IS NULL").Count(&legacyAppCount)
		if result.Error != nil {
			logger.Logger.WithError(result.Error).Error("Failed to fetch App records with empty WalletPubkey")
			return
		}
		if legacyAppCount > 0 {
			logger.Logger.WithField("legacy_app_count", legacyAppCount).Debug("Enqueuing publish of legacy info event")
			for _, relayUrl := range svc.cfg.GetRelayUrls() {
				svc.nip47Service.EnqueueNip47InfoPublishRequest(0 /* unused */, svc.keys.GetNostrPublicKey(), svc.keys.GetNostrSecretKey(), relayUrl)
			}
		}
	}()

	var apps []db.App
	result := svc.db.Where("wallet_pubkey IS NOT NULL").Find(&apps)
	if result.Error != nil {
		logger.Logger.WithError(result.Error).Error("Failed to fetch App records with non-empty WalletPubkey")
		return
	}

	for _, app := range apps {
		func(app db.App) {
			// queue info event publish request for all existing apps
			walletPrivKey, err := svc.keys.GetAppWalletKey(app.ID)
			if err != nil {
				logger.Logger.WithError(err).WithFields(logrus.Fields{
					"app_id": app.ID}).Error("Could not get app wallet key")
				return
			}
			logger.Logger.WithField("app_id", app.ID).Debug("Enqueuing publish of app info event")
			for _, relayUrl := range svc.cfg.GetRelayUrls() {
				svc.nip47Service.EnqueueNip47InfoPublishRequest(app.ID, *app.WalletPubkey, walletPrivKey, relayUrl)
			}
		}(app)
	}
}

func (svc *service) startAllExistingAppsWalletSubscriptions(ctx context.Context, pool *nostr.SimplePool) {
	var apps []db.App
	result := svc.db.Where("wallet_pubkey IS NOT NULL").Find(&apps)
	if result.Error != nil {
		logger.Logger.WithError(result.Error).Error("Failed to fetch App records with non-empty WalletPubkey")
		return
	}

	for _, app := range apps {
		go func(app db.App) {
			svc.startAppWalletSubscription(ctx, pool, *app.WalletPubkey)
		}(app)
	}
}

func (svc *service) startAppWalletSubscription(ctx context.Context, pool *nostr.SimplePool, appWalletPubKey string) error {

	logger.Logger.Info("Subscribing to events for wallet ", appWalletPubKey)

	filter := nostr.Filter{
		Tags:  nostr.TagMap{"p": []string{appWalletPubKey}},
		Kinds: []int{models.REQUEST_KIND},
	}

	for {
		subCtx, cancelSubscription := context.WithCancel(ctx)
		eventsChannel := pool.SubscribeMany(subCtx, svc.cfg.GetRelayUrls(), filter)

		// register a subscriber for "nwc_app_deleted" events, which handles
		// cancelling the nostr subscription and nip47 info event deletion
		deleteAppSubscriber := deleteAppConsumer{
			cancelSubscription: cancelSubscription,
			walletPubkey:       appWalletPubKey,
			svc:                svc,
			pool:               pool,
		}

		svc.eventPublisher.RegisterSubscriber(&deleteAppSubscriber)

		err := svc.watchSubscription(subCtx, pool, eventsChannel)

		svc.eventPublisher.RemoveSubscriber(&deleteAppSubscriber)
		if err != nil {
			logger.Logger.WithError(err).Error("got an error from the relay while listening to subscription, resubscribing")
			time.Sleep(3 * time.Second)
			continue
		}
		break
	}
	return nil
}

func (svc *service) watchSubscription(ctx context.Context, pool *nostr.SimplePool, eventsChannel chan nostr.RelayEvent) error {
	eventsChannelClosed := make(chan struct{})
	go func() {
		// loop through incoming events
		for event := range eventsChannel {
			select {
			case <-ctx.Done():
				return
			default:
				go svc.nip47Service.HandleEvent(ctx, pool, event.Event, svc.GetLNClient())
			}
		}
		logger.Logger.Debug("Relay subscription events channel ended")
		eventsChannelClosed <- struct{}{}
	}()

	select {
	case <-ctx.Done():
		logger.Logger.Info("Exiting subscription due to context exit...")
		return nil
	case <-eventsChannelClosed:
		// in go-nostr pool, currently if the relay sends a close that is not "auth-required:"
		// this will trigger closing the subscription channel. We return an error to trigger a resubscribe.
		logger.Logger.Info("Subscription was exited abnormally")
		return errors.New("subscription exited abnormally")
	}
}

// startAppWithRetries runs StartApp with capped exponential backoff until it
// succeeds or fails permanently. It is used for auto-unlock on startup: a hub
// that boots before its internet connection is restored (e.g. after a power
// cut) must not silently stay locked because the first start attempt failed.
func (svc *service) startAppWithRetries(encryptionKey string) {
	backoff := 10 * time.Second
	const maxBackoff = 5 * time.Minute

	for {
		err := svc.StartApp(encryptionKey)
		if err == nil {
			return
		}
		if errors.Is(err, ErrAlreadyStarted) {
			logger.Logger.Info("App was started manually, stopping auto-unlock retries")
			return
		}
		if errors.Is(err, ErrInvalidPassword) || errors.Is(err, ErrIncompleteWalletData) {
			logger.Logger.WithError(err).Error("Auto-unlock failed permanently, not retrying")
			return
		}

		logger.Logger.WithError(err).WithField("retry_in", backoff.String()).Error("Auto-unlock failed, retrying")
		select {
		case <-svc.ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

// WithStartLock runs fn while holding the start/stop lock, returning
// ErrAppBusy if a start, stop or setup operation is already in progress.
func (svc *service) WithStartLock(fn func() error) error {
	if !svc.startMutex.TryLock() {
		return ErrAppBusy
	}
	defer svc.startMutex.Unlock()
	return fn()
}

func (svc *service) StartApp(encryptionKey string) error {
	// do not allow to start twice in case this is somehow called twice
	return svc.WithStartLock(func() error {
		return svc.startAppInternal(encryptionKey)
	})
}

// cleanupFailedStart removes local signing material if a start attempt fails.
// It is idempotent and reports every shred error, including failures before
// the signer service was created.
func cleanupFailedStart(svc *service) error {
	return svc.stopGreenlightSigner()
}

func startErrorWithCleanup(startErr error, svc *service) error {
	if cleanupErr := cleanupFailedStart(svc); cleanupErr != nil {
		logger.Logger.WithError(cleanupErr).Error("Failed to clean up Greenlight signer after start failure")
		return errors.Join(startErr, cleanupErr)
	}
	return startErr
}

func shouldFailSetupOnNodeInfoError(backendType string, infoErr error, setupCompleted func() (bool, error)) (bool, error) {
	if infoErr == nil || backendType != config.GreenlightBackendType {
		return false, nil
	}
	complete, err := setupCompleted()
	if err != nil {
		return false, errors.Join(infoErr, fmt.Errorf("check setup state after node info failure: %w", err))
	}
	return !complete, nil
}

func (svc *service) startAppInternal(encryptionKey string) error {
	defer func() {
		svc.startupState = ""
	}()

	svc.startupState = "Initializing"
	albyIdentifier, err := svc.albyOAuthSvc.GetUserIdentifier()
	if err != nil {
		return err
	}
	if albyIdentifier != "" && !svc.albyOAuthSvc.IsConnected(svc.ctx) {
		return errors.New("alby account is not authenticated")
	}

	if svc.lnClient != nil {
		return ErrAlreadyStarted
	}
	unlockPasswordCheckSet, err := svc.cfg.IsUnlockPasswordCheckSet()
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to check unlock password check")
		return fmt.Errorf("check unlock password check: %w", err)
	}
	if !unlockPasswordCheckSet {
		logger.Logger.Error("Unlock password check is missing from the database")
		return ErrIncompleteWalletData
	}
	if !svc.cfg.CheckUnlockPassword(encryptionKey) {
		logger.Logger.Errorf("Invalid password")
		return ErrInvalidPassword
	}

	err = svc.cfg.LoadJWTSecret(encryptionKey)
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to load JWT secret")
		return err
	}

	err = svc.keys.Init(svc.cfg, encryptionKey)
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to init nostr keys")
		return err
	}

	ctx, cancelFn := context.WithCancel(svc.ctx)

	svc.startupState = "Launching Node"
	err = svc.launchLNBackend(ctx, encryptionKey)
	if err != nil {
		logger.Logger.Errorf("Failed to launch LN backend: %v", err)
		svc.eventPublisher.Publish(&events.Event{
			Event: "nwc_node_start_failed",
		})
		// GL signer may have been started inside launchGreenlight — stop it
		// so keys are not left live after a failed unlock/start.
		err = startErrorWithCleanup(err, svc)
		cancelFn()
		return err
	}

	svc.swapsService = swaps.NewSwapsService(ctx, svc.db, svc.cfg, svc.keys, svc.eventPublisher, svc.GetLNClient(), svc.transactionsService, svc.albySvc, encryptionKey)

	svc.publishAllAppInfoEvents()

	svc.startupState = "Connecting To Relay"
	err = svc.startNostr(ctx)
	if err != nil {
		err = startErrorWithCleanup(err, svc)
		cancelFn()
		return err
	}

	svc.appCancelFn = cancelFn
	svc.claimRunningSignerOwnership()
	return nil
}

func (svc *service) launchLNBackend(ctx context.Context, encryptionKey string) error {
	if svc.lnClient != nil {
		logger.Logger.Error("LNClient already started")
		return errors.New("LNClient already started")
	}
	svc.beginGreenlightLaunch()

	svc.wg.Add(1)
	go func() {
		// ensure the LNClient is stopped properly before exiting
		<-ctx.Done()
		svc.stopLNClient()
	}()

	lnBackend, _ := svc.cfg.Get("LNBackendType", "")
	if lnBackend == "" {
		return errors.New("no LNBackendType specified")
	}

	logger.Logger.Infof("Launching LN Backend: %s", lnBackend)
	if lnBackend != config.GreenlightBackendType {
		svc.glSignerDir = ""
	}
	var lnClient lnclient.LNClient
	var err error
	vssEnabled := false
	switch lnBackend {
	case config.LNDBackendType:
		LNDAddress, _ := svc.cfg.Get("LNDAddress", encryptionKey)
		LNDCertHex, _ := svc.cfg.Get("LNDCertHex", encryptionKey)
		LNDMacaroonHex, _ := svc.cfg.Get("LNDMacaroonHex", encryptionKey)
		lnClient, err = lnd.NewLNDService(ctx, svc.eventPublisher, LNDAddress, LNDCertHex, LNDMacaroonHex)
	case config.LDKBackendType:
		mnemonic, _ := svc.cfg.Get("Mnemonic", encryptionKey)
		ldkWorkdir := path.Join(svc.cfg.GetEnv().Workdir, "ldk")
		var vssToken string
		vssToken, err = svc.requestVssToken(ctx)
		if err != nil {
			logger.Logger.WithError(err).Error("Failed to request VSS token")
			return err
		}
		vssEnabled = vssToken != ""

		svc.startupState = "Launching Node"
		setStartupState := func(startupState string) {
			svc.startupState = startupState
		}

		channelPeerSuggestions, suggestionsErr := svc.albySvc.GetChannelPeerSuggestions(ctx)
		if suggestionsErr != nil {
			logger.Logger.WithError(suggestionsErr).Warn("Failed to fetch channel peer suggestions for LSPS2 liquidity source")
		}
		lnClient, err = ldk.NewLDKService(ctx, svc.cfg, svc.eventPublisher, mnemonic, ldkWorkdir, vssToken, setStartupState, channelPeerSuggestions)
	case config.PhoenixBackendType:
		PhoenixdAddress, _ := svc.cfg.Get("PhoenixdAddress", encryptionKey)
		PhoenixdAuthorization, _ := svc.cfg.Get("PhoenixdAuthorization", encryptionKey)

		lnClient, err = phoenixd.NewPhoenixService(ctx, PhoenixdAddress, PhoenixdAuthorization)
	case config.CashuBackendType:
		mnemonic, _ := svc.cfg.Get("Mnemonic", encryptionKey)
		cashuMintUrl, _ := svc.cfg.Get("CashuMintUrl", encryptionKey)
		cashuWorkdir := path.Join(svc.cfg.GetEnv().Workdir, "cashu")

		lnClient, err = cashu.NewCashuService(svc.cfg, cashuWorkdir, mnemonic, cashuMintUrl)
	case config.BarkBackendType:
		mnemonic, _ := svc.cfg.Get("Mnemonic", encryptionKey)
		env := svc.cfg.GetEnv()
		barkWorkdir := path.Join(env.Workdir, "bark")

		lnClient, err = bark.NewBarkService(ctx, svc.eventPublisher, barkWorkdir, mnemonic, bark.Config{
			Network:           svc.cfg.GetNetwork(),
			ServerAddress:     env.BarkServer,
			EsploraAddress:    env.BarkEsploraServer,
			ServerAccessToken: env.BarkServerAccessToken,
			LogLevel:          env.BarkLogLevel,
			LogToFile:         env.LogToFile,
		})
	case config.CLNBackendType:
		CLNAddress, _ := svc.cfg.Get("CLNAddress", encryptionKey)
		CLNLightningDir, _ := svc.cfg.Get("CLNLightningDir", encryptionKey)
		CLNAddressHold, _ := svc.cfg.Get("CLNAddressHold", encryptionKey)
		lnClient, err = cln.NewCLNService(ctx, svc.eventPublisher, CLNAddress, CLNLightningDir, CLNAddressHold)
	case config.GreenlightBackendType:
		lnClient, err = svc.launchGreenlight(ctx, encryptionKey)
	default:
		logger.Logger.WithField("backend_type", lnBackend).Error("Unsupported LNBackendType")
		return fmt.Errorf("unsupported backend type: %s", lnBackend)
	}
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to launch LN backend")
		return err
	}

	// TODO: call a method on the LNClient here to check the LNClient is actually connectable,
	// (e.g. lnClient.CheckConnection()) Rather than it being a side-effect
	// in the LNClient init function

	svc.lnClient = lnClient
	// bounded: a remote/frozen node (e.g. Greenlight) must never block startup
	infoCtx, infoCancel := context.WithTimeout(ctx, 15*time.Second)
	info, err := lnClient.GetInfo(infoCtx)
	infoCancel()
	if err != nil {
		failSetup, gateErr := shouldFailSetupOnNodeInfoError(lnBackend, err, svc.cfg.SetupCompleted)
		if gateErr != nil {
			svc.lnClient = nil
			shutdownErr := lnClient.Shutdown()
			if shutdownErr != nil {
				return errors.Join(gateErr, fmt.Errorf("shutdown greenlight client after setup probe failure: %w", shutdownErr))
			}
			return gateErr
		}
		if failSetup {
			svc.lnClient = nil
			setupErr := fmt.Errorf("greenlight node not ready during setup: %w", err)
			if shutdownErr := lnClient.Shutdown(); shutdownErr != nil {
				logger.Logger.WithError(shutdownErr).Warn("Failed to shut down Greenlight client after setup probe failure")
				setupErr = errors.Join(setupErr, fmt.Errorf("shutdown greenlight client after setup probe failure: %w", shutdownErr))
			}
			return setupErr
		}
		logger.Logger.WithError(err).Error("Failed to fetch node info (continuing degraded)")
	}
	if info != nil {
		svc.eventPublisher.SetGlobalProperty("node_id", info.Pubkey)
		svc.eventPublisher.SetGlobalProperty("network", info.Network)
	}

	// Mark that the node has successfully started
	// This will ensure the user cannot go through the setup again
	err = svc.cfg.SetUpdate("NodeLastStartTime", strconv.FormatInt(time.Now().Unix(), 10), "")
	if err != nil {
		logger.Logger.WithError(err).Error("Failed to set last node start time")
	}

	svc.eventPublisher.Publish(&events.Event{
		Event: "nwc_node_started",
		Properties: map[string]interface{}{
			"node_type":   lnBackend,
			"vss_enabled": vssEnabled,
		},
	})

	// Greenlight: if pending_payments.json was lost, re-arm reconciliation
	// for every hub-pending outgoing payment (budget stays held until the
	// hosted node confirms). Other backends reconcile via their own events.
	if gl, ok := lnClient.(*greenlight.GreenlightService); ok {
		var pending []db.Transaction
		if err := svc.db.Where("type = ? AND state = ?", constants.TRANSACTION_TYPE_OUTGOING, constants.TRANSACTION_STATE_PENDING).Find(&pending).Error; err != nil {
			logger.Logger.WithError(err).Warn("Failed to list pending payments for orphan recovery")
		} else if len(pending) > 0 {
			hashes := make([]string, 0, len(pending))
			for _, tx := range pending {
				hashes = append(hashes, tx.PaymentHash)
			}
			logger.Logger.WithField("count", len(hashes)).Info("Re-arming Greenlight payment reconciliation for hub-pending payments")
			go gl.TrackOrphanPendingHashes(ctx, hashes)
		}
	}

	return nil
}

func (svc *service) requestVssToken(ctx context.Context) (string, error) {
	nodeLastStartTime, _ := svc.cfg.Get("NodeLastStartTime", "")

	// for brand new nodes, consider enabling VSS
	if nodeLastStartTime == "" && svc.cfg.GetEnv().LDKVssUrl != "" {
		svc.startupState = "Checking Subscription"
		albyUserIdentifier, err := svc.albyOAuthSvc.GetUserIdentifier()
		if err != nil {
			logger.Logger.WithError(err).Error("Failed to fetch alby user identifier")
			return "", err
		}
		if albyUserIdentifier != "" {
			me, err := svc.albyOAuthSvc.GetMe(ctx)
			if err != nil {
				logger.Logger.WithError(err).Error("Failed to fetch alby user")
				return "", err
			}
			// only activate VSS for Alby paid subscribers
			if me.Subscription.PlanCode != "" {
				svc.cfg.SetUpdate("LdkVssEnabled", "true", "")
			}
		}
	}

	vssToken := ""
	vssEnabled, _ := svc.cfg.Get("LdkVssEnabled", "")
	if vssEnabled == "true" {
		svc.startupState = "Fetching VSS token"
		vssNodeIdentifier, err := ldk.GetVssNodeIdentifier(svc.keys)
		if err != nil {
			logger.Logger.WithError(err).Error("Failed to get VSS node identifier")
			return "", err
		}
		vssToken, err = svc.albyOAuthSvc.GetVssAuthToken(ctx, vssNodeIdentifier)
		if err != nil {
			logger.Logger.WithError(err).Error("Failed to fetch VSS JWT token")

			existingVssToken, _ := svc.cfg.Get("VssToken", "")
			if existingVssToken != "" {
				logger.Logger.Warn("Using stored VSS JWT token")
				return existingVssToken, nil
			}

			return "", err
		}
		err = svc.cfg.SetUpdate("VssToken", vssToken, "")
		if err != nil {
			logger.Logger.WithError(err).Error("Failed to save VSS JWT token to user config")
		}
	}
	return vssToken, nil
}

// launchGreenlight provisions (register/recover from mnemonic if needed), starts the
// local signer, then connects the gRPC LNClient.
func (svc *service) launchGreenlight(ctx context.Context, encryptionKey string) (lnclient.LNClient, error) {
	env := svc.cfg.GetEnv()
	network := svc.cfg.GetNetwork()
	if network == "" {
		network = "signet"
	}
	// Map the hub network label to glcli's -n value. Unknown labels are
	// refused rather than silently mapped to another network.
	glNet, err := greenlightNetwork(network)
	if err != nil {
		return nil, err
	}

	// Product path (mnemonic set): signer lives at $WORK_DIR/greenlight.
	// Do not honour GREENLIGHT_SIGNER_DATA_DIR / persisted overrides here —
	// those sent the hub looking for hsm_secret in the wrong place and it
	// fell through to "external signer" with no local keys.
	workdir := path.Join(env.Workdir, "greenlight")
	mnemonic, _ := svc.cfg.Get("Mnemonic", encryptionKey)
	product := mnemonic != ""

	signerDir := workdir
	if !product {
		if d, _ := svc.cfg.Get("GreenlightSignerDataDir", encryptionKey); d != "" {
			signerDir = d
		} else if env.GreenlightSignerDataDir != "" {
			signerDir = env.GreenlightSignerDataDir
		}
	}
	// Ownership is explicit: only the product path (Hub wrote the seed) or a
	// non-product path that actually starts a local signer may shred it.
	// A pending cleanup from an earlier failure is never discarded.
	if svc.glCleanupDir != "" && svc.glCleanupDir != signerDir {
		return nil, fmt.Errorf("previous greenlight seed cleanup is incomplete for %s; stop the hub to retry", svc.glCleanupDir)
	}
	svc.glSignerDir = ""
	if product {
		svc.glSignerDir = signerDir
	}

	credsPath, _ := svc.cfg.Get("GreenlightCredsPath", encryptionKey)
	nodeURI, _ := svc.cfg.Get("GreenlightNodeURI", encryptionKey)
	serverName, _ := svc.cfg.Get("GreenlightServerName", encryptionKey)
	if serverName == "" {
		serverName = env.GreenlightServerName
	}
	if !product {
		if credsPath == "" {
			credsPath = env.GreenlightCredsPath
		}
		if nodeURI == "" {
			nodeURI = env.GreenlightNodeURI
		}
	}

	if product {
		if err := requireProductGlcliPin(product, env.GreenlightGlcliSHA256); err != nil {
			return nil, err
		}
		svc.startupState = "Provisioning Greenlight"
		nobodyCrt, _ := svc.cfg.Get("GreenlightNobodyCrt", encryptionKey)
		nobodyKey, _ := svc.cfg.Get("GreenlightNobodyKey", encryptionKey)
		if nobodyCrt == "" {
			nobodyCrt = env.GreenlightNobodyCrt
		}
		if nobodyKey == "" {
			nobodyKey = env.GreenlightNobodyKey
		}
		if nobodyCrt == "" {
			nobodyCrt = os.Getenv("GL_NOBODY_CRT")
		}
		if nobodyKey == "" {
			nobodyKey = os.Getenv("GL_NOBODY_KEY")
		}

		// Uploaded certs are stored as encrypted PEM values; env certs are paths.
		var certCleanup func()
		if strings.Contains(nobodyCrt, "-----BEGIN CERTIFICATE-----") &&
			strings.Contains(nobodyKey, "PRIVATE KEY") {
			var err error
			nobodyCrt, nobodyKey, certCleanup, err = greenlight.MaterializeDeveloperCert(workdir, nobodyCrt, nobodyKey)
			if err != nil {
				return nil, fmt.Errorf("materialize greenlight developer cert: %w", err)
			}
		}
		dir, uri, err := greenlight.EnsureProvisioned(ctx, greenlight.ProvisionOptions{
			DataDir:        signerDir,
			Network:        glNet,
			GlcliPath:      env.GreenlightGlcliPath,
			NobodyCrt:      nobodyCrt,
			NobodyKey:      nobodyKey,
			Mnemonic:       mnemonic,
			ExpectedSHA256: env.GreenlightGlcliSHA256,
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
		_ = svc.cfg.SetUpdate("GreenlightCredsPath", credsPath, "")
		_ = svc.cfg.SetUpdate("GreenlightNodeURI", nodeURI, "")
		_ = svc.cfg.SetUpdate("GreenlightSignerDataDir", signerDir, "")

		svc.startupState = "Starting Greenlight signer"
		if svc.glSigner == nil {
			svc.glSigner = NewGreenlightSignerService()
		}
		if err := svc.glSigner.Start(ctx, signerDir, glNet, env.GreenlightGlcliPath, env.GreenlightGlcliSHA256, svc.eventPublisher); err != nil {
			return nil, fmt.Errorf("start greenlight signer: %w", err)
		}
		if !waitForSignerRunning(svc.glSigner, 15*time.Second) {
			errMsg := svc.glSigner.LastError()
			if errMsg == "" {
				errMsg = "signer process not running"
			}
			return nil, fmt.Errorf("start greenlight signer: %s", errMsg)
		}
		svc.glSignerLaunchDir = signerDir
	} else {
		if credsPath == "" || nodeURI == "" {
			return nil, fmt.Errorf("greenlight requires mnemonic (setup) or GREENLIGHT_CREDS_PATH + GREENLIGHT_NODE_URI")
		}
		// Harness / operator PEMs: spawn a local signer only if this box
		// already holds hsm_secret. Otherwise the in-process VLS owns keys.
		hsmPath := path.Join(signerDir, "hsm_secret")
		if _, err := os.Stat(hsmPath); err == nil {
			svc.startupState = "Starting Greenlight signer"
			if svc.glSigner == nil {
				svc.glSigner = NewGreenlightSignerService()
			}
			if err := svc.glSigner.Start(ctx, signerDir, glNet, env.GreenlightGlcliPath, env.GreenlightGlcliSHA256, svc.eventPublisher); err != nil {
				return nil, fmt.Errorf("start greenlight signer: %w", err)
			}
			if !waitForSignerRunning(svc.glSigner, 15*time.Second) {
				errMsg := svc.glSigner.LastError()
				if errMsg == "" {
					errMsg = "signer process not running"
				}
				return nil, fmt.Errorf("start greenlight signer: %s", errMsg)
			}
			svc.glSignerLaunchDir = signerDir
		} else {
			logger.Logger.Info("No hsm_secret in greenlight workdir; assuming external signer (e.g. gl-testing)")
		}
	}

	// DEV ONLY (regtest + explicit local scheduler): gl-testserver nodes
	// listen on random localhost ports, so ask the scheduler each start.
	if glNet == "regtest" && os.Getenv("GL_SCHEDULER_GRPC_URI") != "" {
		uri, err := greenlight.ScheduleNodeURIForRegtest(signerDir, glNet, env.GreenlightGlcliPath, env.GreenlightGlcliSHA256)
		if err != nil {
			return nil, fmt.Errorf("regtest schedule: %w", err)
		}
		logger.Logger.WithField("node_uri", uri).Warn("greenlight DEV regtest override: using scheduler-provided node URI")
		nodeURI = uri
		serverName = ""
	}

	svc.startupState = "Connecting to Greenlight"
	cfg := greenlight.Config{
		CredsPath:     credsPath,
		NodeURI:       nodeURI,
		ServerName:    serverName,
		Network:       glNet,
		SignerDataDir: signerDir,

		RefuseJitAfterLspViolation: env.GreenlightRefuseJitAfterLspViolation,
	}
	cfg.JitMaxFeePercent = env.GreenlightJitMaxFeePercent
	cfg.Lsps2LspNodeId = env.GreenlightLsps2LspNodeId
	cfg.AutoCloseStuckLockin = env.GreenlightAutoCloseStuckLockin
	if env.GreenlightJitMaxFeeSat > 0 {
		cfg.JitMaxFeeMsat = env.GreenlightJitMaxFeeSat * 1000
	}
	// Explicit, operator-verified JIT bounds. The hosted node does not expose
	// a fee menu, so these are the only trustworthy source for the UI.
	if env.GreenlightJitMinPaymentSizeSat > 0 {
		cfg.JitMinPaymentSizeMsat = env.GreenlightJitMinPaymentSizeSat * 1000
	}
	if env.GreenlightJitMaxPaymentSizeSat > 0 {
		cfg.JitMaxPaymentSizeMsat = env.GreenlightJitMaxPaymentSizeSat * 1000
	}
	if svc.glSigner != nil {
		// Capture the signer instance: stop clears ownership, not the
		// object status readers may still hold.
		cfg.SignerStatusProvider = signerStatusProvider(svc.glSigner)
	}
	return greenlight.NewGreenlightService(ctx, svc.eventPublisher, workdir, cfg)
}

func signerStatusProvider(s *GreenlightSignerService) func() greenlight.SignerStatus {
	return func() greenlight.SignerStatus {
		return s.Status()
	}
}

// claimRunningSignerOwnership marks a non-product seed for shred only after
// the whole start succeeds. A failed start must leave an operator seed in place.
func (svc *service) claimRunningSignerOwnership() {
	if svc.glSignerLaunchDir == "" {
		return
	}
	if svc.glSignerDir == "" {
		svc.glSignerDir = svc.glSignerLaunchDir
	}
	svc.glSignerLaunchDir = ""
}

// beginGreenlightLaunch drops any per-launch signer state from a previous
// attempt. The process-lifetime glSigner object is not proof that this launch
// started a local signer.
func (svc *service) beginGreenlightLaunch() {
	svc.glSignerLaunchDir = ""
}

// requireProductGlcliPin refuses to run the product Greenlight flow with an
// unverified glcli binary. Harness builds may opt out explicitly.
func requireProductGlcliPin(product bool, pin string) error {
	if product && strings.TrimSpace(pin) == "" {
		return fmt.Errorf("greenlight: GREENLIGHT_GLCLI_SHA256 is required for product mode")
	}
	return nil
}

// greenlightNetwork maps the hub network label to the value glcli -n
// expects. An unknown label is an error: silently falling back to another
// network would register or sign against the wrong chain.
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
