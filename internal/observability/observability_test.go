package observability

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	apilog "go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkresource "go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func TestLoadConfigAcceptsHTTPProtobuf(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "https://ingress.example.test")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
	t.Setenv("OTEL_SERVICE_NAME", "htmlservd")

	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}
	if !cfg.Enabled || cfg.Protocol != "http/protobuf" || cfg.Endpoint != "https://ingress.example.test" {
		t.Fatalf("unexpected config: %#v", cfg)
	}
}

func TestLoadConfigAppendsSignalPathsToGenericEndpoint(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "https://ingress.example.test/base")

	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}
	if got, want := cfg.TraceEndpoint, "https://ingress.example.test/base/v1/traces"; got != want {
		t.Fatalf("TraceEndpoint = %q, want %q", got, want)
	}
	if got, want := cfg.LogEndpoint, "https://ingress.example.test/base/v1/logs"; got != want {
		t.Fatalf("LogEndpoint = %q, want %q", got, want)
	}
	if got, want := cfg.MetricEndpoint, "https://ingress.example.test/base/v1/metrics"; got != want {
		t.Fatalf("MetricEndpoint = %q, want %q", got, want)
	}
}

func TestLoadConfigSupportsSignalSpecificEndpoints(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "https://traces.example.test")
	t.Setenv("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", "https://logs.example.test")

	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}
	if !cfg.Enabled || cfg.TraceEndpoint != "https://traces.example.test" || cfg.LogEndpoint != "https://logs.example.test" {
		t.Fatalf("signal-specific endpoints were not enabled: %#v", cfg)
	}
}

func TestLoadConfigRejectsUnsupportedProtocolWithVendorNeutralError(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "https://ingress.example.test")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "grpc")

	_, err := loadConfig()
	if err == nil {
		t.Fatal("expected unsupported protocol error")
	}
	if !strings.Contains(err.Error(), "OTEL_EXPORTER_OTLP_PROTOCOL") || strings.Contains(strings.ToLower(err.Error()), "bluebox") {
		t.Fatalf("error is not vendor-neutral: %v", err)
	}
}

func TestLoadConfigRejectsMalformedEndpointWithoutLeakingHeaders(t *testing.T) {
	const token = "do-not-leak-this-token"
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", ":// malformed")
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=Bearer "+token)

	_, err := loadConfig()
	if err == nil {
		t.Fatal("expected malformed endpoint error")
	}
	if strings.Contains(err.Error(), token) || strings.Contains(strings.ToLower(err.Error()), "bluebox") {
		t.Fatalf("error leaks sensitive or vendor-specific content: %v", err)
	}
	if !strings.Contains(err.Error(), "OTEL_EXPORTER_OTLP_ENDPOINT") {
		t.Fatalf("error should identify the invalid setting: %v", err)
	}
}

func TestLoadConfigRejectsMalformedSignalEndpointWithoutLeakingHeaders(t *testing.T) {
	const token = "do-not-leak-this-token"
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "not a URL")
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=Bearer "+token)

	_, err := loadConfig()
	if err == nil {
		t.Fatal("expected malformed trace endpoint error")
	}
	if strings.Contains(err.Error(), token) || !strings.Contains(err.Error(), "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") {
		t.Fatalf("unsafe signal endpoint error: %v", err)
	}
}

func TestResourceUsesStandardServiceAndDeploymentEnvironment(t *testing.T) {
	t.Setenv("OTEL_SERVICE_NAME", "futurelab-site")
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "deployment.environment.name=production")

	res, err := newResource(context.Background())
	if err != nil {
		t.Fatalf("newResource() error = %v", err)
	}
	attrs := attrsByKey(res.Attributes())
	if got := attrs["service.name"].AsString(); got != "futurelab-site" {
		t.Fatalf("service.name = %q, want futurelab-site", got)
	}
	if got := attrs["deployment.environment.name"].AsString(); got != "production" {
		t.Fatalf("deployment.environment.name = %q, want production", got)
	}
}

func TestConfigureDisabledWithoutEndpoint(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", "")

	shutdown, enabled, err := Configure(context.Background())
	if err != nil {
		t.Fatalf("Configure() error = %v", err)
	}
	if enabled {
		t.Fatal("Configure() enabled telemetry without an endpoint")
	}
	if shutdown == nil {
		t.Fatal("Configure() returned nil shutdown function")
	}
}

func TestHandlerEmitsServerSpanAndContinuesTraceContext(t *testing.T) {
	provider, recorder := traceProvider(t)
	defer func() { _ = provider.Shutdown(context.Background()) }()

	parentTraceID := trace.TraceID{1}
	parentSpanID := trace.SpanID{2}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/websites/futurelab/releases", nil)
	req = req.WithContext(trace.ContextWithRemoteSpanContext(req.Context(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: parentTraceID, SpanID: parentSpanID, Remote: true, TraceFlags: trace.FlagsSampled,
	})))
	Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})).ServeHTTP(httptest.NewRecorder(), req)

	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("ended spans = %d, want 1", len(spans))
	}
	span := spans[0]
	if span.SpanContext().TraceID() != parentTraceID || span.Parent().SpanID() != parentSpanID {
		t.Fatalf("span did not continue incoming context: trace=%s parent=%s", span.SpanContext().TraceID(), span.Parent().SpanID())
	}
	attrs := attrsByKey(span.Attributes())
	if attrs["http.request.method"].AsString() != http.MethodGet || attrs["http.response.status_code"].AsInt64() != http.StatusNoContent {
		t.Fatalf("missing HTTP semantic attributes: %v", span.Attributes())
	}
}

func TestHandlerMarksServerErrors(t *testing.T) {
	provider, recorder := traceProvider(t)
	defer func() { _ = provider.Shutdown(context.Background()) }()

	Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/websites", nil))

	spans := recorder.Ended()
	if len(spans) != 1 || spans[0].Status().Code != codes.Error {
		t.Fatalf("span status = %#v, want error", spans)
	}
}

func TestHandlerExcludesHealthEndpoints(t *testing.T) {
	provider, recorder := traceProvider(t)
	defer func() { _ = provider.Shutdown(context.Background()) }()

	Handler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if got := len(recorder.Ended()); got != 0 {
		t.Fatalf("health request created %d spans, want none", got)
	}
}

func TestSlogHandlerExportsStructuredRecordWithTraceCorrelation(t *testing.T) {
	exporter := &recordingLogExporter{}
	provider := sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewSimpleProcessor(exporter)))
	defer func() { _ = provider.Shutdown(context.Background()) }()

	traceID := trace.TraceID{4}
	spanID := trace.SpanID{5}
	ctx := trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled}))
	var local strings.Builder
	logger := slog.New(NewSlogHandler(slog.NewJSONHandler(&local, nil), provider.Logger("htmlservd")))
	logger.InfoContext(ctx, "release activated", "website", "futurelab", "release", 7)

	if local.Len() == 0 {
		t.Fatal("normal structured log was not retained")
	}
	records := exporter.Records()
	if len(records) != 1 {
		t.Fatalf("exported records = %d, want 1", len(records))
	}
	record := records[0]
	if record.Body().AsString() != "release activated" || record.Severity() != apilog.SeverityInfo {
		t.Fatalf("unexpected log record: %#v", record)
	}
	if record.TraceID() != traceID || record.SpanID() != spanID {
		t.Fatalf("log correlation = %s/%s, want %s/%s", record.TraceID(), record.SpanID(), traceID, spanID)
	}
	attrs := logAttrsByKey(record)
	if attrs["website"].AsString() != "futurelab" || attrs["release"].AsInt64() != 7 {
		t.Fatalf("structured attributes missing")
	}
}

func TestShutdownWithTimeoutInvokesShutdown(t *testing.T) {
	called := false
	if err := ShutdownWithTimeout(context.Background(), func(context.Context) error { called = true; return nil }, time.Second); err != nil {
		t.Fatalf("ShutdownWithTimeout() error = %v", err)
	}
	if !called {
		t.Fatal("shutdown callback was not invoked")
	}
}

func traceProvider(t *testing.T) (*sdktrace.TracerProvider, *tracetest.SpanRecorder) {
	t.Helper()
	previous := otel.GetTracerProvider()
	t.Cleanup(func() { otel.SetTracerProvider(previous) })
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	otel.SetTracerProvider(provider)
	return provider, recorder
}

func logAttrsByKey(record sdklog.Record) map[string]apilog.Value {
	out := make(map[string]apilog.Value, record.AttributesLen())
	record.WalkAttributes(func(attr apilog.KeyValue) bool {
		out[attr.Key] = attr.Value
		return true
	})
	return out
}

func attrsByKey(attrs []attribute.KeyValue) map[string]attribute.Value {
	out := make(map[string]attribute.Value, len(attrs))
	for _, attr := range attrs {
		out[string(attr.Key)] = attr.Value
	}
	return out
}

type recordingLogExporter struct {
	mu      sync.Mutex
	records []sdklog.Record
}

func (e *recordingLogExporter) Export(_ context.Context, records []sdklog.Record) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, record := range records {
		e.records = append(e.records, record.Clone())
	}
	return nil
}
func (e *recordingLogExporter) Shutdown(context.Context) error   { return nil }
func (e *recordingLogExporter) ForceFlush(context.Context) error { return nil }
func (e *recordingLogExporter) Records() []sdklog.Record {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]sdklog.Record(nil), e.records...)
}

var _ sdklog.Exporter = (*recordingLogExporter)(nil)
var _ = sdkresource.Empty
