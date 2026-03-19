package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"runtime"
	"strings"
	"time"

	"github.com/DataDog/datadog-go/statsd"
	"gopkg.in/DataDog/dd-trace-go.v1/ddtrace/ext"
	"gopkg.in/DataDog/dd-trace-go.v1/ddtrace/tracer"
)

type contextKey string

const (
	traceIDKey      contextKey = "traceID"
	gcpProjectKey   contextKey = "gcpProject"
	maxSeverityKey  contextKey = "maxSeverity"
)

var severityOrder = map[string]int{
	"DEBUG": 0, "INFO": 1, "WARNING": 2, "ERROR": 3,
}

// TraceIDFromContext extracts the trace ID stored by the logging middleware.
func TraceIDFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(traceIDKey).(string); ok {
		return v
	}
	return ""
}

// GCPProjectFromContext extracts the GCP project ID stored by the logging middleware.
func GCPProjectFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(gcpProjectKey).(string); ok {
		return v
	}
	return ""
}

// EscalateSeverity updates the max severity tracked for the current request.
// The parent request log will use the highest severity seen.
func EscalateSeverity(ctx context.Context, severity string) {
	if p, ok := ctx.Value(maxSeverityKey).(*string); ok && p != nil {
		if severityOrder[severity] > severityOrder[*p] {
			*p = severity
		}
	}
}

func maxSeverityFromContext(ctx context.Context) string {
	if p, ok := ctx.Value(maxSeverityKey).(*string); ok && p != nil {
		return *p
	}
	return "INFO"
}

type loggedResponseData struct {
	status int
	size   int
}

type loggingResponseWriter struct {
	http.ResponseWriter
	responseData *loggedResponseData
}

func (r *loggingResponseWriter) Write(b []byte) (int, error) {
	size, err := r.ResponseWriter.Write(b)
	r.responseData.size += size
	return size, err
}

func (r *loggingResponseWriter) WriteHeader(statusCode int) {
	r.responseData.status = statusCode
	r.ResponseWriter.WriteHeader(statusCode)
}

func getFunctionName(temp any) string {
	strs := strings.Split((runtime.FuncForPC(reflect.ValueOf(temp).Pointer()).Name()), ".")
	return strs[len(strs)-1]
}

func byteCountToString(b int) string {
	const unit = 1000
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "kMG"[exp])
}

type Middleware func(http.Handler) http.Handler

// mergeMiddlewares creates a new middleware that runs the given middlewares in reverse order. The first middleware
// passed will be the "outermost" one
func mergeMiddlewares(middlewares ...Middleware) Middleware {
	return func(h http.Handler) http.Handler {
		for i := len(middlewares) - 1; i >= 0; i-- {
			h = middlewares[i](h)
		}
		return h
	}
}

// withLogging will log every request made to the wrapped endpoint. It will also log
// panics, but won't stop them.
func withLogging(s *statsd.Client, out io.Writer) Middleware {
	gcpProject := os.Getenv("GOOGLE_CLOUD_PROJECT")

	return func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			var responseData loggedResponseData
			lrw := loggingResponseWriter{
				ResponseWriter: rw,
				responseData:   &responseData,
			}
			start := time.Now()
			traceID := generateTraceID()
			span, ctx := tracer.StartSpanFromContext(
				r.Context(),
				getFunctionName(h),
				tracer.SpanType(ext.SpanTypeSQL),
				tracer.ServiceName("hishtory-api"),
			)
			defer span.Finish()

			ctx = context.WithValue(ctx, traceIDKey, traceID)
			ctx = context.WithValue(ctx, gcpProjectKey, gcpProject)
			initialSeverity := "INFO"
			ctx = context.WithValue(ctx, maxSeverityKey, &initialSeverity)

			defer func() {
				if err := recover(); err != nil {
					duration := time.Since(start)
					writeJSONLog(out, "ERROR", r, &responseData, duration, gcpProject, traceID, fmt.Sprintf("%v", err))
					panic(err)
				}
			}()

			h.ServeHTTP(&lrw, r.WithContext(ctx))

			duration := time.Since(start)
			status := responseData.status
			if status == 0 {
				status = http.StatusOK
			}
			switch {
			case status >= 500:
				EscalateSeverity(ctx, "ERROR")
			case status >= 400:
				EscalateSeverity(ctx, "WARNING")
			}
			severity := maxSeverityFromContext(ctx)
			writeJSONLog(out, severity, r, &responseData, duration, gcpProject, traceID, "")
			if s != nil {
				s.Distribution("hishtory.request_duration", float64(duration.Microseconds())/1_000, []string{"handler:" + getFunctionName(h)}, 1.0)
				s.Incr("hishtory.request", []string{"handler:" + getFunctionName(h)}, 1.0)
			}
		})
	}
}

func generateTraceID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func writeJSONLog(out io.Writer, severity string, r *http.Request, rd *loggedResponseData, duration time.Duration, gcpProject, traceID, errMsg string) {
	status := rd.status
	if status == 0 {
		status = http.StatusOK
	}

	entry := map[string]any{
		"severity": severity,
		"message":  fmt.Sprintf("%s %s %d %s", r.Method, r.RequestURI, status, duration.Round(time.Microsecond)),
		"logging.googleapis.com/httpRequest": map[string]any{
			"requestMethod": r.Method,
			"requestUrl":    r.RequestURI,
			"status":        status,
			"responseSize":  fmt.Sprintf("%d", rd.size),
			"latency":       fmt.Sprintf("%.6fs", duration.Seconds()),
			"remoteIp":      getRemoteAddr(r),
		},
	}
	if v := getHishtoryVersion(r); v != "" {
		entry["hishtoryVersion"] = v
	}
	if gcpProject != "" && traceID != "" {
		entry["logging.googleapis.com/trace"] = fmt.Sprintf("projects/%s/traces/%s", gcpProject, traceID)
	}
	if errMsg != "" {
		entry["error"] = errMsg
	}

	data, _ := json.Marshal(entry)
	fmt.Fprintf(out, "%s\n", data)
}

// withPanicGuard is the last defence from a panic. it will log them and return a 503 error
// to the client and prevent the http server from breaking
func withPanicGuard(s *statsd.Client) Middleware {
	return func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			defer func() {
				if r := recover(); r != nil {
					fmt.Printf("caught panic: %s\n", r)
					if s != nil {
						s.Incr("hishtory.error", []string{"handler:" + getFunctionName(h)}, 1.0)
					}
					// Note that we need to return a 503 error code since that is the error handled by the client in lib.IsOfflineError
					rw.WriteHeader(http.StatusServiceUnavailable)
				}
			}()
			h.ServeHTTP(rw, r)
		})
	}
}
