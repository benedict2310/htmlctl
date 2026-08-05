package server

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	domainpkg "github.com/benedict2310/htmlctl/internal/domain"
	"gopkg.in/yaml.v3"
)

const (
	DefaultBindAddr      = "127.0.0.1"
	DefaultPort          = 9400
	DefaultDataDir       = "/var/lib/htmlservd"
	DefaultLogLevel      = "info"
	DefaultCaddyfilePath = "/etc/caddy/Caddyfile"
	DefaultCaddyBinary   = "caddy"

	DefaultTelemetryMaxBodyBytes  = 64 * 1024
	DefaultTelemetryMaxEvents     = 50
	DefaultTelemetryRetentionDays = 90
	DefaultPreviewTTLHours        = 72
	DefaultPreviewMaxTTLHours     = 720
	maxPreviewBaseDomainLength    = 253 - (previewHostnameTokenLen + 2 + previewHostnameLabelPart + 2 + previewHostnameLabelPart + 1)
)

type Config struct {
	BindAddr              string          `yaml:"bind"`
	Port                  int             `yaml:"port"`
	DataDir               string          `yaml:"dataDir"`
	LogLevel              string          `yaml:"logLevel"`
	DBPath                string          `yaml:"dbPath"`
	DBWAL                 bool            `yaml:"dbWAL"`
	CaddyfilePath         string          `yaml:"caddyfilePath"`
	CaddyBinaryPath       string          `yaml:"caddyBinaryPath"`
	CaddyConfigBackupPath string          `yaml:"caddyConfigBackupPath"`
	CaddyAutoHTTPS        bool            `yaml:"caddyAutoHTTPS"`
	CaddyAccessLogPath    string          `yaml:"caddyAccessLogPath"`
	APIToken              string          `yaml:"apiToken,omitempty"`
	API                   APIConfig       `yaml:"api,omitempty"`
	Telemetry             TelemetryConfig `yaml:"telemetry,omitempty"`
	Preview               PreviewConfig   `yaml:"preview,omitempty"`
}

type APIConfig struct {
	Token string `yaml:"token,omitempty"`
}

type TelemetryConfig struct {
	Enabled       bool `yaml:"enabled"`
	MaxBodyBytes  int  `yaml:"maxBodyBytes"`
	MaxEvents     int  `yaml:"maxEvents"`
	RetentionDays int  `yaml:"retentionDays"`
}

type PreviewConfig struct {
	Enabled         bool   `yaml:"enabled"`
	BaseDomain      string `yaml:"baseDomain"`
	DefaultTTLHours int    `yaml:"defaultTTLHours"`
	MaxTTLHours     int    `yaml:"maxTTLHours"`
}

func DefaultConfig() Config {
	return Config{
		BindAddr:              DefaultBindAddr,
		Port:                  DefaultPort,
		DataDir:               DefaultDataDir,
		LogLevel:              DefaultLogLevel,
		DBPath:                "",
		DBWAL:                 true,
		CaddyfilePath:         DefaultCaddyfilePath,
		CaddyBinaryPath:       DefaultCaddyBinary,
		CaddyConfigBackupPath: "",
		CaddyAutoHTTPS:        true,
		CaddyAccessLogPath:    "",
		APIToken:              "",
		API:                   APIConfig{},
		Telemetry: TelemetryConfig{
			Enabled:       false,
			MaxBodyBytes:  DefaultTelemetryMaxBodyBytes,
			MaxEvents:     DefaultTelemetryMaxEvents,
			RetentionDays: DefaultTelemetryRetentionDays,
		},
		Preview: PreviewConfig{
			Enabled:         false,
			BaseDomain:      "",
			DefaultTTLHours: DefaultPreviewTTLHours,
			MaxTTLHours:     DefaultPreviewMaxTTLHours,
		},
	}
}

func LoadConfig(configPath string) (Config, error) {
	cfg := DefaultConfig()

	if strings.TrimSpace(configPath) != "" {
		b, err := os.ReadFile(configPath)
		if err != nil {
			return cfg, fmt.Errorf("read config file %s: %w", configPath, err)
		}
		if err := yaml.Unmarshal(b, &cfg); err != nil {
			return cfg, fmt.Errorf("parse config file %s: %w", configPath, err)
		}
	}
	cfg.APIToken = strings.TrimSpace(cfg.APIToken)
	cfg.API.Token = strings.TrimSpace(cfg.API.Token)
	if cfg.APIToken == "" {
		cfg.APIToken = cfg.API.Token
	}
	if cfg.API.Token == "" {
		cfg.API.Token = cfg.APIToken
	}

	if v := strings.TrimSpace(os.Getenv("HTMLSERVD_BIND")); v != "" {
		cfg.BindAddr = v
	}
	if v := strings.TrimSpace(os.Getenv("HTMLSERVD_PORT")); v != "" {
		port, err := strconv.Atoi(v)
		if err != nil {
			return cfg, fmt.Errorf("parse HTMLSERVD_PORT=%q: %w", v, err)
		}
		cfg.Port = port
	}
	if v := strings.TrimSpace(os.Getenv("HTMLSERVD_DATA_DIR")); v != "" {
		cfg.DataDir = v
	}
	if v := strings.TrimSpace(os.Getenv("HTMLSERVD_LOG_LEVEL")); v != "" {
		cfg.LogLevel = strings.ToLower(v)
	}
	if v := strings.TrimSpace(os.Getenv("HTMLSERVD_DB_PATH")); v != "" {
		cfg.DBPath = v
	}
	if v := strings.TrimSpace(os.Getenv("HTMLSERVD_DB_WAL")); v != "" {
		parsed, err := strconv.ParseBool(v)
		if err != nil {
			return cfg, fmt.Errorf("parse HTMLSERVD_DB_WAL=%q: %w", v, err)
		}
		cfg.DBWAL = parsed
	}
	if v := strings.TrimSpace(os.Getenv("HTMLSERVD_CADDYFILE_PATH")); v != "" {
		cfg.CaddyfilePath = v
	}
	if v := strings.TrimSpace(os.Getenv("HTMLSERVD_CADDY_BINARY")); v != "" {
		cfg.CaddyBinaryPath = v
	}
	if v := strings.TrimSpace(os.Getenv("HTMLSERVD_CADDY_CONFIG_BACKUP")); v != "" {
		cfg.CaddyConfigBackupPath = v
	}
	if v := strings.TrimSpace(os.Getenv("HTMLSERVD_CADDY_AUTO_HTTPS")); v != "" {
		parsed, err := strconv.ParseBool(v)
		if err != nil {
			return cfg, fmt.Errorf("parse HTMLSERVD_CADDY_AUTO_HTTPS=%q: %w", v, err)
		}
		cfg.CaddyAutoHTTPS = parsed
	}
	if v := strings.TrimSpace(os.Getenv("HTMLSERVD_CADDY_ACCESS_LOG_PATH")); v != "" {
		cfg.CaddyAccessLogPath = v
	}
	if v := strings.TrimSpace(os.Getenv("HTMLSERVD_API_TOKEN")); v != "" {
		cfg.APIToken = v
		cfg.API.Token = v
	}
	if v := strings.TrimSpace(os.Getenv("HTMLSERVD_TELEMETRY_ENABLED")); v != "" {
		parsed, err := strconv.ParseBool(v)
		if err != nil {
			return cfg, fmt.Errorf("parse HTMLSERVD_TELEMETRY_ENABLED=%q: %w", v, err)
		}
		cfg.Telemetry.Enabled = parsed
	}
	if v := strings.TrimSpace(os.Getenv("HTMLSERVD_TELEMETRY_MAX_BODY_BYTES")); v != "" {
		parsed, err := strconv.Atoi(v)
		if err != nil {
			return cfg, fmt.Errorf("parse HTMLSERVD_TELEMETRY_MAX_BODY_BYTES=%q: %w", v, err)
		}
		cfg.Telemetry.MaxBodyBytes = parsed
	}
	if v := strings.TrimSpace(os.Getenv("HTMLSERVD_TELEMETRY_MAX_EVENTS")); v != "" {
		parsed, err := strconv.Atoi(v)
		if err != nil {
			return cfg, fmt.Errorf("parse HTMLSERVD_TELEMETRY_MAX_EVENTS=%q: %w", v, err)
		}
		cfg.Telemetry.MaxEvents = parsed
	}
	if v := strings.TrimSpace(os.Getenv("HTMLSERVD_TELEMETRY_RETENTION_DAYS")); v != "" {
		parsed, err := strconv.Atoi(v)
		if err != nil {
			return cfg, fmt.Errorf("parse HTMLSERVD_TELEMETRY_RETENTION_DAYS=%q: %w", v, err)
		}
		cfg.Telemetry.RetentionDays = parsed
	}
	if v := strings.TrimSpace(os.Getenv("HTMLSERVD_PREVIEW_ENABLED")); v != "" {
		parsed, err := strconv.ParseBool(v)
		if err != nil {
			return cfg, fmt.Errorf("parse HTMLSERVD_PREVIEW_ENABLED=%q: %w", v, err)
		}
		cfg.Preview.Enabled = parsed
	}
	if v := strings.TrimSpace(os.Getenv("HTMLSERVD_PREVIEW_BASE_DOMAIN")); v != "" {
		cfg.Preview.BaseDomain = v
	}
	if v := strings.TrimSpace(os.Getenv("HTMLSERVD_PREVIEW_DEFAULT_TTL_HOURS")); v != "" {
		parsed, err := strconv.Atoi(v)
		if err != nil {
			return cfg, fmt.Errorf("parse HTMLSERVD_PREVIEW_DEFAULT_TTL_HOURS=%q: %w", v, err)
		}
		cfg.Preview.DefaultTTLHours = parsed
	}
	if v := strings.TrimSpace(os.Getenv("HTMLSERVD_PREVIEW_MAX_TTL_HOURS")); v != "" {
		parsed, err := strconv.Atoi(v)
		if err != nil {
			return cfg, fmt.Errorf("parse HTMLSERVD_PREVIEW_MAX_TTL_HOURS=%q: %w", v, err)
		}
		cfg.Preview.MaxTTLHours = parsed
	}

	if err := cfg.Validate(); err != nil {
		return cfg, err
	}

	return cfg, nil
}

func (c Config) Validate() error {
	apiToken := strings.TrimSpace(c.APIToken)
	nestedToken := strings.TrimSpace(c.API.Token)
	if strings.TrimSpace(c.BindAddr) == "" {
		return fmt.Errorf("bind address is required")
	}
	if c.Port < 0 || c.Port > 65535 {
		return fmt.Errorf("port must be in range 0..65535")
	}
	if strings.TrimSpace(c.DataDir) == "" {
		return fmt.Errorf("data directory is required")
	}
	if _, err := parseLogLevel(c.LogLevel); err != nil {
		return err
	}
	if apiToken != "" && nestedToken != "" && apiToken != nestedToken {
		return fmt.Errorf("apiToken and api.token must match when both are set")
	}
	if c.Telemetry.Enabled && apiToken == "" && nestedToken == "" {
		return fmt.Errorf("telemetry enabled requires api token")
	}
	if strings.ContainsAny(strings.TrimSpace(c.CaddyAccessLogPath), "\n\r{}") {
		return fmt.Errorf("caddy access log path contains forbidden characters")
	}
	if c.Telemetry.MaxBodyBytes < 0 {
		return fmt.Errorf("telemetry maxBodyBytes must be >= 0")
	}
	if c.Telemetry.MaxEvents < 0 {
		return fmt.Errorf("telemetry maxEvents must be >= 0")
	}
	if c.Telemetry.RetentionDays < 0 {
		return fmt.Errorf("telemetry retentionDays must be >= 0")
	}
	if c.Preview.Enabled {
		normalizedBaseDomain, err := domainpkg.Normalize(c.Preview.BaseDomain)
		if err != nil {
			return fmt.Errorf("preview baseDomain invalid: %w", err)
		}
		if len(normalizedBaseDomain) > maxPreviewBaseDomainLength {
			return fmt.Errorf("preview baseDomain exceeds maximum length of %d characters", maxPreviewBaseDomainLength)
		}
	}
	if c.Preview.DefaultTTLHours < 0 {
		return fmt.Errorf("preview defaultTTLHours must be >= 0")
	}
	if c.Preview.MaxTTLHours < 0 {
		return fmt.Errorf("preview maxTTLHours must be >= 0")
	}
	defaultTTLHours := c.Preview.DefaultTTLHours
	if defaultTTLHours <= 0 {
		defaultTTLHours = DefaultPreviewTTLHours
	}
	maxTTLHours := c.Preview.MaxTTLHours
	if maxTTLHours <= 0 {
		maxTTLHours = DefaultPreviewMaxTTLHours
	}
	if defaultTTLHours > maxTTLHours {
		return fmt.Errorf("preview defaultTTLHours must be <= maxTTLHours")
	}
	return nil
}

func (c Config) EffectiveAPIToken() string {
	if token := strings.TrimSpace(c.APIToken); token != "" {
		return token
	}
	return strings.TrimSpace(c.API.Token)
}

func (c Config) ListenAddr() string {
	return fmt.Sprintf("%s:%d", c.BindAddr, c.Port)
}
