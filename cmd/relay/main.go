package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"

	"github.com/thun888/gzhu-sso-relay/internal/audit"
	"github.com/thun888/gzhu-sso-relay/internal/auth"
	"github.com/thun888/gzhu-sso-relay/internal/avatar"
	"github.com/thun888/gzhu-sso-relay/internal/binding"
	"github.com/thun888/gzhu-sso-relay/internal/cache"
	"github.com/thun888/gzhu-sso-relay/internal/captcha"
	"github.com/thun888/gzhu-sso-relay/internal/config"
	"github.com/thun888/gzhu-sso-relay/internal/confirm"
	"github.com/thun888/gzhu-sso-relay/internal/cryptox"
	"github.com/thun888/gzhu-sso-relay/internal/httpapi"
	"github.com/thun888/gzhu-sso-relay/internal/logo"
	"github.com/thun888/gzhu-sso-relay/internal/mail"
	"github.com/thun888/gzhu-sso-relay/internal/notify"
	"github.com/thun888/gzhu-sso-relay/internal/oidc"
	"github.com/thun888/gzhu-sso-relay/internal/passkey"
	"github.com/thun888/gzhu-sso-relay/internal/session"
	"github.com/thun888/gzhu-sso-relay/internal/store"
	"github.com/thun888/gzhu-sso-relay/internal/store/repo"
	"github.com/thun888/gzhu-sso-relay/web"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	path := flag.String("config", "config.yaml", "配置文件路径")
	flag.Parse()

	cfg, err := config.Load(*path)
	if err != nil {
		return err
	}

	key, err := cryptox.ParseKey(cfg.SecretKey)
	if err != nil {
		return err
	}
	cipher, err := cryptox.NewCipher(key)
	if err != nil {
		return err
	}

	db, err := store.Open(cfg.Database.DSN)
	if err != nil {
		return err
	}
	logos := logo.New(cfg.Server.LogoDir)
	if err := store.Migrate(db, logos); err != nil {
		return err
	}
	if err := store.Seed(db); err != nil {
		return err
	}

	rdb := cache.Open(cfg.Redis.Addr, cfg.Redis.Password, cfg.Redis.DB)
	defer rdb.Close()

	keys, err := oidc.LoadOrCreateKeys(cfg.Server.SigningKeyPath)
	if err != nil {
		return err
	}

	users := repo.NewUserRepo(db)
	accounts := repo.NewAccountRepo(db, cipher)
	clients := repo.NewClientRepo(db)
	groups := repo.NewGroupRepo(db)
	sessions := session.New(rdb)
	eventRepo := repo.NewEventRepo(db)
	recorder := audit.New(eventRepo)

	authService := auth.NewService(auth.Options{
		Users:    users,
		Accounts: accounts,
		Groups:   groups,
		Sessions: sessions,
		Throttle: auth.NewThrottle(rdb),
		QR:       auth.NewQRStore(rdb),
		Upstream: auth.Upstream{
			CASBaseURL:    cfg.Upstream.CASBaseURL,
			PortalBaseURL: cfg.Upstream.PortalBaseURL,
			Timeout:       cfg.Upstream.Timeout.Std(),
			RefreshRate:   cfg.Upstream.RefreshRate,
			QRService:     cfg.Upstream.QRService,
		},
		EmailDomains: cfg.Server.EmailDomains,
		Audit:        recorder,
	})
	secure := strings.HasPrefix(cfg.Server.BaseURL, "https://")

	var pow *captcha.Pow
	var geetest *captcha.Geetest
	if cfg.Captcha.Enabled {
		if cfg.Captcha.Pow.Enabled {
			pow = captcha.NewPow(captcha.PowOptions{
				Count:      cfg.Captcha.Pow.Count,
				Difficulty: cfg.Captcha.Pow.Difficulty,
				Size:       cfg.Captcha.Pow.Size,
				TTL:        cfg.Captcha.Pow.ChallengeTTL.Std(),
			})
		}
		geetest = captcha.NewGeetest(cfg.Captcha.CaptchaID, cfg.Captcha.CaptchaKey)
	}
	captchaPolicy := httpapi.NewCaptchaPolicy(
		pow,
		geetest,
		auth.NewCaptchaGuard(rdb, auth.GuardOptions{
			CountTTL:         cfg.Captcha.Escalate.Window.Std(),
			FlagTTL:          cfg.Captcha.FailWindow.Std(),
			IPThreshold:      cfg.Captcha.Escalate.IPFails,
			AccountThreshold: cfg.Captcha.Escalate.AccountFails,
		}),
		cfg.Captcha.Always,
	)

	authHandler := httpapi.NewAuth(authService, captchaPolicy, secure)
	powHandler := httpapi.NewPow(captchaPolicy)

	// 通行密钥依赖 WebAuthn 的域与来源约束，base_url 不是可用域名（例如直接写 IP）时整体关闭，
	// 不影响账号密码与扫码登录。
	passkeyService, err := passkey.New(passkey.Options{
		Users:       users,
		Passkeys:    repo.NewPasskeyRepo(db),
		RDB:         rdb,
		BaseURL:     cfg.Server.BaseURL,
		DisplayName: cfg.Server.SiteTitle,
	})
	if err != nil {
		log.Printf("通行密钥未启用: %v", err)
	}
	passkeyHandler := httpapi.NewPasskey(passkeyService, authService, captchaPolicy, secure)

	registry, err := binding.NewRegistry(cfg.Bindings.Providers, nil)
	if err != nil {
		return err
	}
	bindingACLs := repo.NewBindingACLRepo(db)
	consents := repo.NewConsentRepo(db)
	scopeRepo := repo.NewScopeRepo(db)
	pending := oidc.NewPendingStore(rdb)
	refresh := oidc.NewRefreshStore(rdb)

	sender := mail.NewSender(mail.Config{
		Host:     cfg.SMTP.Host,
		Port:     cfg.SMTP.Port,
		Username: cfg.SMTP.Username,
		Password: cfg.SMTP.Password,
		FromName: cfg.SMTP.FromName,
		From:     cfg.SMTP.From,
	})

	var avatars *avatar.Resolver
	if cfg.Avatar.Enabled {
		avatars = avatar.New(cfg.Avatar.BaseURL)
	}

	accountHandler := httpapi.NewAccount(users, accounts, groups, registry, bindingACLs, binding.NewStateStore(rdb), avatars, cfg.Server.BaseURL, sender.Enabled())
	consentHandler := httpapi.NewConsent(pending, consents, clients, scopeRepo, recorder)
	authorizationHandler := httpapi.NewAuthorizations(consents, clients, refresh, recorder)
	sessionHandler := httpapi.NewSessions(sessions, recorder)
	eventHandler := httpapi.NewEvents(eventRepo)

	notifier := notify.New(sender, repo.NewNoticeRepo(db), cfg.Server.SiteTitle)

	confirmations := httpapi.NewConfirmation(users, confirm.NewStore(rdb), sender, cfg.Server.BaseURL)
	emailHandler := httpapi.NewEmailChange(users, cfg.Server.EmailDomains, confirmations, cfg.Server.AccountURL, cfg.Server.SiteTitle)
	deletionHandler := httpapi.NewAccountDeletion(users, sessions, refresh, eventRepo, confirmations, cfg.Server.LoginURL, cfg.Server.SiteTitle, secure)
	confirmations.Register(emailHandler.Flow(), deletionHandler.Flow())

	provider := oidc.New(oidc.Options{
		Issuer:     cfg.Server.BaseURL,
		LoginURL:   cfg.Server.LoginURL,
		ConsentURL: cfg.Server.ConsentURL,
		AccountURL: cfg.Server.AccountURL,
		Consents:   consents,
		Pending:    pending,
		Keys:       keys,
		Clients:    clients,
		Accounts:   accounts,
		Bindings:   bindingACLs,
		Users:      users,
		Groups:     groups,
		Sessions:   sessions,
		Codes:      oidc.NewCodeStore(rdb),
		Refresh:    refresh,
		Revoked:    oidc.NewRevokedStore(rdb),
		Notifier:   notifier,
		Limiter:    oidc.NewTokenLimiter(rdb),
		Avatars:    avatars,
		Audit:      recorder,
	})

	router := gin.New()
	if err := router.SetTrustedProxies(cfg.Server.TrustedProxies); err != nil {
		return err
	}
	router.Use(
		gin.Logger(),
		gin.Recovery(),
		httpapi.DefaultNoStore(),
		httpapi.OriginGuard(cfg.Server.BaseURL),
	)
	router.GET("/healthz", healthz(db, rdb))
	router.GET("/.well-known/openid-configuration", provider.Discovery)
	router.GET("/oidc/jwks", provider.JWKS)
	router.GET("/oidc/authorize", provider.Authorize)
	router.POST("/oidc/token", provider.Token)
	router.POST("/oidc/revoke", provider.Revoke)
	router.POST("/oidc/introspect", provider.Introspect)
	router.GET("/oidc/userinfo", provider.UserInfo)
	router.GET("/api/public/config", httpapi.PublicConfig(cfg.Server, captchaPolicy, passkeyService, cfg.Upstream.QRLogin))
	router.POST("/api/login", authHandler.Login)
	router.POST("/api/login/qrcode", authHandler.StartQRLogin)
	router.GET("/api/login/qrcode/:id", authHandler.PollQRLogin)
	router.POST("/api/logout", authHandler.Logout)
	router.POST("/api/pow/challenge", powHandler.Issue)
	router.POST("/api/pow/redeem", powHandler.Redeem)
	if passkeyService.Enabled() {
		router.POST("/api/login/passkey/options", passkeyHandler.LoginOptions)
		router.POST("/api/login/passkey", passkeyHandler.Login)
		router.GET("/api/passkeys", authHandler.RequireUser(), passkeyHandler.List)
		router.POST("/api/passkeys/options", authHandler.RequireUser(), passkeyHandler.RegisterOptions)
		router.POST("/api/passkeys", authHandler.RequireUser(), passkeyHandler.Register)
		router.DELETE("/api/passkeys/:id", authHandler.RequireUser(), passkeyHandler.Delete)
	}
	router.GET("/api/me", authHandler.RequireUser(), accountHandler.Me)
	router.GET("/api/me/sessions", authHandler.RequireUser(), sessionHandler.List)
	router.DELETE("/api/me/sessions/:id", authHandler.RequireUser(), sessionHandler.Revoke)
	router.GET("/api/me/events", authHandler.RequireUser(), eventHandler.Mine)
	router.POST("/api/email/change", authHandler.RequireUser(), emailHandler.Request)
	router.DELETE("/api/account", authHandler.RequireUser(), deletionHandler.Request)
	router.GET("/api/confirm/:kind", confirmations.Preview)
	router.POST("/api/confirm/:kind", confirmations.Submit)
	router.GET("/api/consent", authHandler.RequireUser(), consentHandler.Show)
	router.POST("/api/consent", authHandler.RequireUser(), consentHandler.Approve)
	router.POST("/api/consent/deny", authHandler.RequireUser(), consentHandler.Deny)
	router.GET("/api/me/authorizations", authHandler.RequireUser(), authorizationHandler.List)
	router.DELETE("/api/me/authorizations/:client_id", authHandler.RequireUser(), authorizationHandler.Revoke)
	router.GET("/api/bindings/:provider/start", authHandler.RequireUser(), accountHandler.StartBinding)
	router.DELETE("/api/bindings/:provider", authHandler.RequireUser(), accountHandler.Unbind)
	router.GET("/bindings/:provider/callback", accountHandler.Callback)

	adminHandler := httpapi.NewAdmin(users, groups, sessions, refresh, consents)
	leaderHandler := httpapi.NewLeader(groups, users)
	adminClients := httpapi.NewAdminClients(clients, scopeRepo, groups, users, registry, logos)
	adminBindings := httpapi.NewAdminBindings(registry, bindingACLs, groups, users)
	router.GET("/api/clients/:id/logo", adminClients.Logo)
	admin := router.Group("/api/admin", authHandler.RequireAdmin())
	admin.GET("/users", adminHandler.ListUsers)
	admin.PATCH("/users/:id", adminHandler.PatchUser)
	admin.GET("/groups", adminHandler.ListGroups)
	admin.POST("/groups", adminHandler.CreateGroup)
	admin.PATCH("/groups/:id", adminHandler.PatchGroup)
	admin.DELETE("/groups/:id", adminHandler.DeleteGroup)
	admin.GET("/groups/:id/members", adminHandler.GroupMembers)
	admin.POST("/groups/:id/members", adminHandler.AddGroupMember)
	admin.DELETE("/groups/:id/members/:user_id", adminHandler.RemoveGroupMember)
	admin.PUT("/groups/:id/leaders", adminHandler.SetGroupLeaders)
	admin.GET("/scopes", adminClients.Scopes)
	admin.GET("/events", eventHandler.Admin)
	admin.GET("/bindings", adminBindings.List)
	admin.PUT("/bindings/:name", adminBindings.Update)
	admin.GET("/clients", adminClients.List)
	admin.POST("/clients", adminClients.Create)
	admin.PATCH("/clients/:id", adminClients.Patch)
	admin.DELETE("/clients/:id", adminClients.Delete)
	admin.PUT("/clients/:id/scopes", adminClients.SetScopes)
	admin.PUT("/clients/:id/groups", adminClients.SetGroups)
	admin.PUT("/clients/:id/users", adminClients.SetUsers)
	admin.POST("/clients/:id/secret", adminClients.RotateSecret)
	admin.POST("/clients/:id/logo", adminClients.UploadLogo)
	admin.DELETE("/clients/:id/logo", adminClients.DeleteLogo)

	leader := router.Group("/api/leader", authHandler.RequireUser())
	leader.GET("/groups", leaderHandler.Groups)
	leader.GET("/users", leaderHandler.Users)
	leader.GET("/groups/:id/members", leaderHandler.Members)
	leader.POST("/groups/:id/members", leaderHandler.AddMember)
	leader.DELETE("/groups/:id/members/:user_id", leaderHandler.RemoveMember)

	clientIPs := httpapi.NewClientIPResolver(cfg.Server.TrustedProxies)
	spa, err := web.Handler(func(r *http.Request) []byte {
		return httpapi.InlineConfig(r.Context(), clientIPs.Of(r), cfg.Server, captchaPolicy, passkeyService, cfg.Upstream.QRLogin)
	})
	if err != nil {
		return err
	}
	router.NoRoute(func(c *gin.Context) {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
	})

	srv := &http.Server{
		Addr:              cfg.Server.Addr,
		Handler:           httpapi.WithSecurityHeaders(secure, avatars, spaOrAPI(router, spa)),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		log.Printf("relay 监听 %s", cfg.Server.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

type healthStatus struct {
	Status   string `json:"status"`
	Database string `json:"database"`
	Redis    string `json:"redis"`
}

func healthz(db *gorm.DB, rdb *redis.Client) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
		defer cancel()

		result := healthStatus{Status: "ok", Database: "ok", Redis: "ok"}
		code := http.StatusOK

		if err := pingDatabase(ctx, db); err != nil {
			result.Database = "unavailable"
			result.Status = "degraded"
			code = http.StatusServiceUnavailable
		}
		if err := rdb.Ping(ctx).Err(); err != nil {
			result.Redis = "unavailable"
			result.Status = "degraded"
			code = http.StatusServiceUnavailable
		}

		c.JSON(code, result)
	}
}

func pingDatabase(ctx context.Context, db *gorm.DB) error {
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	return sqlDB.PingContext(ctx)
}

// spaOrAPI 按前缀把接口交给 gin，其余路径交给前端。
// 用 gin 的 NoRoute 兜底会把状态码提前写成 404，页面内容正确但状态码是错的。
func spaOrAPI(api, spa http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		case path == "/healthz",
			strings.HasPrefix(path, "/api/"),
			strings.HasPrefix(path, "/oidc/"),
			strings.HasPrefix(path, "/bindings/"),
			strings.HasPrefix(path, "/.well-known/"):
			api.ServeHTTP(w, r)
		default:
			spa.ServeHTTP(w, r)
		}
	})
}
