// Package observability assembles the OTel GenAI trace pipeline (doc/54).
// Missing credentials = no-op: local dev and unit tests never touch the network.
package observability

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.24.0"
	"go.opentelemetry.io/otel/trace"
)

const (
	captureEnv  = "OTEL_INSTRUMENTATION_GENAI_CAPTURE_CONTENT"
	serviceName = "yktako"
	appKeyEnv   = "TAKO_APMPLUS_APP_KEY"
	endpointEnv = "TAKO_APMPLUS_ENDPOINT"
	// 火山云 APMPlus（应用性能监控全栈版）OTLP/gRPC 采集端点，明文 4317；
	// 鉴权只靠一个 AppKey 请求头（2026-12-03 实测可达）。
	defaultEndpoint = "apmplus-cn-beijing.volces.com:4317"
	appKeyHeader    = "X-ByteAPM-AppKey"
)

var (
	mu       sync.RWMutex
	provider *sdktrace.TracerProvider
	enabled  bool
	capture  bool
)

// Setup builds the tracer provider. It never fails startup: a broken exporter or
// missing credentials only disable tracing. Must be called once before workers start.
func Setup(ctx context.Context) {
	appKey := strings.TrimSpace(os.Getenv(appKeyEnv))
	endpoint := strings.TrimSpace(os.Getenv(endpointEnv))
	if endpoint == "" {
		endpoint = defaultEndpoint
	}
	capture = parseCapture(os.Getenv(captureEnv))

	mu.Lock()
	defer mu.Unlock()

	var opts []sdktrace.TracerProviderOption
	apmplusOn := false
	if appKey != "" {
		exp, err := newAPMPlusExporter(ctx, endpoint, appKey)
		if err != nil {
			log.Printf("trace: apmplus exporter disabled: %v", err)
		} else {
			opts = append(opts, sdktrace.WithBatcher(exp))
			apmplusOn = true
		}
	}
	if len(opts) == 0 {
		enabled = false
		provider = nil
		log.Printf("trace: disabled (TAKO_APMPLUS_APP_KEY 未配置)")
		log.Printf("trace content: %s", onOff(capture))
		return
	}
	host, _ := os.Hostname()
	res, err := resource.New(ctx, resource.WithAttributes(
		semconv.ServiceName(serviceName),
		semconv.ServiceInstanceID(fmt.Sprintf("%s:%d", host, os.Getpid())),
		// APMPlus AI 应用标记（eino-ext/callbacks/apmplus 官方约定，doc/54 §2.7）：
		// 没有它该服务不进 AI 应用监控的视图。
		attribute.String("apmplus.business_type", "gen_ai"),
	))
	if err != nil {
		res = resource.Default()
	}
	opts = append(opts, sdktrace.WithResource(res))
	provider = sdktrace.NewTracerProvider(opts...)
	otel.SetTracerProvider(provider)
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		log.Printf("trace export: %v", err)
	}))
	enabled = true
	log.Printf("trace: enabled (apmplus=%s endpoint=%s)", onOff(apmplusOn), endpoint)
	log.Printf("trace content: %s", onOff(capture))
}

// newAPMPlusExporter 走火山云 APMPlus 的 OTLP/gRPC：明文 4317，鉴权只有 AppKey 头。
func newAPMPlusExporter(ctx context.Context, endpoint, appKey string) (sdktrace.SpanExporter, error) {
	return otlptracegrpc.New(ctx,
		otlptracegrpc.WithEndpoint(endpoint),
		otlptracegrpc.WithHeaders(map[string]string{appKeyHeader: appKey}),
		otlptracegrpc.WithInsecure(),
	)
}

// Ready reports whether an exporter is configured.
func Ready() bool {
	mu.RLock()
	defer mu.RUnlock()
	return enabled
}

// CaptureContent reports whether user/model content may be written onto spans.
// Unset or unknown values fall back to NO_CONTENT per the OTel GenAI spec.
func CaptureContent() bool {
	mu.RLock()
	defer mu.RUnlock()
	return capture
}

// Tracer returns the global tracer. When Setup disabled the pipeline this is the
// no-op tracer, so callers never branch on Ready just to start a span.
func Tracer() trace.Tracer {
	return otel.Tracer(serviceName)
}

// ForceFlush exports buffered spans. Safe to call when tracing is disabled.
func ForceFlush(ctx context.Context) error {
	mu.RLock()
	p := provider
	mu.RUnlock()
	if p == nil {
		return nil
	}
	return p.ForceFlush(ctx)
}

func parseCapture(raw string) bool {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "SPAN_ONLY", "SPAN_AND_EVENT":
		return true
	default:
		// NO_CONTENT, EVENT_ONLY (we emit no events), unset and unknown values.
		return false
	}
}

func onOff(v bool) string {
	if v {
		return "on"
	}
	return "off"
}
