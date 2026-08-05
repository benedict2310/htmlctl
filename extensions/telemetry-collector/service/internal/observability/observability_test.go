package observability

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestConfigureDisabledWithoutEndpoint(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_SERVICE_NAME", "")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "")

	shutdown, enabled, err := Configure(context.Background())
	if err != nil {
		t.Fatalf("Configure() error = %v", err)
	}
	if enabled {
		t.Fatal("expected Configure to be disabled without an OTLP endpoint")
	}
	if shutdown == nil {
		t.Fatal("expected no-op shutdown")
	}
}

func TestConfigureRequiresServiceNameWhenEndpointSet(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "https://example.com/api/v2/otlp")
	t.Setenv("OTEL_SERVICE_NAME", "")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")

	_, enabled, err := Configure(context.Background())
	if err == nil {
		t.Fatal("expected missing OTEL_SERVICE_NAME error")
	}
	if enabled {
		t.Fatal("expected instrumentation to remain disabled on config error")
	}
	if !strings.Contains(err.Error(), "OTEL_SERVICE_NAME") {
		t.Fatalf("expected OTEL_SERVICE_NAME in error, got %v", err)
	}
}

func TestConfigureRequiresHTTPProtobufProtocolWhenEndpointSet(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "https://example.com/api/v2/otlp")
	t.Setenv("OTEL_SERVICE_NAME", "futurelab-site-telemetry")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "")

	_, enabled, err := Configure(context.Background())
	if err == nil {
		t.Fatal("expected missing OTEL_EXPORTER_OTLP_PROTOCOL error")
	}
	if enabled {
		t.Fatal("expected instrumentation to remain disabled on config error")
	}
	if !strings.Contains(err.Error(), "OTEL_EXPORTER_OTLP_PROTOCOL") {
		t.Fatalf("expected OTEL_EXPORTER_OTLP_PROTOCOL in error, got %v", err)
	}
}

func TestConfigureRejectsNonHTTPProtobufProtocol(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "https://example.com/api/v2/otlp")
	t.Setenv("OTEL_SERVICE_NAME", "futurelab-site-telemetry")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "grpc")

	_, enabled, err := Configure(context.Background())
	if err == nil {
		t.Fatal("expected invalid OTEL_EXPORTER_OTLP_PROTOCOL error")
	}
	if enabled {
		t.Fatal("expected instrumentation to remain disabled on config error")
	}
	if !strings.Contains(err.Error(), "OTEL_EXPORTER_OTLP_PROTOCOL") {
		t.Fatalf("expected OTEL_EXPORTER_OTLP_PROTOCOL in error, got %v", err)
	}
}

func TestConfigureExportsTraceToOTLPHTTPReceiver(t *testing.T) {
	previousProvider := otel.GetTracerProvider()
	t.Cleanup(func() { otel.SetTracerProvider(previousProvider) })

	var requests atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/traces" {
			t.Fatalf("unexpected OTLP path: %s", r.URL.Path)
		}
		if got := r.Header.Get("Content-Type"); !strings.Contains(got, "application/x-protobuf") {
			t.Fatalf("unexpected content type: %q", got)
		}
		if got := r.Header.Get("Authorization"); got != "Api-Token <placeholder-token>" {
			t.Fatalf("unexpected authorization header: %q", got)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read OTLP body: %v", err)
		}
		if len(body) == 0 {
			t.Fatal("expected non-empty OTLP body")
		}
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(receiver.Close)

	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", receiver.URL)
	t.Setenv("OTEL_SERVICE_NAME", "futurelab-site-telemetry")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=Api-Token <placeholder-token>")

	shutdown, enabled, err := Configure(context.Background())
	if err != nil {
		t.Fatalf("Configure() error = %v", err)
	}
	if !enabled {
		t.Fatal("expected Configure to enable tracing")
	}

	Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/site-telemetry/v1/events", nil))

	if err := ShutdownWithTimeout(context.Background(), shutdown, 5*time.Second); err != nil {
		t.Fatalf("shutdown exporter: %v", err)
	}
	if requests.Load() == 0 {
		t.Fatal("expected local OTLP receiver to observe an export request")
	}
}

func TestHandlerEmitsSanitizedServerSpan(t *testing.T) {
	previousProvider := otel.GetTracerProvider()
	t.Cleanup(func() { otel.SetTracerProvider(previousProvider) })

	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	otel.SetTracerProvider(provider)

	handler := Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Context() == nil {
			t.Fatal("expected traced request context")
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	req := httptest.NewRequest(http.MethodPost, "/site-telemetry/v1/events?token=secret-token", strings.NewReader(`{"events":[{"name":"page_view","path":"/private"}]}`))
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("expected 1 ended span, got %d", len(spans))
	}
	span := spans[0]
	if span.Name() != "POST /site-telemetry/v1/events" {
		t.Fatalf("unexpected span name %q", span.Name())
	}

	attrs := attrsByKey(span.Attributes())
	if attrs["url.path"].AsString() != "/site-telemetry/v1/events" {
		t.Fatalf("expected sanitized url.path, got %q", attrs["url.path"].AsString())
	}
	if attrs["http.request.method"].AsString() != http.MethodPost {
		t.Fatalf("unexpected method attr: %q", attrs["http.request.method"].AsString())
	}
	if attrs["http.response.status_code"].AsInt64() != http.StatusNoContent {
		t.Fatalf("unexpected status attr: %d", attrs["http.response.status_code"].AsInt64())
	}
	for _, attr := range span.Attributes() {
		value := attr.Value.Emit()
		if strings.Contains(value, "secret-token") || strings.Contains(value, "/private") || strings.Contains(string(attr.Key), "query") {
			t.Fatalf("span leaked path/query/body data in attr %s=%s", attr.Key, value)
		}
	}
}

func attrsByKey(attrs []attribute.KeyValue) map[string]attribute.Value {
	out := make(map[string]attribute.Value, len(attrs))
	for _, attr := range attrs {
		out[string(attr.Key)] = attr.Value
	}
	return out
}
