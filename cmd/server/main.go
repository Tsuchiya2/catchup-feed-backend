package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	httpSwagger "github.com/swaggo/http-swagger/v2"

	"catchup-feed/internal/common/pagination"
	"catchup-feed/internal/feed"
	pgRepo "catchup-feed/internal/infra/adapter/persistence/postgres"
	"catchup-feed/internal/infra/db"
	"catchup-feed/pkg/config"
	"catchup-feed/pkg/security/csp"

	alUC "catchup-feed/internal/usecase/accesslog"
	artUC "catchup-feed/internal/usecase/article"
	srcUC "catchup-feed/internal/usecase/source"
	subUC "catchup-feed/internal/usecase/subscriber"
	viewerUC "catchup-feed/internal/usecase/viewer"

	hhttp "catchup-feed/internal/handler/http"
	haccesslog "catchup-feed/internal/handler/http/accesslog"
	harticle "catchup-feed/internal/handler/http/article"
	hauth "catchup-feed/internal/handler/http/auth"
	"catchup-feed/internal/handler/http/middleware"
	"catchup-feed/internal/handler/http/requestid"
	hsrc "catchup-feed/internal/handler/http/source"
	hsub "catchup-feed/internal/handler/http/subscriber"
	hviewer "catchup-feed/internal/handler/http/viewer"
	authservice "catchup-feed/internal/service/auth"

	_ "catchup-feed/docs" // swagger docs
)

// @title           Catchup Feed API
// @version         1.0
// @description     RSS/Atom フィード自動クロール・AI要約システムの REST API
// @description     記事とRSSソースの管理、AI による記事要約機能を提供します。

// @contact.name   API Support
// @contact.url    https://github.com/yujitsuchiya/catchup-feed
// @contact.email  support@example.com

// @license.name  MIT
// @license.url   https://opensource.org/licenses/MIT

// @host      localhost:8080
// @BasePath  /

// @securityDefinitions.apikey BearerAuth
// @in header
// @name Authorization
// @description JWT トークンによる認証。ヘッダーに "Bearer {token}" 形式で指定してください。

func main() {
	logger := initLogger()
	validateAdminCredentials(logger)
	validateJWTSecret(logger)
	database := initDatabase(logger)
	defer func() {
		if err := database.Close(); err != nil {
			logger.Error("failed to close database", slog.Any("error", err))
		}
	}()

	version := getVersion()
	serverComponents := setupServer(logger, database, version)

	runServer(logger, serverComponents, version)
}

// initLogger initializes and returns a structured logger based on environment configuration.
func initLogger() *slog.Logger {
	logLevel := slog.LevelInfo
	if os.Getenv("LOG_LEVEL") == "debug" {
		logLevel = slog.LevelDebug
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: logLevel,
	}))
	slog.SetDefault(logger)
	return logger
}

// validateAdminCredentials validates the admin credentials at startup.
// This prevents the server from starting with empty or weak admin credentials.
func validateAdminCredentials(logger *slog.Logger) {
	if err := hauth.ValidateAdminCredentials(); err != nil {
		logger.Error("admin credentials validation failed", slog.Any("error", err))
		os.Exit(1)
	}
}

// validateJWTSecret validates the JWT_SECRET environment variable for security requirements.
func validateJWTSecret(logger *slog.Logger) {
	secret := os.Getenv("JWT_SECRET")
	if secret == "" {
		logger.Error("JWT_SECRET must be set")
		os.Exit(1)
	}
	// セキュリティ: 最小32文字（256ビット）を強制
	if len(secret) < 32 {
		logger.Error("JWT_SECRET must be at least 32 characters (256 bits)")
		os.Exit(1)
	}
	// セキュリティ: よくある弱い秘密鍵を拒否
	weakSecrets := []string{"secret", "password", "test", "admin", "default"}
	for _, weak := range weakSecrets {
		if secret == weak || secret == weak+"123" {
			logger.Error("JWT_SECRET must not be a common weak value", slog.String("weak_value", weak))
			os.Exit(1)
		}
	}
}

// initDatabase opens the database connection and runs migrations.
func initDatabase(logger *slog.Logger) *sql.DB {
	database := db.Open()
	if err := db.MigrateUp(database); err != nil {
		logger.Error("failed to migrate database", slog.Any("error", err))
		os.Exit(1)
	}
	return database
}

// getVersion returns the application version from environment or default.
func getVersion() string {
	version := os.Getenv("VERSION")
	if version == "" {
		version = "dev"
	}
	return version
}

// ServerComponents holds components needed for server operation and cleanup.
type ServerComponents struct {
	Handler      http.Handler
	RateLimiters []*middleware.RateLimiter // Endpoint rate limiters needing periodic cleanup
}

// setupServer configures and returns the HTTP handler with all routes and middleware.
func setupServer(logger *slog.Logger, database *sql.DB, version string) *ServerComponents {
	srcSvc := srcUC.Service{Repo: pgRepo.NewSourceRepo(database)}
	artSvc := artUC.Service{Repo: pgRepo.NewArticleRepo(database)}

	// 友人・トークン・アクセスログ管理(§5.1 admin API)。フィードトークン
	// リポジトリは公開フィード配信(feedServer)と同じテーブルを共有する。
	subSvc := subUC.Service{
		Subscribers: pgRepo.NewSubscriberRepo(database),
		Tokens:      pgRepo.NewFeedTokenRepo(database),
	}
	logSvc := alUC.Service{Logs: pgRepo.NewFeedAccessLogRepo(database)}

	// 閲覧専用アカウント(viewer, D-27): admin 管理の CRUD に加えて、
	// ログイン照合(TokenHandler のフォールバック)とリクエスト毎の
	// 有効性再検証(AuthzWithViewer)を担う。
	viewerSvc := &viewerUC.Service{Viewers: pgRepo.NewViewerRepo(database)}

	// Load trusted proxy configuration for IP extraction
	proxyConfig, err := middleware.LoadTrustedProxyConfig()
	if err != nil {
		logger.Error("failed to load trusted proxy configuration", slog.Any("error", err))
		os.Exit(1)
	}

	// Create appropriate IPExtractor based on configuration
	var ipExtractor middleware.IPExtractor
	if proxyConfig.Enabled {
		ipExtractor = middleware.NewTrustedProxyExtractor(*proxyConfig)
		logger.Info("rate limiting: trusted proxy mode enabled",
			slog.Int("trusted_proxies_count", len(proxyConfig.AllowedCIDRs)))
	} else {
		ipExtractor = &middleware.RemoteAddrExtractor{}
		logger.Info("rate limiting: using RemoteAddr (secure mode, proxy headers ignored)")
	}

	// Feed delivery (§5)
	feedCfg := feed.LoadConfig()
	feedServer := feed.NewServer(
		feedCfg,
		pgRepo.NewEpisodeRepo(database),
		pgRepo.NewFeedTokenRepo(database),
		pgRepo.NewFeedAccessLogRepo(database),
		logger,
	)

	// Setup routes with per-endpoint rate limiting
	rootMux, rateLimiters := setupRoutes(database, version, srcSvc, artSvc, subSvc, logSvc, viewerSvc, ipExtractor, logger, feedServer, feedCfg.PublicBaseURL)

	return &ServerComponents{
		Handler:      applyMiddleware(logger, rootMux),
		RateLimiters: rateLimiters,
	}
}

// setupRoutes registers all HTTP routes (public and protected).
func setupRoutes(
	database *sql.DB,
	version string,
	srcSvc srcUC.Service,
	artSvc artUC.Service,
	subSvc subUC.Service,
	logSvc alUC.Service,
	viewerSvc *viewerUC.Service,
	ipExtractor middleware.IPExtractor,
	logger *slog.Logger,
	feedServer *feed.Server,
	publicBaseURL string,
) (*http.ServeMux, []*middleware.RateLimiter) {
	// レート制限: 認証エンドポイントは1分間に5リクエストまで
	authRateLimiter := middleware.NewRateLimiter(5, 1*time.Minute, ipExtractor)

	// レート制限: 検索エンドポイントは1分間に100リクエストまで
	searchRateLimiter := middleware.NewRateLimiter(100, 1*time.Minute, ipExtractor)

	// レート制限: 公開フィードは per-IP で1分間に60リクエストまで(§5.2、
	// 無効トークン連打対策程度の軽いもの。ポッドキャストアプリの巡回は
	// フィード1回+mp3数回なので通常運用では到達しない)
	feedRateLimiter := middleware.NewRateLimiter(60, 1*time.Minute, ipExtractor)

	// 管理者の資格情報検証(環境変数+bcrypt、C-7/C-20)。不一致時は
	// viewers テーブルへのフォールバック照合(D-27 (2))。
	authService := authservice.NewAuthService(hauth.NewAdminAuthProvider())

	publicMux := http.NewServeMux()
	publicMux.Handle("/auth/token", authRateLimiter.Middleware(hauth.TokenHandler(authService, viewerSvc)))
	// ログアウト: HttpOnly cookie を backend で失効させる(D-22)。冪等・
	// 認証不要(期限切れトークンでも cookie を消せること)。POST 限定 —
	// メソッド未制限だと <img src=".../auth/logout"> の反射 GET で被害者を
	// 強制ログアウトできる(GET CSRF)。他メソッドは ServeMux が 405 を返す。
	publicMux.Handle("POST /auth/logout", hauth.LogoutHandler())

	// ヘルスチェックエンドポイント（認証不要）
	publicMux.Handle("/health", &hhttp.HealthHandler{DB: database, Version: version})
	publicMux.Handle("/ready", &hhttp.ReadyHandler{DB: database})
	publicMux.Handle("/live", &hhttp.LiveHandler{})

	// Swagger UI（認証不要）
	publicMux.Handle("/swagger/", httpSwagger.WrapHandler)

	// Load pagination configuration
	paginationCfg := pagination.LoadFromEnv()

	privateMux := http.NewServeMux()
	hsrc.Register(privateMux, srcSvc, searchRateLimiter)
	harticle.Register(privateMux, artSvc, paginationCfg, logger, searchRateLimiter)
	// 友人管理・トークン発行/失効・アクセスログ(§5.1)。管理 API は
	// すべて単一管理者の JWT 必須(C-20)。トークン発行レスポンスの
	// 購読 URL は publicBaseURL(D-6)から組み立てる。
	hsub.Register(privateMux, subSvc, publicBaseURL)
	haccesslog.Register(privateMux, logSvc)
	// viewer 管理 API(D-27、C-21 フラット構成)。admin 専用。
	hviewer.Register(privateMux, viewerSvc)
	// GET /auth/me: 認証済みユーザーの sub / role を返す(D-27 (5))。
	// 外側の AuthzWithViewer が識別情報を context に載せる。viewer の
	// 許可リストに含まれる数少ないルートのひとつ。
	privateMux.Handle("GET /auth/me", hauth.MeHandler())

	// Apply the role-aware authentication middleware (D-27): admin は全
	// ルート、viewer はリクエスト毎の DB 再検証を経て許可リスト
	// (GET /sources / GET /auth/me)のみ。既定は admin 専用。
	protected := hauth.AuthzWithViewer(viewerSvc)(privateMux)

	rootMux := http.NewServeMux()
	rootMux.Handle("/auth/token", publicMux)
	rootMux.Handle("/auth/logout", publicMux)
	rootMux.Handle("/health", publicMux)
	rootMux.Handle("/ready", publicMux)
	rootMux.Handle("/live", publicMux)
	rootMux.Handle("/swagger/", publicMux)
	rootMux.Handle("/", protected)

	// 公開フィード(§5.1): JWT ではなく URL 埋め込みトークンで認証する
	// (C-6)。パターンが "/" より特定的なので管理 API には影響しない。
	feedServer.RegisterPublic(rootMux, feedRateLimiter.Middleware)

	// Return rate limiters for periodic cleanup
	return rootMux, []*middleware.RateLimiter{authRateLimiter, searchRateLimiter, feedRateLimiter}
}

// applyMiddleware wraps the handler with middleware chain.
// Middleware order: CORS → Request ID → Recovery → Logging → Body Limit → CSP
func applyMiddleware(logger *slog.Logger, handler http.Handler) http.Handler {
	// Load CORS configuration from environment variables
	corsConfig, err := middleware.LoadCORSConfig()
	if err != nil {
		logger.Error("failed to load CORS configuration", slog.Any("error", err))
		os.Exit(1)
	}

	// Inject SlogAdapter for logging
	corsConfig.Logger = &middleware.SlogAdapter{Logger: logger}

	// Log CORS startup configuration
	logger.Info("CORS enabled",
		slog.Int("allowed_origins_count", len(corsConfig.Validator.GetAllowedOrigins())),
		slog.Any("allowed_origins", corsConfig.Validator.GetAllowedOrigins()),
		slog.Any("allowed_methods", corsConfig.AllowedMethods),
		slog.Any("allowed_headers", corsConfig.AllowedHeaders),
		slog.Int("max_age", corsConfig.MaxAge))

	// Load CSP configuration
	cspConfig, err := config.LoadCSPConfig()
	if err != nil {
		logger.Error("failed to load CSP configuration", slog.Any("error", err))
		os.Exit(1)
	}

	// Create CSP middleware
	var cspMiddleware func(http.Handler) http.Handler
	if cspConfig.Enabled {
		cspMW := middleware.NewCSPMiddleware(middleware.CSPMiddlewareConfig{
			Enabled:       true,
			DefaultPolicy: csp.StrictPolicy(),
			PathPolicies: map[string]*csp.CSPBuilder{
				"/swagger/": csp.SwaggerUIPolicy(),
			},
			ReportOnly: cspConfig.ReportOnly,
		})
		cspMiddleware = cspMW.Middleware()
		logger.Info("CSP enabled",
			slog.Bool("report_only", cspConfig.ReportOnly))
	} else {
		// No-op middleware if CSP is disabled
		cspMiddleware = func(next http.Handler) http.Handler {
			return next
		}
		logger.Warn("CSP is disabled")
	}

	// Build middleware chain (applied in reverse order, innermost to outermost)
	middlewareChain := handler

	middlewareChain = cspMiddleware(middlewareChain)
	middlewareChain = hhttp.LimitRequestBody(1 << 20)(middlewareChain) // 1MB limit
	middlewareChain = hhttp.Logging(logger)(middlewareChain)
	middlewareChain = hhttp.Recover(logger)(middlewareChain)
	middlewareChain = requestid.Middleware(middlewareChain)
	middlewareChain = middleware.CORS(*corsConfig)(middlewareChain)

	return middlewareChain
}

// startRateLimiterCleanup periodically evicts expired entries from the
// endpoint rate limiters to prevent unbounded memory growth.
func startRateLimiterCleanup(ctx context.Context, limiters []*middleware.RateLimiter, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for _, rl := range limiters {
				rl.CleanupExpired()
			}
		}
	}
}

// runServer starts the HTTP server and handles graceful shutdown.
func runServer(logger *slog.Logger, components *ServerComponents, version string) {
	// Create a context for background goroutines
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Start background cleanup for endpoint rate limiters
	go startRateLimiterCleanup(ctx, components.RateLimiters, 5*time.Minute)

	// Error channel for coordinated shutdown when the server fails.
	serverErrCh := make(chan error, 1)

	// Start HTTP server
	srv := &http.Server{
		Addr:              ":8080",
		Handler:           components.Handler,
		ReadHeaderTimeout: 10 * time.Second, // Prevent Slowloris attacks
		BaseContext: func(_ net.Listener) context.Context {
			return ctx
		},
	}

	go func() {
		logger.Info("HTTP server starting",
			slog.String("addr", ":8080"),
			slog.String("version", version))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("HTTP server failed", slog.Any("error", err))
			serverErrCh <- err
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

	// Wait for shutdown signal or server error
	select {
	case <-quit:
		logger.Info("shutting down server...")
	case err := <-serverErrCh:
		logger.Error("server startup failed, initiating shutdown", slog.Any("error", err))
	}

	// Cancel background goroutines
	cancel()

	// Shutdown HTTP server with timeout
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("HTTP server shutdown failed", slog.Any("error", err))
	}
	logger.Info("HTTP server stopped")
}
