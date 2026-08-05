package server

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/benedict2310/htmlctl/internal/audit"
	"github.com/benedict2310/htmlctl/internal/blob"
	"github.com/benedict2310/htmlctl/internal/caddy"
	dbpkg "github.com/benedict2310/htmlctl/internal/db"
	"github.com/benedict2310/htmlctl/internal/observability"
)

const shutdownTimeout = 10 * time.Second

type Server struct {
	cfg        Config
	logger     *slog.Logger
	version    string
	dataPaths  DataPaths
	db         *sql.DB
	blobStore  *blob.Store
	listenerMu sync.RWMutex
	listener   net.Listener
	httpServer *http.Server
	errCh      chan error

	telemetryCleanupStop chan struct{}
	telemetryCleanupDone chan struct{}
	previewCleanupStop   chan struct{}
	previewCleanupDone   chan struct{}
	previewReloadMu      sync.Mutex
	previewReloadPending bool

	auditLogger       audit.Logger
	applyLockStripes  [256]sync.Mutex
	domainLockStripes [256]sync.Mutex
	caddyReloader     caddyReloader
}

func New(cfg Config, logger *slog.Logger, version string) (*Server, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if logger == nil {
		logger = slog.Default()
	}
	if version == "" {
		version = "dev"
	}

	srv := &Server{
		cfg:     cfg,
		logger:  logger,
		version: version,
		errCh:   make(chan error, 1),
	}
	apiToken := cfg.EffectiveAPIToken()

	mux := http.NewServeMux()
	registerHealthRoutes(mux, version)
	if cfg.Telemetry.Enabled {
		mux.Handle("/collect/v1/events", authMiddleware(apiToken, logger)(http.HandlerFunc(srv.handleTelemetryIngest)))
	}
	apiMux := http.NewServeMux()
	registerAPIRoutes(apiMux, srv)
	mux.Handle("/api/v1/", authMiddleware(apiToken, logger)(apiMux))
	srv.httpServer = &http.Server{
		Addr:         cfg.ListenAddr(),
		Handler:      observability.Handler(mux),
		ReadTimeout:  60 * time.Second,
		WriteTimeout: 120 * time.Second,
		IdleTimeout:  60 * time.Second,
	}
	return srv, nil
}

func (s *Server) Start() error {
	paths, err := InitDataDir(s.cfg.DataDir)
	if err != nil {
		return err
	}
	s.dataPaths = paths
	s.blobStore = blob.NewStore(paths.BlobsSHA256)

	dbPath := s.cfg.DBPath
	if dbPath == "" {
		dbPath = paths.DBPath
	}
	sqlDB, err := dbpkg.Open(dbpkg.Options{
		Path:          dbPath,
		EnableWAL:     s.cfg.DBWAL,
		BusyTimeoutMS: 5000,
		MaxOpenConns:  5,
		MaxIdleConns:  5,
	})
	if err != nil {
		return err
	}
	if err := dbpkg.RunMigrations(context.Background(), sqlDB); err != nil {
		_ = sqlDB.Close()
		return err
	}
	s.db = sqlDB
	baseAuditLogger, err := audit.NewSQLiteLogger(sqlDB)
	if err != nil {
		_ = s.db.Close()
		s.db = nil
		return fmt.Errorf("initialize audit logger: %w", err)
	}
	s.auditLogger = audit.NewAsyncLogger(baseAuditLogger, 512, func(err error) {
		s.logger.Error("asynchronous audit write failed", "error", err)
	})

	caddyBinaryPath := strings.TrimSpace(s.cfg.CaddyBinaryPath)
	if caddyBinaryPath == "" {
		caddyBinaryPath = DefaultCaddyBinary
	}
	caddyfilePath := strings.TrimSpace(s.cfg.CaddyfilePath)
	if caddyfilePath == "" {
		caddyfilePath = DefaultCaddyfilePath
	}
	reloader, err := caddy.NewReloader(caddyBinaryPath, caddyfilePath, strings.TrimSpace(s.cfg.CaddyConfigBackupPath), s.generateCaddyConfig, nil)
	if err != nil {
		_ = s.db.Close()
		s.db = nil
		return fmt.Errorf("initialize caddy reloader: %w", err)
	}
	s.caddyReloader = reloader

	ln, err := net.Listen("tcp", s.cfg.ListenAddr())
	if err != nil {
		_ = s.db.Close()
		s.db = nil
		return fmt.Errorf("listen on %s: %w", s.cfg.ListenAddr(), err)
	}
	s.listenerMu.Lock()
	s.listener = ln
	s.listenerMu.Unlock()

	if !isLoopbackHost(s.cfg.BindAddr) {
		s.logger.Warn("binding to non-loopback address", "bind", s.cfg.BindAddr)
	}
	if s.cfg.EffectiveAPIToken() == "" {
		s.logger.Warn("API authentication is disabled because no token is configured",
			"hint", "set api.token in config or HTMLSERVD_API_TOKEN")
	}
	if s.cfg.Telemetry.Enabled && !isLoopbackHost(s.cfg.BindAddr) {
		s.logger.Warn("telemetry ingest attribution is only trustworthy when bound to loopback", "bind", s.cfg.BindAddr)
	}
	s.startTelemetryRetentionCleanupLoop()
	s.startPreviewCleanupLoop()

	s.logger.Info("htmlservd starting",
		"listen_addr", ln.Addr().String(),
		"data_dir", s.cfg.DataDir,
		"db_path", dbPath,
		"version", s.version,
	)

	go func() {
		err := s.httpServer.Serve(ln)
		if err != nil && err != http.ErrServerClosed {
			s.errCh <- err
		}
		close(s.errCh)
	}()

	return nil
}

func (s *Server) Run(ctx context.Context) error {
	if err := s.Start(); err != nil {
		return err
	}

	select {
	case err := <-s.errCh:
		if err != nil {
			return fmt.Errorf("http server failed: %w", err)
		}
		return nil
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		return s.Shutdown(shutdownCtx)
	}
}

func (s *Server) Shutdown(ctx context.Context) error {
	s.listenerMu.RLock()
	hasListener := s.listener != nil
	s.listenerMu.RUnlock()

	if !hasListener && s.db == nil {
		return nil
	}

	s.logger.Info("htmlservd shutting down")
	if hasListener {
		if err := s.httpServer.Shutdown(ctx); err != nil {
			return fmt.Errorf("shutdown http server: %w", err)
		}

		if err, ok := <-s.errCh; ok && err != nil {
			return fmt.Errorf("http server failed: %w", err)
		}
		s.listenerMu.Lock()
		s.listener = nil
		s.listenerMu.Unlock()
	}
	if closer, ok := s.auditLogger.(interface{ Close(context.Context) error }); ok {
		if err := closer.Close(ctx); err != nil {
			return fmt.Errorf("close audit logger: %w", err)
		}
	}
	if err := s.stopTelemetryRetentionCleanupLoop(ctx); err != nil {
		return fmt.Errorf("stop telemetry retention loop: %w", err)
	}
	if err := s.stopPreviewCleanupLoop(ctx); err != nil {
		return fmt.Errorf("stop preview cleanup loop: %w", err)
	}
	if s.db != nil {
		if err := s.db.Close(); err != nil {
			return fmt.Errorf("close sqlite db: %w", err)
		}
		s.db = nil
	}
	s.blobStore = nil
	s.auditLogger = nil
	s.caddyReloader = nil
	return nil
}

func (s *Server) Addr() string {
	s.listenerMu.RLock()
	defer s.listenerMu.RUnlock()
	if s.listener == nil {
		return ""
	}
	return s.listener.Addr().String()
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback()
}

func parseLogLevel(level string) (slog.Level, error) {
	switch level {
	case "debug":
		return slog.LevelDebug, nil
	case "info", "":
		return slog.LevelInfo, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return slog.LevelInfo, fmt.Errorf("invalid log level %q (expected debug|info|warn|error)", level)
	}
}

func NewLogger(level string) (*slog.Logger, error) {
	parsed, err := parseLogLevel(level)
	if err != nil {
		return nil, err
	}
	h := slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: parsed})
	return slog.New(observability.SlogHandler(h)), nil
}
