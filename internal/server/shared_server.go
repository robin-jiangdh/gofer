package server

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/handler"
	"github.com/cristianadrielbraun/gofer/internal/httpguard"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestops"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestpreview"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/notifications"
	"github.com/cristianadrielbraun/gofer/internal/runtimeguard"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/store"
	"github.com/cristianadrielbraun/gofer/internal/views"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"

	webpush "github.com/SherClockHolmes/webpush-go"
)

// ConfiguredDatabasePath is GOFER_DB_PATH, or the default data/gofer.db.
func ConfiguredDatabasePath() string {
	if dbPath := os.Getenv("GOFER_DB_PATH"); dbPath != "" {
		return dbPath
	}
	return "data/gofer.db"
}

// RunShared runs the configured single account on the single shared database
// until rootCtx is canceled, then drains requests and closes storage.
func RunShared(rootCtx context.Context) error {
	log.Printf("boot: loading configuration")

	shutdownTimeout, err := configuredShutdownTimeout()
	if err != nil {
		log.Fatalf("invalid shutdown configuration: %v", err)
	}
	httpConfig, err := httpguard.LoadConfig()
	if err != nil {
		log.Fatalf("invalid HTTP configuration: %v", err)
	}
	// Startup forces open mode; see docs/single-account.md#retained-but-unreachable-code.
	authConfig := &auth.Config{Mode: auth.ModeOpen}
	authConfig.SecureCookies = httpConfig.SecureCookies()
	if err := httpConfig.ValidateExposure(authConfig.Enabled); err != nil {
		log.Fatalf("unsafe HTTP configuration: %v", err)
	}
	if httpConfig.WarnInsecureLAN(authConfig.Enabled) {
		log.Printf("WARNING: GOFER_ALLOW_INSECURE_LAN is enabled; sign-in cookies for %s travel unencrypted on the local network", httpConfig.BaseURL)
	}
	if httpConfig.WarnUnauthenticatedRemote(authConfig.Enabled) {
		log.Printf("WARNING: unauthenticated remote access is explicitly enabled; anyone who can reach %s can control Gofer", httpConfig.BaseURL)
	}

	if httpConfig.WarnOutlookWebhooksBehindAllowlist() {
		log.Printf("WARNING: GOFER_ALLOWED_CIDRS applies to %s, so Outlook notifications only arrive if it lists Microsoft's servers; set GOFER_OUTLOOK_WEBHOOKS_SKIP_ALLOWED_CIDRS=true to let them through", httpguard.OutlookWebhookPath)
	}

	if _, err := handler.AvatarProvidersFromEnv(); err != nil {
		log.Fatalf("invalid avatar configuration: %v", err)
	}
	diagnostics, err := loadDiagnosticsConfig()
	if err != nil {
		log.Fatalf("invalid diagnostics configuration: %v", err)
	}
	stopDiagnostics, err := startDiagnostics(diagnostics)
	if err != nil {
		log.Fatalf("failed to start diagnostics: %v", err)
	}
	defer stopDiagnostics()

	dbPath := ConfiguredDatabasePath()
	log.Printf("boot: database path resolved to %s", dbPath)

	dataDir := filepath.Dir(dbPath)
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		log.Fatalf("failed to create database directory: %v", err)
	}
	runtimeLock, err := runtimeguard.Acquire(dbPath)
	if err != nil {
		log.Fatalf("failed to acquire exclusive database lock: %v", err)
	}
	defer runtimeLock.Close()
	log.Printf("boot: exclusive database lock acquired")
	if err := storage.VerifySharedStorageRuntime(context.Background(), dbPath); err != nil {
		log.Fatalf("incompatible storage layout: %v", err)
	}

	db, err := storage.New(dbPath)
	if err != nil {
		log.Fatalf("failed to open database: %v", err)
	}
	defer db.Close()
	log.Printf("boot: database opened")

	configPath := "gofer.json"
	if configured := os.Getenv("GOFER_CONFIG"); configured != "" {
		configPath = configured
	}
	singleAccount, err := config.LoadSingleAccount(configPath)
	if err != nil {
		return err
	}
	var processKey [32]byte
	if _, err := rand.Read(processKey[:]); err != nil {
		return fmt.Errorf("generate process-local service key: %w", err)
	}

	accountStore, err := config.NewAccountStore(db, processKey[:])
	if err != nil {
		log.Fatalf("failed to create account store: %v", err)
	}
	log.Printf("boot: account store initialized")

	blobStore := store.NewBlobStore(filepath.Join(dataDir, "accounts"))
	log.Printf("boot: blob store initialized")

	authManager := auth.NewManager(authConfig, db)
	mailCredentials := mailauth.New(&mailauth.Config{}, db, processKey[:])
	mailCredentials.SetAccountProxyResolver(accountStore.AccountProxy)
	if err := authManager.EnsureDefaultUser(); err != nil {
		return fmt.Errorf("ensure local reader profile: %w", err)
	}
	accountID, err := config.ProvisionSingleAccount(context.Background(), db, singleAccount)
	if err != nil {
		return err
	}
	if err := config.ClearPersistedMailboxCredentials(context.Background(), db); err != nil {
		return err
	}
	accountStore.SetRuntimeCredential(accountID, singleAccount.Password)

	ctx, cancel := context.WithCancel(rootCtx)
	defer cancel()

	syncer := mail.NewSyncOrchestrator(db, accountStore, blobStore, mailCredentials)
	// The configured runtime only provisions IMAP; Outlook webhooks are unused.
	log.Printf("boot: sync orchestrator initialized")
	vapidPublicKey, vapidPrivateKey := loadOrGenerateVAPIDKeys(filepath.Join(dataDir, "vapid_private.key"), filepath.Join(dataDir, "vapid_public.key"))
	vapidSubject := os.Getenv("GOFER_VAPID_SUBJECT")
	if vapidSubject == "" {
		vapidSubject = "mailto:gofer@gofer.email"
	}
	log.Printf("boot: web push VAPID keys loaded")
	notificationService := notifications.New(db, syncer.Events(), vapidPublicKey, vapidPrivateKey, vapidSubject)
	notificationService.Start(ctx)
	log.Printf("boot: notification worker started")

	ingestHTTP, stopIngest := startSharedIngest(ctx, db, accountStore, accountID, syncer.Events())
	defer stopIngest()
	ingestHandler := ingestHTTP.Handler()
	mux := http.NewServeMux()
	h := handler.New(db, accountStore, syncer, blobStore, authManager, vapidPublicKey, mailCredentials)
	syncer.OnOutlookServiceChange(h.OutlookServiceChanged)
	syncer.OnJMAPContactsChange(h.JMAPContactsChanged)
	h.SetTestPushSender(notificationService.SendTestPush)

	go func() {
		log.Printf("boot: background threading worker started")
		db.SetThreadingState(storage.ThreadingState{InProgress: true})
		if err := db.EnsureThreading(ctx); err != nil {
			log.Printf("boot: background threading worker failed: %v", err)
			db.SetThreadingState(storage.ThreadingState{InProgress: false})
		} else {
			log.Printf("boot: background threading worker finished")
		}
		// The search index no longer counts inline images as attachments;
		// older entries are corrected once.
		if err := db.EnsureSearchAttachmentNames(ctx); err != nil {
			log.Printf("boot: %v", err)
		}

		log.Printf("boot: sync orchestrator startup launched")
		syncer.Start(ctx)
	}()

	h.StartAvatarBackfill(ctx)
	h.StartContactSync(ctx)
	h.StartCalendarSync(ctx)
	h.StartOutgoingSendWorker(ctx)
	h.StartMessageMutationWorker(ctx)
	h.StartMailRetentionWorker(ctx)
	h.StartAuthenticationEventRetentionWorker(ctx)
	h.StartMailExports(ctx)
	h.StartMailImports(ctx)
	h.StartMailTransfers(ctx)
	h.RegisterRoutes(mux)
	registerIngestOperations(mux, ingestHandler)
	previewService := sharedPreview(db, accountStore, accountID)
	ingestpreview.Register(mux, previewService)
	stopEMLPreview := registerSharedEMLPreview(ctx, mux)
	defer stopEMLPreview()
	if httpConfig.OutlookWebhooks {
		mux.Handle("POST "+httpguard.OutlookWebhookPath, mail.OutlookWebhookHandler(syncer))
	}
	log.Printf("boot: HTTP routes registered")
	h.StartAccountDeletionCleanup(ctx)

	compress := handler.CompressResponses
	var handler http.Handler = h.LocaleMiddleware(views.WithListViewCookie(emlPreviewPathGuard(mux)))
	handler = singleAccountSurface(handler)
	handler = authManager.Middleware(handler)
	handler = compress(handler)
	handler = httpConfig.Middleware(handler)
	handler = httpConfig.ClientNetworkMiddleware(authConfig.Enabled, handler)
	handler = withHealth(handler, func(ctx context.Context) error {
		return db.Read().PingContext(ctx)
	})

	handler = ingestops.ProbeBypass(handler, ingestHandler)

	fmt.Printf("Gofer running on %s\n", httpConfig.BaseURL)
	fmt.Printf("listening on %s\n", httpConfig.ListenAddr)
	fmt.Printf("database: %s\n", db.Path())
	fmt.Printf("auth: disabled (single-account local mode)\n")
	defer startControlSocket(dbPath, db)()
	listener, err := net.Listen("tcp", httpConfig.ListenAddr)
	if err != nil {
		return err
	}
	openBrowserIfEnabled(httpConfig.BaseURL)
	server := newHTTPServer(endStreamsOnCancel(ctx, handler))
	finished := make(chan error, 1)
	go func() { finished <- server.Serve(listener) }()
	select {
	case err := <-finished:
		return err
	case <-rootCtx.Done():
	}
	// Stop workers and event streams first, then let in-flight requests finish.
	cancel()
	shutdownCtx, release := context.WithTimeout(context.Background(), shutdownTimeout)
	defer release()
	err = server.Shutdown(shutdownCtx)
	if err != nil {
		err = errors.Join(err, server.Close())
	}
	if serveErr := <-finished; !errors.Is(serveErr, http.ErrServerClosed) {
		err = errors.Join(err, serveErr)
	}
	return err
}

func loadOrGenerateVAPIDKeys(privatePath, publicPath string) (string, string) {
	public, private, err := loadVAPIDKeys(privatePath, publicPath)
	if err != nil {
		log.Fatalf("web push keys: %v", err)
	}
	return public, private
}

func loadVAPIDKeys(privatePath, publicPath string) (string, string, error) {
	if envPrivate, envPublic := os.Getenv("GOFER_VAPID_PRIVATE_KEY"), os.Getenv("GOFER_VAPID_PUBLIC_KEY"); envPrivate != "" && envPublic != "" {
		return envPublic, envPrivate, nil
	}

	privateBytes, privateErr := os.ReadFile(privatePath)
	publicBytes, publicErr := os.ReadFile(publicPath)
	if privateErr == nil && publicErr == nil && len(privateBytes) > 0 && len(publicBytes) > 0 {
		return string(publicBytes), string(privateBytes), nil
	}

	privateKey, publicKey, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		return "", "", fmt.Errorf("generate VAPID keys: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(privatePath), 0755); err != nil {
		return "", "", err
	}
	if err := os.WriteFile(privatePath, []byte(privateKey), 0600); err != nil {
		return "", "", fmt.Errorf("write VAPID private key: %w", err)
	}
	if err := os.WriteFile(publicPath, []byte(publicKey), 0644); err != nil {
		return "", "", fmt.Errorf("write VAPID public key: %w", err)
	}
	log.Printf("generated new VAPID key pair in %s", filepath.Dir(privatePath))
	return publicKey, privateKey, nil
}
