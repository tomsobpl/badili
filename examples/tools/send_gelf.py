#!/usr/bin/env python3
"""Send test GELF messages over UDP: complete (compressed) and chunked.

    python3 examples/tools/send_gelf.py --host 127.0.0.1 --port 12201 --count 20 --prefix demo

Each message is "<prefix>-NNN". Even numbers are sent as one packet, odd numbers
as three shuffled chunks, so both the direct and the reassembly path are used.
"""
import argparse
import gzip
import json
import os
import random
import socket
import time


def chunks(payload: bytes, parts: int):
    size = -(-len(payload) // parts)
    message_id = os.urandom(8)
    return [
        b"\x1e\x0f" + message_id + bytes([i, parts]) + payload[i * size:(i + 1) * size]
        for i in range(parts)
    ]


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--host", default="127.0.0.1")
    ap.add_argument("--port", type=int, default=12201)
    ap.add_argument("--count", type=int, default=20)
    ap.add_argument("--prefix", default="demo")
    args = ap.parse_args()

    sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    packets = []
    for n in range(args.count):
        body = json.dumps({
            "version": "1.1",
            "host": "send-gelf",
            "short_message": f"{args.prefix}-{n:03d}",
            "full_message": "x" * 1500,
            "level": 6,
            "timestamp": time.time(),
            "_example": True,
        }).encode()
        if n % 2 == 0:
            packets.append(gzip.compress(body))
        else:
            packets.extend(chunks(body, 3))

    random.shuffle(packets)
    for p in packets:
        sock.sendto(p, (args.host, args.port))
        time.sleep(0.001)

    print(f"sent {args.count} messages in {len(packets)} packets to {args.host}:{args.port}")


if __name__ == "__main__":
    main()
