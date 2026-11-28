// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package otlp

import (
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestProtoValueToOtelValue(t *testing.T) {
	st, err := structpb.NewStruct(map[string]any{
		"s":    "str",
		"n":    1.5,
		"b":    true,
		"list": []any{"a", 2.0},
		"obj":  map[string]any{"k": "v"},
	})
	if err != nil {
		t.Fatal(err)
	}

	cases := map[string]attribute.Type{
		"s":    attribute.STRING,
		"n":    attribute.FLOAT64,
		"b":    attribute.BOOL,
		"list": attribute.SLICE,
		"obj":  attribute.MAP,
	}

	for key, want := range cases {
		if got := protoValueToOtelValue(st.Fields[key]).Type(); got != want {
			t.Errorf("%s: type = %v, want %v", key, got, want)
		}
	}

	if got := protoValueToOtelValue(structpb.NewNullValue()).Type(); got != attribute.EMPTY {
		t.Errorf("null: type = %v, want EMPTY", got)
	}

	if got := protoValueToOtelValue(st.Fields["s"]).AsString(); got != "str" {
		t.Errorf("string value = %q, want str", got)
	}
}
