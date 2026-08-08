// Package observability configures vendor-neutral OpenTelemetry telemetry for htmlservd.
package observability

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	apilog "go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/log/global"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdkresource "go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

const (
	otelEndpointEnv     = "OTEL_EXPORTER_OTLP_ENDPOINT"
	otelProtocolEnv     = "OTEL_EXPORTER_OTLP_PROTOCOL"
	otelProtocolHTTP    = "http/protobuf"
	instrumentationName = "github.com/benedict2310/htmlctl/htmlservd"
)

type config struct {
	Enabled       bool
	Endpoint      string
	TraceEndpoint string
	LogEndpoint   string
	MetricEndpoint string
	Protocol      string
}

// Configure installs trace and log providers when OTEL_EXPORTER_OTLP_ENDPOINT
// is configured. Exporters obtain headers and other standard OTEL_* settings
// directly from their environment; this package never reads or logs them.
func Configure(ctx context.Context) (shutdown func(context.Context) error, enabled bool, err error) {
	shutdown = func(context.Context) error { return nil }
	cfg, err := loadConfig()
	if err != nil || !cfg.Enabled {
		return shutdown, false, err
	}

	resource, err := newResource(ctx)
	if err != nil {
		return shutdown, false, err
	}

	traceOptions := []sdktrace.TracerProviderOption{sdktrace.WithResource(resource)}
	if cfg.TraceEndpoint != "" {
		traceExporter, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(cfg.TraceEndpoint))
		if err != nil {
			return shutdown, false, fmt.Errorf("create OTLP HTTP trace exporter: %w", err)
		}
		traceOptions = append(traceOptions, sdktrace.WithBatcher(traceExporter))
	}
	logOptions := []sdklog.LoggerProviderOption{sdklog.WithResource(resource)}
	if cfg.LogEndpoint != "" {
		logExporter, err := otlploghttp.New(ctx, otlploghttp.WithEndpointURL(cfg.LogEndpoint))
		if err != nil {
			return shutdown, false, fmt.Errorf("create OTLP HTTP log exporter: %w", err)
		}
		logOptions = append(logOptions, sdklog.WithProcessor(sdklog.NewBatchProcessor(logExporter)))
	}
	traceProvider := sdktrace.NewTracerProvider(traceOptions...)
	logProvider := sdklog.NewLoggerProvider(logOptions...)
	metricExporter, err := otlpmetrichttp.New(ctx, otlpmetrichttp.WithEndpointURL(cfg.MetricEndpoint))
	if err != nil {
		return shutdown, false, fmt.Errorf("create OTLP HTTP metric exporter: %w", err)
	}
	meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithResource(resource), sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metricExporter)))
	otel.SetTracerProvider(traceProvider)
	otel.SetMeterProvider(meterProvider)
	global.SetLoggerProvider(logProvider)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{}, propagation.Baggage{},
	))

	return func(ctx context.Context) error {
		return errors.Join(traceProvider.Shutdown(ctx), logProvider.Shutdown(ctx), meterProvider.Shutdown(ctx))
	}, true, nil
}

func loadConfig() (config, error) {
	endpoint, err := validateEndpoint(otelEndpointEnv)
	if err != nil {
		return config{}, err
	}
	traceEndpoint, err := validateEndpoint("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT")
	if err != nil {
		return config{}, err
	}
	metricEndpoint, err := validateEndpoint("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT")
	if err != nil {
		return config{}, err
	}
	logEndpoint, err := validateEndpoint("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT")
	if err != nil {
		return config{}, err
	}
	if traceEndpoint == "" {
		traceEndpoint = signalEndpoint(endpoint, "traces")
	}
	if logEndpoint == "" {
		logEndpoint = signalEndpoint(endpoint, "logs")
	}
	if metricEndpoint == "" {
		metricEndpoint = signalEndpoint(endpoint, "metrics")
	}
	if traceEndpoint == "" && logEndpoint == "" {
		return config{}, nil
	}
	protocol := strings.TrimSpace(os.Getenv(otelProtocolEnv))
	for _, name := range []string{otelProtocolEnv, "OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "OTEL_EXPORTER_OTLP_LOGS_PROTOCOL"} {
		if err := validateHTTPProtocol(name); err != nil {
			return config{}, err
		}
	}
	return config{Enabled: true, Endpoint: endpoint, TraceEndpoint: traceEndpoint, LogEndpoint: logEndpoint, MetricEndpoint: metricEndpoint, Protocol: protocol}, nil
}

// signalEndpoint follows the OTLP environment-variable specification: the
// generic endpoint is a base URL, while signal-specific endpoints are complete URLs.
func signalEndpoint(endpoint, signal string) string {
	if endpoint == "" {
		return ""
	}
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return endpoint
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + "/v1/" + signal
	return parsed.String()
}

func validateHTTPProtocol(name string) error {
	protocol := strings.TrimSpace(os.Getenv(name))
	if protocol != "" && protocol != otelProtocolHTTP {
		return fmt.Errorf("%s must be %q when using the OTLP HTTP exporter, got %q", name, otelProtocolHTTP, protocol)
	}
	return nil
}

func validateEndpoint(name string) (string, error) {
	endpoint := strings.TrimSpace(os.Getenv(name))
	if endpoint == "" {
		return "", nil
	}
	parsed, err := url.ParseRequestURI(endpoint)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.User != nil {
		return "", fmt.Errorf("%s must be an absolute http(s) URL", name)
	}
	return endpoint, nil
}

// newResource uses standard SDK resource detectors. OTEL_SERVICE_NAME and
// OTEL_RESOURCE_ATTRIBUTES are merged by the SDK without app-specific values.
func newResource(context.Context) (*sdkresource.Resource, error) {
	return sdkresource.Default(), nil
}

// Handler uses the official HTTP instrumentation and suppresses probe traffic.
func Handler(next http.Handler) http.Handler {
	if next == nil {
		next = http.DefaultServeMux
	}
	return otelhttp.NewHandler(next, "http.server",
		otelhttp.WithTracerProvider(otel.GetTracerProvider()),
		otelhttp.WithFilter(func(r *http.Request) bool {
			return r.URL.Path != "/healthz" && r.URL.Path != "/readyz"
		}),
		otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
			return r.Method + " " + routePath(r.URL.Path)
		}),
	)
}

func routePath(path string) string {
	switch {
	case path == "/version", path == "/collect/v1/events", path == "/api/v1/websites":
		return path
	case strings.HasPrefix(path, "/api/v1/websites/"):
		return "/api/v1/websites/*"
	case path == "/api/v1/domains" || strings.HasPrefix(path, "/api/v1/domains/"):
		return "/api/v1/domains/*"
	case path == "" || path == "/":
		return "/"
	default:
		return "/*"
	}
}

// SlogHandler uses the configured global OpenTelemetry logger provider. The
// default provider is a no-op, so it is safe when telemetry is disabled.
func SlogHandler(next slog.Handler) slog.Handler {
	return NewSlogHandler(next, global.GetLoggerProvider().Logger(instrumentationName))
}

// NewSlogHandler mirrors records to next and sends the same structured records
// to OpenTelemetry. It is exported to allow focused provider-injected tests.
func NewSlogHandler(next slog.Handler, logger apilog.Logger) slog.Handler {
	if next == nil {
		next = slog.NewTextHandler(os.Stderr, nil)
	}
	return &slogHandler{next: next, logger: logger}
}

type slogHandler struct {
	next   slog.Handler
	logger apilog.Logger
}

func (h *slogHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}
func (h *slogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &slogHandler{next: h.next.WithAttrs(attrs), logger: h.logger}
}
func (h *slogHandler) WithGroup(name string) slog.Handler {
	return &slogHandler{next: h.next.WithGroup(name), logger: h.logger}
}
func (h *slogHandler) Handle(ctx context.Context, record slog.Record) error {
	if err := h.next.Handle(ctx, record); err != nil {
		return err
	}
	if h.logger == nil {
		return nil
	}
	var out apilog.Record
	out.SetTimestamp(record.Time)
	out.SetObservedTimestamp(time.Now())
	out.SetSeverity(slogSeverity(record.Level))
	out.SetSeverityText(record.Level.String())
	out.SetBody(apilog.StringValue(record.Message))
	record.Attrs(func(attr slog.Attr) bool {
		addSlogAttr(&out, "", attr)
		return true
	})
	h.logger.Emit(ctx, out)
	return nil
}

func addSlogAttr(record *apilog.Record, prefix string, attr slog.Attr) {
	attr.Value = attr.Value.Resolve()
	key := attr.Key
	if prefix != "" {
		key = prefix + "." + key
	}
	if attr.Value.Kind() == slog.KindGroup {
		for _, child := range attr.Value.Group() {
			addSlogAttr(record, key, child)
		}
		return
	}
	switch attr.Value.Kind() {
	case slog.KindBool:
		record.AddAttributes(apilog.Bool(key, attr.Value.Bool()))
	case slog.KindInt64:
		record.AddAttributes(apilog.Int64(key, attr.Value.Int64()))
	case slog.KindUint64:
		record.AddAttributes(apilog.String(key, fmt.Sprint(attr.Value.Uint64())))
	case slog.KindFloat64:
		record.AddAttributes(apilog.Float64(key, attr.Value.Float64()))
	case slog.KindString:
		record.AddAttributes(apilog.String(key, attr.Value.String()))
	case slog.KindTime:
		record.AddAttributes(apilog.String(key, attr.Value.Time().Format(time.RFC3339Nano)))
	case slog.KindDuration:
		record.AddAttributes(apilog.String(key, attr.Value.Duration().String()))
	default:
		record.AddAttributes(apilog.String(key, fmt.Sprint(attr.Value.Any())))
	}
}

func slogSeverity(level slog.Level) apilog.Severity {
	switch {
	case level <= slog.LevelDebug:
		return apilog.SeverityDebug
	case level < slog.LevelWarn:
		return apilog.SeverityInfo
	case level < slog.LevelError:
		return apilog.SeverityWarn
	default:
		return apilog.SeverityError
	}
}

func ShutdownWithTimeout(ctx context.Context, shutdown func(context.Context) error, timeout time.Duration) error {
	if shutdown == nil {
		return nil
	}
	if timeout <= 0 {
		return shutdown(ctx)
	}
	shutdownCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := shutdown(shutdownCtx); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}
