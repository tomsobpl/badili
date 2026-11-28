// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package telemetry

import (
	"reflect"
	"testing"
)

func TestParseHeaders(t *testing.T) {
	tests := []struct {
		in      string
		want    map[string]string
		wantErr bool
	}{
		{in: "", want: map[string]string{}},
		{in: "a=b", want: map[string]string{"a": "b"}},
		{in: " a = b , c=d ", want: map[string]string{"a": "b", "c": "d"}},
		{in: "uptrace-dsn=http://s@host:1?grpc=2", want: map[string]string{"uptrace-dsn": "http://s@host:1?grpc=2"}},
		{in: "novalue", wantErr: true},
		{in: "=v", wantErr: true},
	}

	for _, tt := range tests {
		got, err := ParseHeaders(tt.in)
		if (err != nil) != tt.wantErr {
			t.Fatalf("ParseHeaders(%q) err = %v, wantErr %v", tt.in, err, tt.wantErr)
		}
		if !tt.wantErr && !reflect.DeepEqual(got, tt.want) {
			t.Errorf("ParseHeaders(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}
