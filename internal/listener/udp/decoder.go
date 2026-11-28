// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package udp

import (
	"errors"

	"github.com/tomsobpl/badili/api/gelfapi/v1"
	"github.com/tomsobpl/badili/internal/gelf"
)

// DecodePacketToProtoMessage decodes a complete (non-chunked) GELF packet.
func DecodePacketToProtoMessage(p Packet) (*gelfapi.Message, error) {
	if p.IsChunk() {
		return nil, errors.New("listener: decode packet: GELF chunk must be reassembled first")
	}

	return gelf.Decode(p.Data)
}
