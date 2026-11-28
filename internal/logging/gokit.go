// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package logging

import (
	"context"
	"fmt"
	"log/slog"
)

// GoKitLogger adapts slog to the go-kit logger interface that dskit expects
// (`Log(keyvals ...any) error`), so dskit output goes through the same
// slog + OTel pipeline as the rest of the application.
type GoKitLogger struct {
	l *slog.Logger
}

func NewGoKitLogger(l *slog.Logger) GoKitLogger {
	return GoKitLogger{l: l}
}

// Log maps the go-kit "level" and "msg" keys to the slog level and message;
// all other pairs become attributes.
func (g GoKitLogger) Log(keyvals ...any) error {
	level := slog.LevelInfo
	msg := ""
	attrs := make([]any, 0, len(keyvals))

	for i := 0; i < len(keyvals); i += 2 {
		key := fmt.Sprint(keyvals[i])

		var val any = "(MISSING)"
		if i+1 < len(keyvals) {
			val = keyvals[i+1]
		}

		switch key {
		case "level":
			level = parseGoKitLevel(fmt.Sprint(val))
		case "msg":
			msg = fmt.Sprint(val)
		default:
			if err, ok := val.(error); ok {
				val = err.Error()
			}
			attrs = append(attrs, key, val)
		}
	}

	g.l.Log(context.Background(), level, msg, attrs...)

	return nil
}

func parseGoKitLevel(s string) slog.Level {
	switch s {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
