// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package logging

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
)

func TestGoKitLogger(t *testing.T) {
	var buf bytes.Buffer
	l := NewGoKitLogger(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))

	if err := l.Log("level", "warn", "msg", "module failed", "module", "listener", "err", errors.New("boom"), "dangling"); err != nil {
		t.Fatal(err)
	}

	var rec map[string]any
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
		t.Fatal(err)
	}

	want := map[string]any{"level": "WARN", "msg": "module failed", "module": "listener", "err": "boom", "dangling": "(MISSING)"}
	for k, v := range want {
		if rec[k] != v {
			t.Errorf("%s = %v, want %v", k, rec[k], v)
		}
	}
}

func TestGoKitLoggerDefaultsToInfo(t *testing.T) {
	var buf bytes.Buffer
	NewGoKitLogger(slog.New(slog.NewJSONHandler(&buf, nil))).Log("msg", "hello")

	var rec map[string]any
	_ = json.Unmarshal(buf.Bytes(), &rec)
	if rec["level"] != "INFO" {
		t.Errorf("level = %v, want INFO", rec["level"])
	}
}
