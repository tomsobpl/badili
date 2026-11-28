// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package gelf

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"testing"
	"time"
)

const sampleJSON = `{"version":"1.1","host":"h","short_message":"hi","level":3,"timestamp":1.5,"_k":"v"}`

func chunkPacket(id [8]byte, seq, count byte, payload string) []byte {
	b := append([]byte{0x1e, 0x0f}, id[:]...)
	b = append(b, seq, count)
	return append(b, payload...)
}

func TestParseChunk(t *testing.T) {
	now := time.Unix(100, 0)
	id := [8]byte{1, 2, 3, 4, 5, 6, 7, 8}

	c, err := ParseChunk(chunkPacket(id, 1, 3, "abc"), now)
	if err != nil {
		t.Fatal(err)
	}
	if c.MessageId != "0102030405060708" || c.SequenceNum != 1 || c.SequenceCount != 3 || string(c.Payload) != "abc" || c.Timestamp != now.UnixNano() {
		t.Errorf("unexpected chunk: %+v", c)
	}

	bad := map[string][]byte{
		"not a chunk":  []byte("{}"),
		"header only":  chunkPacket(id, 0, 1, ""),
		"zero count":   chunkPacket(id, 0, 0, "x"),
		"count > 128":  chunkPacket(id, 0, 129, "x"),
		"seq >= count": chunkPacket(id, 2, 2, "x"),
		"truncated":    {0x1e, 0x0f, 1},
	}
	for name, data := range bad {
		if _, err := ParseChunk(data, now); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestDecode(t *testing.T) {
	var gz, zl bytes.Buffer
	w := gzip.NewWriter(&gz)
	w.Write([]byte(sampleJSON))
	w.Close()
	zw := zlib.NewWriter(&zl)
	zw.Write([]byte(sampleJSON))
	zw.Close()

	for name, data := range map[string][]byte{"plain": []byte(sampleJSON), "gzip": gz.Bytes(), "zlib": zl.Bytes()} {
		m, err := Decode(data)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if m.Host != "h" || m.ShortMessage != "hi" || m.Level != 3 || m.Timestamp != 1.5 || m.Extras.Fields["_k"].GetStringValue() != "v" {
			t.Errorf("%s: unexpected message %+v", name, m)
		}
	}

	if _, err := Decode([]byte("not json")); err == nil {
		t.Error("expected error for invalid json")
	}
	if _, err := Decode([]byte{0x1f, 0x8b, 0x00}); err == nil {
		t.Error("expected error for corrupt gzip")
	}
}

func TestDecodeRejectsDecompressionBomb(t *testing.T) {
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	w.Write(bytes.Repeat([]byte("a"), MaxDecodedSize+10))
	w.Close()

	if _, err := Decode(gz.Bytes()); err == nil {
		t.Error("expected error for oversized decompressed payload")
	}
}
