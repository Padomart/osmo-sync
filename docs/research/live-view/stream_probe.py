#!/usr/bin/env python3
"""Look inside the camera's datalink stream (pktType 0x02) for a video bitstream.

Input, one of:
  * a classic pcap from tcpdump on the Mac's own Wi-Fi interface (Ethernet link type), e.g.
      sudo tcpdump -i en0 -w osmo.pcap 'host 192.168.2.1'
  * an osmo-sync debug log (`osmo-sync --debug session ...`): every received UDP
    datagram is there as a hex dump after a "UDP< udp/9004 type=.. ..." line;
  * a tshark export of a capture (DJI Mimo on an iPhone, see LIVE_VIEW.md):
      tshark -r capture.pcapng -Y 'udp.port == 9004' \
             -T fields -e frame.time_relative -e ip.src -e udp.srcport -e udp.payload > udp.tsv

What it reports, for the stream datagrams (pktType 0x02, camera -> us):
  * count, sizes, rate (bytes/s from the timestamps), seq gaps;
  * the first bytes of the first datagrams side by side, to spot an inner header;
  * Annex-B start codes (00 00 01 / 00 00 00 01) and the NAL unit types that would
    follow them under H.264 and under H.265 readings, at the offsets where they occur;
  * Shannon entropy per datagram (compressed video is close to 8 bits/byte).
It writes the payloads, in arrival order and with a chosen header length skipped,
to <out>.bin, so that `ffprobe -f h264 <out>.bin` / `-f hevc` can be tried once the
framing is understood.

Fragmented IPv4 datagrams are not reassembled (the camera sends 1472-byte payloads, which fit one
frame). Nothing here talks to a camera. Python 3.8+, standard library only.
"""

import argparse
import collections
import math
import re
import sys

HEADER = 8  # the datalink header (docs/PROTOCOL.md section 4.2)

H264_NAL = {1: "slice", 5: "IDR", 6: "SEI", 7: "SPS", 8: "PPS", 9: "AUD"}
H265_NAL = {0: "TRAIL_N", 1: "TRAIL_R", 19: "IDR_W_RADL", 20: "IDR_N_LP", 21: "CRA",
            32: "VPS", 33: "SPS", 34: "PPS", 35: "AUD", 39: "SEI_PREFIX", 40: "SEI_SUFFIX"}


def from_log(path):
    """Yield (time_s, raw bytes) for every received UDP datagram in a debug log."""
    head = re.compile(r"\+\s*([0-9.]+)s\s+UDP<\s+udp/\d+")
    dump = re.compile(r"^\s+[0-9a-f]{8}\s+((?:[0-9a-f]{2}\s+){1,16})")
    cur, t = None, 0.0
    with open(path, encoding="utf-8", errors="replace") as f:
        for line in f:
            m = head.search(line)
            if m:
                if cur is not None:
                    yield t, bytes(cur)
                cur, t = bytearray(), float(m.group(1))
                continue
            if cur is None:
                continue
            d = dump.match(line)
            if d:
                cur.extend(bytes.fromhex(d.group(1).replace(" ", "")))
            elif not line.strip().startswith("@"):
                yield t, bytes(cur)
                cur = None
    if cur is not None:
        yield t, bytes(cur)


def from_tsv(path, camera_ip):
    """Yield (time_s, raw bytes) for datagrams from camera_ip in a tshark export."""
    with open(path, encoding="utf-8") as f:
        for line in f:
            parts = line.rstrip("\n").split("\t")
            if len(parts) < 4 or not parts[3]:
                continue
            if camera_ip and parts[1] != camera_ip:
                continue
            yield float(parts[0]), bytes.fromhex(parts[3].replace(":", ""))


def from_pcap(path, camera_ip):
    """Yield (time_s, UDP payload) for IPv4/UDP datagrams from camera_ip in a classic pcap
    (link type Ethernet or raw IP). pcapng and rvi0 captures: export with tshark instead."""
    import struct
    with open(path, "rb") as f:
        gh = f.read(24)
        magic = gh[:4]
        if magic in (b"\xd4\xc3\xb2\xa1", b"\x4d\x3c\xb2\xa1"):
            e = "<"
        elif magic in (b"\xa1\xb2\xc3\xd4", b"\xa1\xb2\x3c\x4d"):
            e = ">"
        else:
            sys.exit("not a classic pcap (pcapng?): export it with tshark, see --help")
        nano = magic in (b"\x4d\x3c\xb2\xa1", b"\xa1\xb2\x3c\x4d")
        link = struct.unpack(e + "I", gh[20:24])[0]
        skip = {1: 14, 101: 0, 12: 0}.get(link)
        if skip is None:
            sys.exit(f"pcap link type {link} not handled: export it with tshark, see --help")
        t0 = None
        while True:
            rh = f.read(16)
            if len(rh) < 16:
                return
            sec, frac, incl, _ = struct.unpack(e + "IIII", rh)
            pkt = f.read(incl)
            t = sec + frac / (1e9 if nano else 1e6)
            t0 = t if t0 is None else t0
            ip = pkt[skip:]
            if link == 1 and pkt[12:14] != b"\x08\x00":
                continue
            if len(ip) < 20 or ip[0] >> 4 != 4 or ip[9] != 17:
                continue
            src = ".".join(str(x) for x in ip[12:16])
            if camera_ip and src != camera_ip:
                continue
            ihl = (ip[0] & 0x0F) * 4
            yield t - t0, ip[ihl + 8:]


def entropy(b):
    if not b:
        return 0.0
    n = len(b)
    return -sum(c / n * math.log2(c / n) for c in collections.Counter(b).values())


def start_codes(b, limit):
    """Offsets of Annex-B start codes in b, and the two bytes after each."""
    out, i = [], 0
    while len(out) < limit:
        i = b.find(b"\x00\x00\x01", i)
        if i < 0 or i + 4 >= len(b):
            break
        out.append((i, b[i + 3], b[i + 4]))
        i += 3
    return out


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("input", help="osmo-sync debug log, a classic .pcap, or a .tsv exported with tshark")
    ap.add_argument("--camera-ip", default="192.168.2.1", help="for .pcap/.tsv input (default 192.168.2.1)")
    ap.add_argument("--type", type=lambda s: int(s, 0), default=0x02, help="pktType to study (default 0x02)")
    ap.add_argument("--skip", type=int, default=HEADER, help="bytes to drop from each datagram for <out>.bin")
    ap.add_argument("--out", default="stream", help="prefix of the output file (default: stream)")
    ap.add_argument("--show", type=int, default=12, help="datagrams to show side by side")
    a = ap.parse_args()

    if a.input.endswith(".tsv"):
        src = from_tsv(a.input, a.camera_ip)
    elif a.input.endswith((".pcap", ".cap")):
        src = from_pcap(a.input, a.camera_ip)
    else:
        src = from_log(a.input)
    types = collections.Counter()
    pkts = []
    for t, raw in src:
        if len(raw) < HEADER:
            continue
        types[raw[6]] += 1
        if raw[6] == a.type:
            pkts.append((t, raw))

    print("datagrams by pktType:", ", ".join(f"0x{k:02x}: {v}" for k, v in sorted(types.items())))
    if not pkts:
        print(f"no pktType 0x{a.type:02x} datagrams found")
        return 1

    sizes = collections.Counter(len(r) for _, r in pkts)
    total = sum(len(r) for _, r in pkts)
    span = pkts[-1][0] - pkts[0][0]
    print(f"\npktType 0x{a.type:02x}: {len(pkts)} datagrams, {total} bytes over {span:.2f} s"
          + (f" = {total * 8 / span / 1e6:.2f} Mbit/s" if span > 0 else ""))
    print("  sizes:", ", ".join(f"{s}×{n}" for s, n in sizes.most_common(8)))
    seqs = [int.from_bytes(r[4:6], "little") for _, r in pkts]
    steps = collections.Counter((b - a_) & 0xFFFF for a_, b in zip(seqs, seqs[1:]))
    print("  seq steps:", ", ".join(f"{s}×{n}" for s, n in steps.most_common(6)))
    ents = [entropy(r[HEADER:]) for _, r in pkts]
    print(f"  entropy (bits/byte): min {min(ents):.2f}, mean {sum(ents) / len(ents):.2f}, max {max(ents):.2f}")

    print(f"\nfirst {a.show} datagrams, bytes 0..39 (the 8-byte datalink header first):")
    for t, r in pkts[: a.show]:
        print(f"  +{t:8.3f}s len={len(r):4d}  {r[:8].hex(' ')} | {r[8:40].hex(' ')}")

    # Bytes that are constant across the stream datagrams hint at an inner header.
    width = min(64, min(len(r) for _, r in pkts))
    const = [i for i in range(HEADER, width) if len({r[i] for _, r in pkts}) == 1]
    print(f"\noffsets {HEADER}..{width - 1} with the same byte in every datagram:", const or "none")

    blob = b"".join(r[a.skip:] for _, r in pkts)
    codes = start_codes(blob, 4000)
    print(f"\nAnnex-B start codes in the concatenated payload (header {a.skip} skipped): {len(codes)}")
    # H.264: 1-byte NAL header, forbidden bit 0. H.265: 2-byte header; for a single-layer stream
    # the second byte is 0x01 (layer 0, temporal id 1), so only those count as H.265.
    h264 = collections.Counter(H264_NAL.get(b & 0x1F, f"t{b & 0x1F}") for _, b, _ in codes if not b & 0x80)
    h265 = collections.Counter(H265_NAL.get((b >> 1) & 0x3F, f"t{(b >> 1) & 0x3F}")
                               for _, b, c in codes if not b & 0x81 and c == 0x01)
    print("  read as H.264:", dict(h264.most_common(10)))
    print("  read as H.265 (second header byte 01):", dict(h265.most_common(10)))
    print("  first ones (offset: next bytes):", ", ".join(f"{o}:{b:02x}{c:02x}" for o, b, c in codes[:20]))
    # Random data has a 3-byte start code about every 16 MiB; many more is a signal.
    expected = len(blob) / (1 << 24)
    print(f"  random data would give about {expected:.2f}")

    with open(a.out + ".bin", "wb") as f:
        f.write(blob)
    print(f"\nwrote {a.out}.bin ({len(blob)} bytes). Try: ffprobe -f h264 {a.out}.bin ; ffprobe -f hevc {a.out}.bin")
    return 0


if __name__ == "__main__":
    sys.exit(main())
