package logging

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sync"
)

type contextKey string

const (
	TraceIDKey     contextKey = "traceID"
	GCPProjectKey  contextKey = "gcpProject"
	MaxSeverityKey contextKey = "maxSeverity"
)

var SeverityOrder = map[string]int{
	"DEBUG": 0, "INFO": 1, "WARNING": 2, "ERROR": 3,
}

var (
	globalWriter io.Writer = os.Stdout
	mu           sync.RWMutex
)

// SetWriter sets the global log writer used by Log/Logf.
func SetWriter(w io.Writer) {
	mu.Lock()
	defer mu.Unlock()
	globalWriter = w
}

// Writer returns the current global log writer.
func Writer() io.Writer {
	mu.RLock()
	defer mu.RUnlock()
	return globalWriter
}

// TraceIDFromContext extracts the trace ID stored by the logging middleware.
func TraceIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(TraceIDKey).(string); ok {
		return v
	}
	return ""
}

// GCPProjectFromContext extracts the GCP project ID stored by the logging middleware.
func GCPProjectFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(GCPProjectKey).(string); ok {
		return v
	}
	return ""
}

// EscalateSeverity updates the max severity tracked for the current request.
// The parent request log will use the highest severity seen.
func EscalateSeverity(ctx context.Context, severity string) {
	if ctx == nil {
		return
	}
	if p, ok := ctx.Value(MaxSeverityKey).(*string); ok && p != nil {
		if SeverityOrder[severity] > SeverityOrder[*p] {
			*p = severity
		}
	}
}

// MaxSeverityFromContext returns the highest severity logged for this request.
func MaxSeverityFromContext(ctx context.Context) string {
	if ctx == nil {
		return "INFO"
	}
	if p, ok := ctx.Value(MaxSeverityKey).(*string); ok && p != nil {
		return *p
	}
	return "INFO"
}

// Logf writes a JSON structured log entry to the global writer.
func Logf(ctx context.Context, severity, format string, args ...any) {
	Log(ctx, severity, fmt.Sprintf(format, args...))
}

// Log writes a JSON structured log entry to the global writer.
func Log(ctx context.Context, severity, message string) {
	WriteEntry(Writer(), ctx, severity, message)
}

// WriteEntry writes a JSON structured log entry to the given writer.
func WriteEntry(w io.Writer, ctx context.Context, severity, message string) {
	entry := map[string]any{
		"severity": severity,
		"message":  message,
	}
	AddTrace(ctx, entry)
	EscalateSeverity(ctx, severity)
	data, _ := json.Marshal(entry)
	fmt.Fprintf(w, "%s\n", data)
}

// AddTrace adds trace information to a log entry from context.
func AddTrace(ctx context.Context, entry map[string]any) {
	traceID := TraceIDFromContext(ctx)
	gcpProject := GCPProjectFromContext(ctx)
	if gcpProject != "" && traceID != "" {
		entry["logging.googleapis.com/trace"] = fmt.Sprintf("projects/%s/traces/%s", gcpProject, traceID)
	}
}
