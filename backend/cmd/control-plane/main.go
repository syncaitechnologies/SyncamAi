// Command control-plane is the future composite control-plane deployable.
// Product behavior is intentionally deferred until Phase 1 contracts are approved.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/syncaitechnologies/SyncamAi/backend/internal/alerting"
	"github.com/syncaitechnologies/SyncamAi/backend/internal/analytics"
	"github.com/syncaitechnologies/SyncamAi/backend/internal/attendance"
	"github.com/syncaitechnologies/SyncamAi/backend/internal/boxsetup"
	"github.com/syncaitechnologies/SyncamAi/backend/internal/configdelivery"
	"github.com/syncaitechnologies/SyncamAi/backend/internal/device"
	"github.com/syncaitechnologies/SyncamAi/backend/internal/eventing"
	"github.com/syncaitechnologies/SyncamAi/backend/internal/features"
	"github.com/syncaitechnologies/SyncamAi/backend/internal/httpapi"
	"github.com/syncaitechnologies/SyncamAi/backend/internal/identity"
	"github.com/syncaitechnologies/SyncamAi/backend/internal/livefeed"
	"github.com/syncaitechnologies/SyncamAi/backend/internal/outbox"
	"github.com/syncaitechnologies/SyncamAi/backend/internal/privacymasks"
	"github.com/syncaitechnologies/SyncamAi/backend/internal/realtime"
	"github.com/syncaitechnologies/SyncamAi/backend/internal/retention"
	"github.com/syncaitechnologies/SyncamAi/backend/internal/siteingest"
	"github.com/syncaitechnologies/SyncamAi/backend/internal/tenant"
	"github.com/syncaitechnologies/SyncamAi/backend/internal/zones"
)

func main() {
	issuer := strings.TrimSpace(os.Getenv("SYNCAM_OIDC_ISSUER"))
	audience := strings.TrimSpace(os.Getenv("SYNCAM_OIDC_AUDIENCE"))
	profile := identity.OIDCProfile(strings.TrimSpace(os.Getenv("SYNCAM_OIDC_PROFILE")))
	if issuer == "" || audience == "" {
		log.Fatal("SYNCAM_OIDC_ISSUER and SYNCAM_OIDC_AUDIENCE are required")
	}
	databaseURL := strings.TrimSpace(os.Getenv("SYNCAM_DATABASE_URL"))
	if databaseURL == "" {
		log.Fatal("SYNCAM_DATABASE_URL is required")
	}
	claimTokens, err := device.NewClaimTokenManagerFromBase64(os.Getenv("SYNCAM_DEVICE_CLAIM_KEY"))
	if err != nil {
		log.Fatal("SYNCAM_DEVICE_CLAIM_KEY must be a base64url-encoded key of at least 32 bytes")
	}

	discoveryContext, cancelDiscovery := context.WithTimeout(context.Background(), 10*time.Second)
	verifier, err := identity.NewOIDCVerifierForProfile(discoveryContext, profile, issuer, audience)
	cancelDiscovery()
	if err != nil {
		log.Fatal("configure OIDC verifier failed")
	}

	databaseContext, cancelDatabase := context.WithTimeout(context.Background(), 10*time.Second)
	poolConfig, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		cancelDatabase()
		log.Fatal("configure Postgres pool failed")
	}
	poolConfig.MaxConns = 10
	poolConfig.MinConns = 1
	poolConfig.ConnConfig.RuntimeParams["application_name"] = "syncam-control-plane"
	pool, err := pgxpool.NewWithConfig(databaseContext, poolConfig)
	if err != nil {
		cancelDatabase()
		log.Fatal("open Postgres pool failed")
	}
	if err := pool.Ping(databaseContext); err != nil {
		pool.Close()
		cancelDatabase()
		log.Fatal("connect Postgres failed")
	}
	cancelDatabase()
	defer pool.Close()

	repository := tenant.NewPostgresRepository(pool)
	eventRepository := eventing.NewPostgresRepository(pool)
	alertRepository := alerting.NewPostgresRepository(pool)
	realtimeRepository := realtime.NewPostgresRepository(pool)
	cameraRepository := device.NewPostgresRepository(pool)
	enrollmentRepository := device.NewPostgresEnrollmentRepository(pool, claimTokens)
	deviceStatusRepository := device.NewPostgresStatusRepository(pool)
	zoneRepository := zones.NewPostgresRepository(pool)
	configurationRepository := configdelivery.NewPostgresRepository(pool)
	privacyMaskRepository := privacymasks.NewPostgresRepository(pool)
	tickets := realtime.NewMemoryTicketStore()

	runContext, stopRunning := context.WithCancel(context.Background())
	defer stopRunning()
	keyStore := siteingest.NewPostgresKeyStore(pool)
	// Live view is metered per workspace (ADR-017); usage is saved every 30 s
	// and once more at shutdown.
	liveMeter := livefeed.NewMeter(livefeed.NewPostgresUsage(pool))
	meterDone := make(chan struct{})
	go func() {
		defer close(meterDone)
		liveMeter.Run(runContext, 30*time.Second)
	}()
	siteIngest := httpapi.SiteIngestOptions{
		Keys:          keyStore,
		Pairing:       keyStore,
		Setup:         boxsetup.NewHub(),
		AlertEvidence: alertRepository,
		Attendance:    attendance.NewPostgresRepository(pool),
		Live:          livefeed.NewHub(),
		LiveAudit:     livefeed.NewPostgresAuditor(pool),
		LiveMeter:     liveMeter,
		Features:      features.NewService(features.NewPostgresStore(pool)),
		Analytics:     analytics.NewPostgresStore(pool),
	}
	if supabaseURL, secretKey := strings.TrimSpace(os.Getenv("SYNCAM_SUPABASE_URL")), strings.TrimSpace(os.Getenv("SYNCAM_SUPABASE_SECRET_KEY")); supabaseURL != "" && secretKey != "" {
		siteIngest.Evidence = &siteingest.SupabaseEvidenceStore{BaseURL: supabaseURL, SecretKey: secretKey, Bucket: envOrDefault("SYNCAM_EVIDENCE_BUCKET", "snapshots")}
		log.Print("alert snapshot storage enabled")
	} else {
		log.Print("alert snapshot storage disabled: set SYNCAM_SUPABASE_URL and SYNCAM_SUPABASE_SECRET_KEY")
	}
	// Alerts are permanently deleted six months after they were raised, with
	// their snapshots, action history and source events. Runs daily.
	purger := &retention.Purger{Store: retention.NewPostgresStore(pool), Logf: log.Printf}
	if store, ok := siteIngest.Evidence.(retention.EvidenceDeleter); ok {
		purger.Evidence = store
	}
	go purger.Run(runContext, 10*time.Minute, 24*time.Hour)
	var notifiers alerting.Notifiers
	if botToken := strings.TrimSpace(os.Getenv("SYNCAM_TELEGRAM_BOT_TOKEN")); botToken != "" {
		telegram := &siteingest.TelegramClient{Token: botToken}
		targets := siteingest.NewPostgresTargetStore(pool)
		siteIngest.TelegramTargets = targets
		siteIngest.TelegramBotHandle = strings.TrimPrefix(strings.TrimSpace(os.Getenv("SYNCAM_TELEGRAM_BOT_HANDLE")), "@")
		cooldown := siteingest.DefaultCooldown
		if raw := strings.TrimSpace(os.Getenv("SYNCAM_TELEGRAM_COOLDOWN_SECONDS")); raw != "" {
			seconds, err := strconv.Atoi(raw)
			if err != nil || seconds < 1 || seconds > 3600 {
				log.Fatal("SYNCAM_TELEGRAM_COOLDOWN_SECONDS must be a whole number of seconds from 1 to 3600")
			}
			cooldown = time.Duration(seconds) * time.Second
		}
		notifiers = append(notifiers, &siteingest.TelegramNotifier{
			Client: telegram, Targets: targets, Evidence: siteIngest.Evidence,
			Describe: siteingest.NewRepositoryDescriber(repository, cameraRepository, zoneRepository),
			Cooldown: cooldown,
			Logf:     log.Printf,
		})
		go siteingest.RunTelegramLinker(runContext, telegram, targets, siteingest.SiteNamer(repository), log.Printf)
		log.Print("telegram alerts enabled")
		// Site box offline / back online notices go to the site's chats and,
		// when SYNCAM_OWNER_TELEGRAM_CHAT_ID is set, to the platform owner.
		var ownerChat int64
		if raw := strings.TrimSpace(os.Getenv("SYNCAM_OWNER_TELEGRAM_CHAT_ID")); raw != "" {
			ownerChat, err = strconv.ParseInt(raw, 10, 64)
			if err != nil || ownerChat == 0 {
				log.Fatal("SYNCAM_OWNER_TELEGRAM_CHAT_ID must be a Telegram chat ID (a whole number)")
			}
		}
		watchdog := &siteingest.BoxWatchdog{
			Store: siteingest.NewPostgresBoxPresence(pool), Sender: telegram, Targets: targets,
			OwnerChatID: ownerChat, OfflineAfter: siteingest.DefaultBoxOfflineAfter, Logf: log.Printf,
		}
		go watchdog.Run(runContext, time.Minute)
		if ownerChat != 0 {
			log.Print("site box offline alerts enabled for site chats and the owner")
		} else {
			log.Print("site box offline alerts enabled for site chats; set SYNCAM_OWNER_TELEGRAM_CHAT_ID to be told too")
		}
	} else {
		log.Print("telegram alerts disabled: set SYNCAM_TELEGRAM_BOT_TOKEN")
	}
	// WhatsApp alerts (ADR-022) through the Meta WhatsApp Cloud API. The
	// platform owner grants them per workspace because each message costs money.
	if token := strings.TrimSpace(os.Getenv("SYNCAM_WHATSAPP_TOKEN")); token != "" {
		phoneNumberID := strings.TrimSpace(os.Getenv("SYNCAM_WHATSAPP_PHONE_NUMBER_ID"))
		number := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(os.Getenv("SYNCAM_WHATSAPP_NUMBER")), " ", ""), "+")
		appSecret := strings.TrimSpace(os.Getenv("SYNCAM_WHATSAPP_APP_SECRET"))
		verifyToken := strings.TrimSpace(os.Getenv("SYNCAM_WHATSAPP_VERIFY_TOKEN"))
		if phoneNumberID == "" || number == "" || appSecret == "" || verifyToken == "" {
			log.Fatal("WhatsApp alerts need SYNCAM_WHATSAPP_PHONE_NUMBER_ID, SYNCAM_WHATSAPP_NUMBER, SYNCAM_WHATSAPP_APP_SECRET and SYNCAM_WHATSAPP_VERIFY_TOKEN with SYNCAM_WHATSAPP_TOKEN")
		}
		cooldown := siteingest.DefaultWhatsAppCooldown
		if raw := strings.TrimSpace(os.Getenv("SYNCAM_WHATSAPP_COOLDOWN_SECONDS")); raw != "" {
			seconds, err := strconv.Atoi(raw)
			if err != nil || seconds < 1 || seconds > 3600 {
				log.Fatal("SYNCAM_WHATSAPP_COOLDOWN_SECONDS must be a whole number of seconds from 1 to 3600")
			}
			cooldown = time.Duration(seconds) * time.Second
		}
		client := &siteingest.WhatsAppClient{Token: token, PhoneNumberID: phoneNumberID}
		targets := siteingest.NewPostgresWhatsAppStore(pool)
		siteIngest.WhatsApp = httpapi.WhatsAppOptions{Client: client, Targets: targets, Number: number, AppSecret: appSecret, VerifyToken: verifyToken}
		featureService := siteIngest.Features
		notifiers = append(notifiers, &siteingest.WhatsAppNotifier{
			Client: client, Targets: targets, Evidence: siteIngest.Evidence,
			Describe: siteingest.NewRepositoryDescriber(repository, cameraRepository, zoneRepository),
			// Fail closed: no message is sent when the plan cannot be read.
			Allowed: func(ctx context.Context, tenantID string) bool {
				effective, err := featureService.Effective(ctx, tenantID)
				return err == nil && effective[features.WhatsAppAlerts].On()
			},
			Language: envOrDefault("SYNCAM_WHATSAPP_TEMPLATE_LANG", "en"),
			Cooldown: cooldown,
			Logf:     log.Printf,
		})
		log.Print("whatsapp alerts enabled")
	} else {
		log.Print("whatsapp alerts disabled: set SYNCAM_WHATSAPP_TOKEN")
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("SYNCAM_INPROCESS_OUTBOX")), "true") {
		store := outbox.NewPostgresStore(pool)
		dispatcher := outbox.Dispatcher{Store: store, Publisher: alerting.NewProjectorWithNotifier(pool, notifiers), WorkerID: uuid.NewString(), BatchSize: 25}
		go outbox.RunAllTenants(runContext, dispatcher, store, time.Second, log.Printf)
		log.Print("in-process alert worker enabled for all tenants")
	}

	handler, err := httpapi.WithBrowserOrigins(httpapi.NewWithSiteIngest(verifier, repository, eventRepository, alertRepository, realtimeRepository, tickets, cameraRepository, enrollmentRepository, deviceStatusRepository, device.MTLSDeviceVerifier{}, zoneRepository, configurationRepository, privacyMaskRepository, privacymasks.NewPostgresReleaseTransportRepository(pool), siteIngest), os.Getenv("SYNCAM_BROWSER_ORIGINS"))
	if err != nil {
		log.Fatal("SYNCAM_BROWSER_ORIGINS is invalid; use explicit HTTPS origins (HTTP only for localhost)")
	}
	server := &http.Server{
		Addr:              envOrDefault("SYNCAM_HTTP_ADDR", ":8080"),
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	stopped := make(chan os.Signal, 1)
	signal.Notify(stopped, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-stopped
		stopRunning()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			log.Print("control-plane shutdown failed")
		}
	}()

	log.Print("control-plane listening")
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal("control-plane server failed")
	}
	// Let the meter save the last live-view usage before the process exits.
	select {
	case <-meterDone:
	case <-time.After(6 * time.Second):
		log.Print("live-view usage was not saved before shutdown")
	}
}

func envOrDefault(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}
