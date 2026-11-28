// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

// Package gelf implements the wire-format parts of GELF shared by the listener
// and the processor: chunk header parsing and payload decoding.
package gelf

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/tomsobpl/badili/api/gelfapi/v1"
	"google.golang.org/protobuf/types/known/structpb"
)

const (
	// ChunkHeaderLen is magic (2) + message id (8) + sequence number (1) + sequence count (1).
	ChunkHeaderLen = 12
	// MaxChunks is the maximum number of chunks per message allowed by the GELF spec.
	MaxChunks = 128
	// MaxDecodedSize bounds decompressed payloads to protect against decompression bombs.
	MaxDecodedSize = 8 * 1024 * 1024
)

var (
	chunkMagic = []byte{0x1e, 0x0f}
	gzipMagic  = []byte{0x1f, 0x8b}
	zlibMagic  = []byte{0x78}
)

// IsChunk reports whether data starts with the GELF chunk magic bytes.
func IsChunk(data []byte) bool {
	return bytes.HasPrefix(data, chunkMagic)
}

// ParseChunk parses one UDP GELF chunk. receivedAt is stored as the chunk timestamp.
func ParseChunk(data []byte, receivedAt time.Time) (*gelfapi.Chunk, error) {
	if !IsChunk(data) {
		return nil, errors.New("gelf: parse chunk: missing chunk magic bytes")
	}

	if len(data) <= ChunkHeaderLen {
		return nil, fmt.Errorf("gelf: parse chunk: packet too short (%d bytes)", len(data))
	}

	seqNum, seqCount := int32(data[10]), int32(data[11])

	if seqCount < 1 || seqCount > MaxChunks {
		return nil, fmt.Errorf("gelf: parse chunk: invalid sequence count %d", seqCount)
	}

	if seqNum >= seqCount {
		return nil, fmt.Errorf("gelf: parse chunk: sequence number %d out of range (count %d)", seqNum, seqCount)
	}

	return &gelfapi.Chunk{
		MessageId:     hex.EncodeToString(data[2:10]),
		SequenceNum:   seqNum,
		SequenceCount: seqCount,
		Payload:       data[ChunkHeaderLen:],
		Timestamp:     receivedAt.UnixNano(),
	}, nil
}

// Decode decompresses (gzip/zlib, detected by magic bytes) and decodes a complete GELF payload.
func Decode(data []byte) (*gelfapi.Message, error) {
	var (
		reader io.ReadCloser
		err    error
	)

	switch {
	case bytes.HasPrefix(data, gzipMagic):
		reader, err = gzip.NewReader(bytes.NewReader(data))
	case bytes.HasPrefix(data, zlibMagic):
		reader, err = zlib.NewReader(bytes.NewReader(data))
	}

	if err != nil {
		return nil, fmt.Errorf("gelf: decode: open decompressor: %w", err)
	}

	if reader != nil {
		defer reader.Close()

		// read one byte past the limit to detect oversized payloads
		data, err = io.ReadAll(io.LimitReader(reader, MaxDecodedSize+1))
		if err != nil {
			return nil, fmt.Errorf("gelf: decode: decompress: %w", err)
		}

		if len(data) > MaxDecodedSize {
			return nil, fmt.Errorf("gelf: decode: decompressed payload exceeds %d bytes", MaxDecodedSize)
		}
	}

	var rawMsg map[string]any
	if err := json.Unmarshal(data, &rawMsg); err != nil {
		return nil, fmt.Errorf("gelf: decode: unmarshal json: %w", err)
	}

	msg := &gelfapi.Message{}

	if v, ok := rawMsg["version"].(string); ok {
		msg.Version = v
		delete(rawMsg, "version")
	}

	if v, ok := rawMsg["host"].(string); ok {
		msg.Host = v
		delete(rawMsg, "host")
	}

	if v, ok := rawMsg["short_message"].(string); ok {
		msg.ShortMessage = v
		delete(rawMsg, "short_message")
	}

	if v, ok := rawMsg["full_message"].(string); ok {
		msg.FullMessage = v
		delete(rawMsg, "full_message")
	}

	if v, ok := rawMsg["timestamp"].(float64); ok {
		msg.Timestamp = v
		delete(rawMsg, "timestamp")
	}

	if v, ok := rawMsg["level"].(float64); ok {
		msg.Level = int32(v)
		delete(rawMsg, "level")
	}

	if len(rawMsg) > 0 {
		extras, err := structpb.NewStruct(rawMsg)
		if err != nil {
			return nil, fmt.Errorf("gelf: decode: build extras: %w", err)
		}
		msg.Extras = extras
	}

	return msg, nil
}
