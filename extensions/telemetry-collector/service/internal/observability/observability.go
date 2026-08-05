package observability

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	sdkresource "go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

const (
	otelEndpointEnv    = "OTEL_EXPORTER_OTLP_ENDPOINT"
	otelProtocolEnv    = "OTEL_EXPORTER_OTLP_PROTOCOL"
	otelServiceNameEnv = "OTEL_SERVICE_NAME"
	otelProtocolHTTP   = "http/protobuf"
)

func Configure(ctx context.Context) (shutdown func(context.Context) error, enabled bool, err error) {
	shutdown = func(context.Context) error { return nil }

	endpoint := strings.TrimSpace(os.Getenv(otelEndpointEnv))
	if endpoint == "" {
		return shutdown, false, nil
	}
	if strings.TrimSpace(os.Getenv(otelServiceNameEnv)) == "" {
		return shutdown, false, fmt.Errorf("%s is required when %s is configured", otelServiceNameEnv, otelEndpointEnv)
	}
	protocol := strings.TrimSpace(os.Getenv(otelProtocolEnv))
	if protocol != otelProtocolHTTP {
		return shutdown, false, fmt.Errorf("%s must be %q for Bluebox direct OTLP ingest, got %q", otelProtocolEnv, otelProtocolHTTP, protocol)
	}

	exporter, err := otlptracehttp.New(ctx)
	if err != nil {
		return shutdown, false, fmt.Errorf("create OTLP HTTP trace exporter: %w", err)
	}
	resource, err := sdkresource.New(ctx,
		sdkresource.WithFromEnv(),
		sdkresource.WithTelemetrySDK(),
	)
	if err != nil {
		return shutdown, false, fmt.Errorf("create OTel resource: %w", err)
	}
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithResource(resource),
		sdktrace.WithBatcher(exporter),
	)
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))
	return provider.Shutdown, true, nil
}

func Handler(next http.Handler) http.Handler {
	if next == nil {
		next = http.DefaultServeMux
	}
	tracer := otel.Tracer("github.com/benedict2310/htmlctl/extensions/telemetry-collector")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := routePath(r.URL.Path)
		ctx, span := tracer.Start(r.Context(), r.Method+" "+route,
			trace.WithSpanKind(trace.SpanKindServer),
			trace.WithAttributes(
				attribute.String("http.request.method", r.Method),
				attribute.String("url.path", route),
			),
		)
		defer span.End()

		rw := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rw, r.WithContext(ctx))

		span.SetAttributes(attribute.Int("http.response.status_code", rw.status))
		if rw.status >= http.StatusInternalServerError {
			span.SetStatus(codes.Error, http.StatusText(rw.status))
		}
	})
}

func routePath(path string) string {
	switch {
	case path == "/healthz":
		return "/healthz"
	case path == "/site-telemetry/v1/events":
		return "/site-telemetry/v1/events"
	case path == "/site-telemetry" || strings.HasPrefix(path, "/site-telemetry/"):
		return "/site-telemetry/*"
	case path == "" || path == "/":
		return "/"
	default:
		return "/*"
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (r *statusRecorder) WriteHeader(status int) {
	if r.wroteHeader {
		return
	}
	r.wroteHeader = true
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(data []byte) (int, error) {
	if !r.wroteHeader {
		r.wroteHeader = true
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(data)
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
