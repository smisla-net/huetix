package cmd

import (
	"context"
	"crypto/tls"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/publicreleases"
	"github.com/smisla-net/huetix/backend/gateway/telegrambot"
	"github.com/smisla-net/huetix/backend/runtimecfg"
	"github.com/smisla-net/huetix/static"
	"github.com/urfave/cli/v3"
)

const gatewayMode = gateway.Mode

func gatewayRPCFromEnv() (gateway.RPCConfig, error) {
	return gateway.ReadRPCConfigWithHistory(os.Getenv("HUETIX_M0_BSC_RPC_URL"), os.Getenv("HUETIX_M0_BSC_RPC_URL_FILE"),
		os.Getenv("HUETIX_M0_BSC_RPC_RESERVE_URL_FILE"), os.Getenv("HUETIX_M0_BSC_RPC_HISTORY_MAX_AGE"),
		os.Getenv("HUETIX_M0_BSC_RPC_RESERVE_HISTORY_MAX_AGE"))
}

func runGateway(parent context.Context, c *cli.Command) error {
	if c.Args().Len() != 0 {
		return errors.New("Huetix uses PostgreSQL and takes no positional arguments")
	}
	ctx, cancel := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer cancel()
	readRPC, tonConfig := gatewayRPCFromEnv, os.Getenv
	firstInstallation := installSelected()
	serveUSDT := firstInstallation && c.IsSet(limitedUSDTFlag) && c.String(limitedUSDTFlag) == "serve"
	serveWorkspaceNetworks := c.Bool(configuredNetworksFlag)
	usdtBuyerUI := serveUSDT && os.Getenv(buyerCheckoutEnv) == "1"
	if firstInstallation {
		if err := validateInstallationInputs(c.String("postgres"), runtimecfg.BuildID(), false, usdtBuyerUI); err != nil {
			return err
		}
		if serveUSDT {
			readRPC, tonConfig = limitedUSDTRPC, limitedUSDTConfig
		}
	}
	selectedFixedFiatProfile := os.Getenv(gatewayFixedFiatRuntimeProfileEnv)
	db, err := openGatewayServingDatabase(ctx, c.String("postgres"), selectedFixedFiatProfile, serveWorkspaceNetworks)
	if err != nil {
		return err
	}
	defer db.Close()
	usdc, err := gateway.ParseUSDCRuntime(os.Getenv("HUETIX_M0_USDC_SCHEMA"), os.Getenv("HUETIX_M0_USDC_ISSUANCE"), os.Getenv("HUETIX_M0_USDC_SOURCE_FILE"))
	if err != nil {
		return err
	}
	bnb, err := gateway.ParseBNBRuntime(usdc.Schema, os.Getenv("HUETIX_M0_BNB_SCHEMA"), os.Getenv("HUETIX_M0_BNB_ISSUANCE"),
		os.Getenv("HUETIX_M0_BNB_SOURCE_FILE"), os.Getenv("HUETIX_M0_BNB_PILOT_FILE"))
	if err != nil {
		return err
	}
	ethSchema := gatewayEthereumSchemaFromEnv()
	profile, err := gatewayStartProfileFromEnv(ethSchema, usdc.Schema, bnb.Schema, selectedFixedFiatProfile)
	if err != nil {
		return gatewayStartupRefusal{phase: "profile_invalid", safe: errGatewayFixedFiatStartSelection}
	}
	if serveWorkspaceNetworks {
		profile.pin.RequireUTXOHook = true
	}
	fixedFiat, err := profile.checkRuntime(ctx, db)
	if err != nil || firstInstallation && (profile.releaseSchema() != 22 || fixedFiat.State().WriterCapability != serveWorkspaceNetworks) {
		// Do not pass the underlying role/ledger/catalog SQL error to the
		// CLI or the process log. The exact existing check still decides.
		return gatewayStartupRefusal{phase: "schema_or_role_unverified"}
	}
	if c.String(limitedUSDTFlag) == "check" {
		db.SetMaxOpenConns(1)
		return checkLimitedUSDTActivation(ctx, db, os.Getenv("HUETIX_M0_OWNER_USERNAME"), os.Stdout)
	}
	networks, err := gateway.ProxyNetworks(os.Getenv("HUETIX_M0_PROXY_CIDRS"))
	if err != nil {
		return err
	}
	cert, key := os.Getenv("HUETIX_M0_TLS_CERT_FILE"), os.Getenv("HUETIX_M0_TLS_KEY_FILE")
	if (cert == "") != (key == "") || (cert == "" && len(networks) == 0) {
		return errors.New("configure the HTTPS certificate and key or trusted TLS proxy network")
	}
	assets, err := static.OwnerAssets()
	if err != nil {
		return err
	}
	var workspaceSources configuredNetworkSources
	var rpc gateway.RPCConfig
	if serveWorkspaceNetworks {
		workspaceSources = loadConfiguredNetworkSources(configuredNetworkDirectory, configuredNetworkUID, func(message string) { log.Print(message) })
		// Workspace owns a single hot-swappable source for all BSC readers.
	} else {
		var rpcErr error
		rpc, rpcErr = readRPC()
		if rpcErr != nil {
			log.Print(rpcErr)
		}
	}
	rpc, usdc, guardErr := gateway.GuardBSCUSDTReserveForUSDC(rpc, usdc)
	if guardErr != nil {
		log.Print(guardErr)
	}
	var workers *gateway.Workers
	if fixedFiat.State().Profile == gateway.FixedFiatRuntimeManualCommon {
		workers, err = gateway.NewWorkersWithFixedFiatManualCommon(ctx, db, rpc, fixedFiat)
	} else if profile.selectedFixedFiat() {
		workers, err = gateway.NewWorkersWithFixedFiatReadDrain(ctx, db, rpc)
	} else {
		workers, err = gateway.NewWorkersWithRPCConfig(db, rpc)
	}
	if err != nil {
		return err
	}
	ownerName := os.Getenv("HUETIX_M0_OWNER_USERNAME")
	telegram, telegramSettingsState := configureGatewayTelegram(ctx, db, ownerName)
	cfg := gateway.HTTPConfig{DemoOrigin: os.Getenv("HUETIX_DEMO_ORIGIN"), OwnerOrigin: os.Getenv("HUETIX_M0_OWNER_ORIGIN"),
		CheckoutOrigin: os.Getenv("HUETIX_M0_CHECKOUT_ORIGIN"), Username: ownerName,
		PasswordHash: os.Getenv("HUETIX_M0_OWNER_PASSWORD_HASH"), ProxyNetworks: networks, OwnerAssets: assets}
	if os.Getenv("HUETIX_RELEASE_CHECK") != "off" {
		cfg.PublicReleases = publicreleases.New()
	}
	// Keep the direct-checkout disclosure on existing demo invoices even
	// after the operator removes the guest entrypoint.
	if serveWorkspaceNetworks {
		probe, done := context.WithTimeout(ctx, 4*time.Second)
		var installed bool
		err = db.QueryRowContext(probe, `SELECT to_regclass('huetix_coss.demo_policy') IS NOT NULL`).Scan(&installed)
		if err == nil && installed && cfg.DemoOrigin == "" {
			err = db.QueryRowContext(probe, `SELECT EXISTS(SELECT FROM huetix_coss.demo_policy)`).Scan(&cfg.PreviousDemo)
		}
		done()
		if err != nil || (!installed && cfg.DemoOrigin != "") {
			return gatewayStartupRefusal{phase: "demo_policy_unverified"}
		}
	}
	if serveWorkspaceNetworks {
		if err := workspaceSources.configure(ctx, workers, ethSchema, !cfg.InvoiceOnlyCheckout()); err != nil {
			return err
		}
	} else {
		configureGatewayEnvNetworks(ctx, workers, rpc, usdc, bnb, ethSchema, serveUSDT, tonConfig)
	}
	// Presentation only, after the pinned Installed runtime and role checks.
	// The live worker predicates still decide eligibility for each order.
	if usdtBuyerUI || serveWorkspaceNetworks {
		checkoutAssets, checkoutErr := static.BuyerAssets()
		if checkoutErr != nil {
			return gatewayStartupRefusal{phase: "buyer_workspace_assets_unverified"}
		}
		cfg.BuyerUIAssets = checkoutAssets
		cfg.BuyerUIGRAM = serveWorkspaceNetworks
	}
	if profile.pin.RequireUTXOHook {
		if serveWorkspaceNetworks {
			cfg.Bitcoin, cfg.Litecoin, err = configuredWorkspaceRails(ctx, db, workers)
		} else {
			cfg.Bitcoin, cfg.Litecoin, err = configuredRails(ctx, db)
		}
		if err != nil {
			return gatewayStartupRefusal{phase: "schema_or_role_unverified"}
		}
	}
	cfg.TelegramSettingsState = telegramSettingsState
	configureLitecoinLab(ctx, db, fixedFiat, &cfg, c.String("listen"))
	cfg, editErr := selectGatewayTelegramProjectAccessWrite(ctx,
		os.Getenv(gatewayTelegramProjectAccessReadEnv), os.Getenv(gatewayTelegramProjectAccessWriteEnv), fixedFiat.State(), cfg, fixedFiat.BindTelegramProjectAccessWrite)
	if editErr != nil {
		log.Print(editErr)
	}
	cfg, accessErr := selectGatewayTelegramProjectAccessRead(ctx,
		os.Getenv(gatewayTelegramProjectAccessReadEnv), fixedFiat.State(), cfg, fixedFiat.BindTelegramProjectAccessRead)
	if accessErr != nil {
		log.Print(accessErr)
	}
	// Use only the migration vector admitted by checkRuntime above.
	// No release configuration can select a schema or enable a payment method.
	schema := profile.releaseSchema()
	cfg.UpdateStatus = owner.CommissionedUpdateStatus(os.Getenv("HUETIX_M0_RELEASE_IDENTITY"), runtimecfg.BuildID(), schema)
	cfg.CheckoutAudienceDir = os.Getenv("HUETIX_M0_CHECKOUT_AUDIENCE_DIR")
	if telegram != nil {
		cfg.Telegram = telegram.API
	}
	payments := workers.Payments()
	if fixedFiat.State().Profile == gateway.FixedFiatRuntimeManualCommon {
		issue := os.Getenv(gatewayManualCommonIssuanceEnv)
		// Both explicit process selection and the installed protected
		// capabilities are required. Bad optional input does not block drain.
		allowCommonWrite := (serveWorkspaceNetworks || issue == "1") &&
			(os.Getenv(gatewayManualRUBIssuanceEnv) == "" || os.Getenv(gatewayManualRUBIssuanceEnv) == "0") &&
			os.Getenv(gatewayManualRUBPolicyFileEnv) == ""
		payments, err = fixedFiat.BindCommon(db, cfg.CheckoutOrigin, payments, allowCommonWrite)
		if err != nil {
			return err
		}
		withPolicy, policyErr := fixedFiat.SelectCommonOwnerPolicyRead(ctx, payments, os.Getenv(gatewayManualCommonOwnerPolicyEnv))
		if policyErr != nil {
			log.Print("optional manual fiat owner policy read unavailable")
		} else {
			payments = withPolicy
		}
	} else if profile.selectedFixedFiat() {
		manual, optionalErr := gatewayManualRUBPolicyFromEnv(ctx, db, fixedFiat.State())
		if optionalErr != nil {
			// Do not log policy bytes/names or block the old product
			// because a new optional issuance request is inadmissible.
			log.Print(errGatewayManualRUBPolicy)
		}
		payments, err = fixedFiat.Bind(db, cfg.CheckoutOrigin, payments, manual)
		if err != nil {
			return err
		}
	}
	cfg, supportInstallation, supportErr := gateway.ConfigureCheckoutSupportProcess(ctx, db, cfg, os.Getenv)
	if supportErr != nil {
		// The requested profile is refused, not known support-off. Keep the
		// compatible buyer presentation while preserving the existing safe refusal.
		cfg.BuyerUIAssets = nil
		log.Print("optional checkout support unavailable")
	} else if ordinaryBuyerUISupportRequested(firstInstallation, os.Getenv(ordinaryBuyerUISupportEnv),
		schema, fixedFiat.State().Profile, fixedFiat.State().WriterCapability,
		supportInstallation != nil && cfg.CheckoutSupport != nil) {
		// Presentation only. The gateway still independently validates the
		// composed support profile and hash-sealed buyer assets/dialect,
		// using the compatibility page when the embedded bundle is missing or mismatched.
		if checkoutAssets, checkoutErr := static.BuyerAssets(); checkoutErr == nil {
			cfg.BuyerUIAssets = checkoutAssets
		}
	}
	defer supportInstallation.Close()
	if telegram != nil && supportInstallation != nil {
		if telegram.EnableSupport(ctx, supportInstallation.NotificationStore(db)) != nil {
			log.Print("optional web support notifications unavailable")
		}
	}
	if os.Getenv("HUETIX_M0_TELEGRAM_RECEIVER") == "1" {
		var bot *telegrambot.Runtime
		if editErr == nil && os.Getenv(gatewayTelegramProjectAccessWriteEnv) == "1" {
			boot, stop := context.WithTimeout(ctx, 3*time.Second)
			bot, _ = telegrambot.Open(boot, db, cfg.Username, cfg.OwnerOrigin, os.Getenv("HUETIX_M0_TELEGRAM_RECEIVER_KEY_FILE"))
			stop()
		}
		if bot == nil {
			log.Print("optional Telegram command receiver unavailable")
		} else {
			cfg.TelegramBot = bot
		}
	}
	handler, err := gateway.NewHTTP(db, cfg, payments)
	if err != nil {
		return err
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", c.String("listen"))
	if err != nil {
		return err
	}
	defer listener.Close()
	if serveWorkspaceNetworks {
		audienceDone := make(chan struct{})
		go func() {
			defer close(audienceDone)
			owner.RunWorkspaceAudience(ctx, db)
		}()
		defer func() {
			cancel()
			<-audienceDone
		}()
	}
	if cfg.Bitcoin != nil || cfg.Litecoin != nil {
		stop := startUTXO(ctx, db, cfg.Bitcoin, cfg.Litecoin)
		defer stop()
	}
	if bot := cfg.TelegramBot; bot != nil {
		stopped := make(chan struct{})
		go func() { defer close(stopped); bot.Run(ctx) }()
		defer func() { cancel(); <-stopped }()
	}
	if telegram != nil {
		telegramDone := make(chan struct{})
		go func() {
			defer close(telegramDone)
			telegram.Run(ctx, func() { log.Print("optional project Telegram worker unavailable") })
		}()
		defer func() {
			cancel()
			<-telegramDone
		}()
	}
	if feed := cfg.PublicReleases; feed != nil {
		stopped := make(chan struct{})
		go func() { defer close(stopped); feed.Run(ctx) }()
		defer func() { cancel(); <-stopped }()
	}
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		workers.Run(ctx)
	}()
	defer func() {
		cancel()
		<-workerDone
	}()
	// An invalid optional diagnostic must never use the shared startup logger.
	// The parser returns no window and the sink then does no I/O.
	window, _ := gateway.ParseBSCProjectWindow(os.Getenv("HUETIX_M0_BSC_PROJECT_WINDOW"), time.Now())
	if sink := gateway.OpenBSCProjectWindowSink(window); sink != nil {
		windowDone := make(chan struct{})
		go func() {
			defer close(windowDone)
			defer sink.Close()
			workers.RunBSCProjectWindow(ctx, window, sink)
		}()
		defer func() {
			cancel()
			<-windowDone
		}()
	}
	// Optional private FIFO capture; no I/O or goroutine with an unset flag.
	if catchUpDir := os.Getenv("HUETIX_M0_BSC_CATCHUP_DIAGNOSTIC_DIR"); catchUpDir != "" {
		catchUpDone := make(chan struct{})
		go func() {
			defer close(catchUpDone)
			workers.RunBSCCatchUpOperator(ctx, catchUpDir)
		}()
		defer func() {
			cancel()
			<-catchUpDone
		}()
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second,
		WriteTimeout: 35 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32768,
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
	done := make(chan error, 1)
	go func() {
		if cert != "" {
			done <- server.ServeTLS(listener, cert, key)
		} else {
			done <- server.Serve(listener)
		}
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		drain, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		return server.Shutdown(drain)
	}
}

func configureGatewayEnvNetworks(ctx context.Context, workers *gateway.Workers, rpc gateway.RPCConfig,
	usdc gateway.USDCRuntimeConfig, bnb gateway.BNBRuntimeConfig, ethSchema gatewayEthereumSchema,
	serveUSDT bool, tonConfig func(string) string,
) {
	usdc.ReceiverFile = os.Getenv("HUETIX_M0_USDC_RECEIVERS_FILE")
	usdc.Preview = os.Getenv("HUETIX_M0_USDC_PREVIEW") == "1"
	usdc.AttemptSample = os.Getenv("HUETIX_M0_USDC_REQUEST_SAMPLE") == "1"
	usdc.PreviewDebt = ethSchema.usdcPreviewDebt
	usdc.Recovery = gateway.USDCRecoveryProfile{
		ReserveFile:    os.Getenv("HUETIX_M0_USDC_RESERVE_SOURCE_FILE"),
		PrimaryHistory: os.Getenv("HUETIX_M0_USDC_PRIMARY_HISTORY_MAX_AGE"),
		ReserveHistory: os.Getenv("HUETIX_M0_USDC_RESERVE_HISTORY_MAX_AGE"),
		USDT:           rpc,
	}
	if err := workers.ConfigureUSDC(usdc); err != nil {
		log.Print("optional BSC USDC source unavailable")
	}
	bnb.BuyerPreview = os.Getenv("HUETIX_M0_BNB_BUYER_PREVIEW") == "1"
	bnb.ReserveSourceFile = os.Getenv("HUETIX_M0_BNB_RESERVE_SOURCE_FILE")
	bnb.ReserveRPS = os.Getenv("HUETIX_M0_BNB_RESERVE_RPS")
	bnb.ParallelCatchup = os.Getenv("HUETIX_M0_BNB_PARALLEL_CATCHUP") == "1"
	bnb.CatchupRPS = os.Getenv("HUETIX_M0_BNB_CATCHUP_RPS")
	if err := workers.ConfigureBNB(bnb); err != nil {
		log.Print("optional native BNB configuration unavailable")
	}
	if serveUSDT && !installedSourceFile(installedTONFile) {
		workers.NoteTONSourceConfigurationRefused()
		log.Print("optional TON source configuration refused")
	} else {
		configureGatewayTON(workers, tonConfig, func(message string) { log.Print(message) })
	}
	if err := workers.ConfigureEthereum(gateway.EthereumRuntimeConfig{
		Schema: ethSchema.tokens, USDC: ethSchema.usdc, Native: ethSchema.native, DelegatedSchema: ethSchema.delegated,
		USDTIssuance: os.Getenv("HUETIX_M0_ETH_USDT_ISSUANCE") == "1", USDCIssuance: os.Getenv("HUETIX_M0_ETH_USDC_ISSUANCE") == "1",
		NativeIssuance: os.Getenv("HUETIX_M0_ETH_NATIVE_ISSUANCE") == "1", SourceFile: os.Getenv("HUETIX_M0_ETH_SOURCE_FILE"),
		NativeBuyerPreview: os.Getenv("HUETIX_M0_ETH_NATIVE_BUYER_PREVIEW") == "1", TokenBuyerPreview: os.Getenv("HUETIX_M0_ETH_TOKEN_BUYER_PREVIEW") == "1",
	}); err != nil {
		log.Print("optional Ethereum source unavailable")
	}
	configureGatewayDelegated(ethSchema.delegated, os.Getenv, workers.ConfigureEthereumDelegated, func(message string) { log.Print(message) })
	if err := workers.ConfigureTRONContext(ctx, gateway.TRONRuntimeConfig{
		Schema:             ethSchema.tron,
		USDTIssuance:       os.Getenv("HUETIX_M0_TRON_USDT_ISSUANCE") == "1",
		TRXIssuance:        os.Getenv("HUETIX_M0_TRON_TRX_ISSUANCE") == "1",
		BuyerPreview:       os.Getenv("HUETIX_M0_TRON_BUYER_PREVIEW") == "1",
		RequestSample:      os.Getenv("HUETIX_M0_TRON_REQUEST_SAMPLE") == "1",
		APIKeyFile:         os.Getenv("HUETIX_M0_TRONGRID_API_KEY_FILE"),
		ForwardPollSeconds: os.Getenv("HUETIX_M0_TRON_FORWARD_POLL_SECONDS"),
	}); err != nil {
		log.Print("optional TRON source unavailable")
	}
}
