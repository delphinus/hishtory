package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/ddworken/hishtory/backend/server/internal/logging"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type jsonGormLogger struct {
	writer                    io.Writer
	slowThreshold             time.Duration
	logLevel                  logger.LogLevel
	ignoreRecordNotFoundError bool
}

// NewJSONGormLogger creates a GORM logger that outputs Cloud Logging compatible
// JSON with trace IDs extracted from context for request-level log grouping.
func NewJSONGormLogger(w io.Writer, slowThreshold time.Duration, level logger.LogLevel, ignoreRecordNotFound bool) logger.Interface {
	return &jsonGormLogger{
		writer:                    w,
		slowThreshold:             slowThreshold,
		logLevel:                  level,
		ignoreRecordNotFoundError: ignoreRecordNotFound,
	}
}

func (l *jsonGormLogger) LogMode(level logger.LogLevel) logger.Interface {
	newLogger := *l
	newLogger.logLevel = level
	return &newLogger
}

func (l *jsonGormLogger) Info(ctx context.Context, msg string, data ...interface{}) {
	if l.logLevel >= logger.Info {
		l.writeEntry(ctx, "DEBUG", fmt.Sprintf(msg, data...))
	}
}

func (l *jsonGormLogger) Warn(ctx context.Context, msg string, data ...interface{}) {
	if l.logLevel >= logger.Warn {
		l.writeEntry(ctx, "WARNING", fmt.Sprintf(msg, data...))
	}
}

func (l *jsonGormLogger) Error(ctx context.Context, msg string, data ...interface{}) {
	if l.logLevel >= logger.Error {
		l.writeEntry(ctx, "ERROR", fmt.Sprintf(msg, data...))
	}
}

func (l *jsonGormLogger) Trace(ctx context.Context, begin time.Time, fc func() (string, int64), err error) {
	if l.logLevel <= logger.Silent {
		return
	}

	duration := time.Since(begin)
	sql, rows := fc()

	var severity string
	switch {
	case err != nil && l.logLevel >= logger.Error &&
		(!errors.Is(err, gorm.ErrRecordNotFound) || !l.ignoreRecordNotFoundError):
		severity = "ERROR"
	case duration > l.slowThreshold && l.slowThreshold > 0 && l.logLevel >= logger.Warn:
		severity = "WARNING"
	case l.logLevel >= logger.Info:
		severity = "DEBUG"
	default:
		return
	}

	logging.EscalateSeverity(ctx, severity)

	entry := map[string]any{
		"severity": severity,
		"message":  sql,
		"duration": fmt.Sprintf("%.6fs", duration.Seconds()),
		"rows":     rows,
	}
	if err != nil {
		entry["error"] = err.Error()
	}
	if severity == "WARNING" && err == nil {
		entry["message"] = fmt.Sprintf("SLOW SQL >= %v: %s", l.slowThreshold, sql)
	}
	logging.AddTrace(ctx, entry)

	data, _ := json.Marshal(entry)
	fmt.Fprintf(l.writer, "%s\n", data)
}

func (l *jsonGormLogger) writeEntry(ctx context.Context, severity, message string) {
	entry := map[string]any{
		"severity": severity,
		"message":  message,
	}
	logging.AddTrace(ctx, entry)

	data, _ := json.Marshal(entry)
	fmt.Fprintf(l.writer, "%s\n", data)
}
