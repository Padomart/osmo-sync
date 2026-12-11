# The DJI Osmo protocol, as osmo-sync uses it

This document describes the protocol osmo-sync uses to pull media from DJI Osmo cameras, with the
**Osmo Action 5 Pro** (A5P below) as the worked example. Everything marked "verified on the A5P" was
confirmed on a real camera in December 2026. The rest applies to the Osmo family in general and has not
been checked on the A5P specifically.

One `list`/`pull` run, end to end:

1. BLE: find the camera, open a session, pair, wake it, read its Wi-Fi SSID and password.
2. Wi-Fi: move this computer onto the camera's access point.
3. UDP datalink: handshake, registration, enter playback mode, keep it held.
4. Media list: page through the file list of both storages, expand series.
5. HTTP: download the files from `http://192.168.2.1/v2`.
6. Leave playback mode, put this computer back on its previous network.

The camera's status and its shutter and modes (`status`, `shutter`, `record`, `photo`, `mode`, the UI's
Camera control) take another path, Bluetooth only: the camera's remote protocol, R-SDK (§10), on a
Bluetooth connection of its own, never at the same time as the steps above.

---

## 1. DUML frame

One format on both transports: BLE (`fff5`/`fff4`) and the UDP datalink (after 20 bytes of headers).

```
off   size  field
0     1     SOF = 0x55
1     2     u16-LE: bits 0–9   = total frame length L = 13 + N (both CRCs included)
                    bits 10–15 = version = 1
            → byte 2 is 0x04 for L ≤ 255; 0x05/0x06/0x07 for L ≥ 256
3     1     CRC8 over bytes [0..2]
4     1     sender   = (id << 5) | type          App = 0x02
5     1     receiver = (id << 5) | type
6     2     seq / message id, u16-LE (the camera echoes the same 2 bytes)
8     1     cmd flags = cmd_type << 5            0x40 request · 0xC0 response · 0x00 push · 0x80 (cmd_type 4)
9     1     CmdSet
10    1     CmdId
11    N     payload
11+N  2     CRC16-LE over bytes [0 .. 11+N)
```

The longest possible frame is 1023 bytes (10 bits). Our codec encodes and parses all 10 length bits,
although the frames we send are at most ~55 bytes.

**Addresses** (`(id << 5) | type`):

| node | byte | used by |
|---|---|---|
| App | `0x02` | sender of every frame we send |
| Camera | `0x01` | `0x02/0x0c`, `0x00/0x26` |
| Gimbal | `0x03` | `0x03/0xDA` (registration) |
| Battery | `0x05` | sends `0x0d/0x02` (§2.7, §4.7) |
| WiFi | `0x07` | `0x07/0x45`, `0x07/0x07`, `0x07/0x0e`, `0x07/0x47` |
| DM368 id1 | `0x28` | `0x00/0x88`, `0x00/0x99`, `0x00/0x6A` |
| DM368 id2 | `0x48` | `0x00/0x81` |
| Session (type 0x10, id 7) | `0xF0` | `0x00/0x2b` (session open, keepalive) |
| Session (type 0x1C, id 0) | `0x1C` | `0x53/0x10` (wake) |

The address matters: wake commands sent to `0x01` are answered with `e0` and the camera does not wake.

**Worked example.** `0x00/0x2b [04 00]`, captured from DJI Mimo:

```
55 0f 04 a2 | 02 f0 | 1b cb | 40 00 2b | 04 00 | 9a b9
SOF L=15 v1 crc8 | App→0xF0 | seq 0xcb1b | req set00 id2b | payload | crc16=0xb99a
```

### 1.1 CRC

Both CRCs are reflected (LSB-first) with no final XOR.

| | reflected form (as in the code) | equivalent "spec" form |
|---|---|---|
| CRC8 (header, bytes 0..2) | init `0x77`, poly `0x8C` | poly `0x31`, init `0xEE`, refin/refout |
| CRC16 (whole frame but the last 2 bytes) | init `0x3692`, poly `0x8408` | poly `0x1021`, init `0x496C`, refin/refout |

```
crc = init
for b in data:
    crc ^= b
    repeat 8: crc = (crc >> 1) ^ poly  if crc & 1  else  crc >> 1
```

Check value: `crc8(55 33 04) = 0xC2`. 39 frames captured from several models live in
`internal/duml/testdata/frames.txt`; every one decodes, re-encodes byte for byte and is found by the
scanner.

### 1.2 Strings

`PackString(s) = [len:u8][utf8]`. The `0x07/0x07` and `0x07/0x0e` replies are `[status:u8][PackString]`.

---

## 2. BLE

### 2.1 Scanning

- Service `fff0`, manufacturer DJI with company id `0x08AA` (`AA 08` on air).
- The model id is byte 0 of the manufacturer data; `0x15` on the A5P. New advertising format: if
  `payload[5] & 0x04`, bytes 10–11 hold a u16-LE product type (`235` on the A5P). If the firmware sets
  byte 1 = `0x01`, the id is byte 0 alone.
- Identify cameras by model id, not by name. **Verified on the A5P:** it advertises as `OsmoAction`,
  without `5Pro-XXXX`, data `cid=08aa 15 00 fa 88 29 85 51 f8 43 00`: classic byte `0x15`, new-format
  flag clear.
- The Xtra Edge Pro has the same id `0x15` but OUI `EC:9E:EA` and a different datalink.
- Names of other BLE devices are never printed or logged, only counted.

### 2.2 GATT

1. Discover `fff0`. The A5P exposes `fff3, fff4, fff5`.
2. Enable notifications on **both** `fff4` and `fff5`.
3. Write `01 00` to the **value** of `fff4` (not its CCCD), with response.
4. Wait ~200 ms. Only then write to `fff5`.
5. `fff5` accepts only WRITE_NO_RSP (`props=0x36`). Keep ≥10 ms between writes; 100–500 ms is safe.
6. No encryption or bonding.

**Platform notes:**
- macOS (CoreBluetooth) does not allow writing the `0x2902` CCCD directly; notifications are enabled
  through `setNotifyValue`, which puts the same `01 00` CCCD write on the wire.
- The OS picks the MTU. We log the maximum write length (= ATT MTU − 3) and check that our longest
  frame, SetPairingPIN at 51 bytes, fits. **Verified on the A5P (macOS):** 512 bytes.
- On macOS a device address is not the MAC but a per-host UUID; `scan` prints it.

### 2.3 Pairing, wake, credentials

| t | frame | receiver | msg id | payload |
|---|---|---|---|---|
| 0 | `0x00/0x2b` | `0xF0` | `0x802B` | `04 00` |
| +120 ms | `0x07/0x45` SetPairingPIN | `0x07` | `0x8092` | `PackString(identifier)` + `PackString("osmo")` |
| +2.5 s, +5 s | resend `0x07/0x45` while unanswered | | | **the same** identifier |

- The camera does not answer `0x00/0x2b [04 00]`, and nothing waits for it.
- The `0x07/0x45` reply (flags `0xC0`): `00 01` already paired, `00 02` confirm on the camera screen.
- The confirmation arrives as a **request** `0x07/0x46 [01]` (flags `0x40`), not as a reply. It must be
  answered.
- The PIN token (`"osmo"`) can be anything: the camera stores its approval under the identifier.

After "paired" (`00 01`, or after `0x07/0x46`):

| t | frame | receiver | msg id | payload | reply |
|---|---|---|---|---|---|
| +100 ms | `0x53/0x10` | `0x1C` | `0x8053` | `00 00 00 00` | `01 00 00 00`, the camera wakes |
| +900 ms | `0x07/0x07` GetWifiSsid | `0x07` | `0x8007` | — | `[st][PackString ssid]` |
| +1400 ms | `0x07/0x0e` GetWifiPassword | `0x07` | `0x800E` | — | `[st][PackString pass]` |
| +4.5 s, no credentials yet | ask for the missing ones once more, then use the saved credentials | | | | |

- **The A5P answers `0x53/0x10` with `e0`** ("not supported") although the frame is addressed
  correctly. This is not an error: the access point comes up through the session anyway. The Pocket 3
  behaves the same way.
- `0x07/0x47` ConnectToWiFi is never sent: the camera hands out its SSID and password itself. On a
  sleeping camera that command coincided with the link dropping, and DJI Mimo does not use it.
- **Verified on the A5P:** the first pairing with a new identifier gave `00 02`, then `0x07/0x46 [01]`
  after confirming on screen. The second gave `00 01` with no confirmation. SSID `OsmoAction`, a
  12-character password.

### 2.4 Answering the camera's requests

The camera sends its own requests over BLE (flags `0x40`). Each one gets a `0xC0` reply: sender and
receiver swapped, same message id, payload echoed (for `0x00/0x81` the APP device info instead of an
echo, see §4.5). Without replies the camera drops the link after about 6 s.

**Verified on the A5P:** before pairing there were no requests. After pairing the camera pushes
`0x02/0x80` status over BLE at about 10 Hz and sends `0x00/0x81` requests. The requests go on for about
12 s while we answer them, then the camera moves them to UDP.

### 2.5 Identifier

A 32-character ASCII string; the camera stores its pairing approval under it.

- By default osmo-sync mints its own identifier once: a UUID v4 string truncated to 32 characters
  (`8-4-4-4-8` with dashes), kept in the config file (mode 0600). A new identifier on every run would
  take a new pairing slot on the camera and ask for confirmation every time.
- `--shared-identifier` sends the well-known constant `284ae5b8d76b3375a04a6417ad71bea3` used by
  third-party clients instead. It is a fallback for when the own identifier fails to pair.

### 2.6 Keepalive

`0x00/0x2b [01 01]` once a second. Not needed: the link is held by answering the camera's requests
(§2.4). Off by default, `--keepalive` turns it on.

### 2.7 Battery

Before pairing the camera pushes `0x0d/0x02` from the battery once a second (`0x05 → 0x25`, 34 bytes):
voltage in mV, signed current in mA, charge in %. **Verified on the A5P:** 4310 mV, −383 mA, 95 %. The
same push comes over the datalink (§4.7).

---

## 3. Wi-Fi

- The camera's access point is WPA2; the camera is `192.168.2.1`, clients get `192.168.2.x` by DHCP.
- The access point sleeps when idle and stays up while the datalink is alive or HTTP is running.
- It can take tens of seconds to appear. The first join attempt sometimes ends with "Could not find
  network"; the second succeeds.

osmo-sync records the Wi-Fi state before joining and restores it afterwards, including after Ctrl-C. The
camera password is never logged, nor are the names of the user's saved networks. Each OS has its own
backend (`internal/wifi`):

### 3.1 macOS: networksetup (verified on macOS 26)

macOS 14+ hides the current network name from processes without Location access:
`networksetup -getairportnetwork` says "not associated", `ipconfig getsummary` and `system_profiler`
print `<redacted>`. The previous network cannot be read back by name, so restoring goes:

1. If the camera network was not among the saved networks before, remove it
   (`-removepreferredwirelessnetwork`, no admin rights needed).
2. If `--home-wifi` is set, join it.
3. Otherwise power-cycle Wi-Fi, and macOS rejoins its usual network on its own.
4. If Wi-Fi was off, turn it off again.

The camera password goes to `networksetup` as a command-line argument (there is no other way), so other
users of the same machine can briefly see it in `ps`.

### 3.2 Linux: NetworkManager (implemented, untested)

osmo-sync adds a connection profile named after the SSID whose password is not stored
(`nmcli connection add type wifi … wifi-sec.key-mgmt wpa-psk wifi-sec.psk-flags 2`), then activates it
with `nmcli --wait 20 connection up id <ssid> ifname <dev> passwd-file <file>`. The file holds one line,
`802-11-wireless-security.psk:<password>`, has mode 0600 and is deleted as soon as nmcli returns, so the
password never appears on the command line. Restoring deletes that profile if it did not exist before,
turns the radio back off if it was off, then brings up the previously active connection (or
`--home-wifi`), or lets NetworkManager choose.

### 3.3 Windows: netsh wlan (implemented, untested)

netsh connects only through a saved profile. osmo-sync writes a WPA2-PSK profile with manual connection
mode to a temporary file, adds it with `netsh wlan add profile`, deletes the file immediately and runs
`netsh wlan connect`. Restoring deletes the profile if it did not exist before and reconnects the
previous profile (or `--home-wifi`). netsh output is localized; the parser expects English field names.

---

## 4. UDP datalink

### 4.1 Ports

A5P: UDP **9004**, with a TCP poke on **7001** before the handshake. If the handshake gets no answer, the
alternative is UDP 10004 without the poke (the Xtra Edge Pro works that way).

### 4.2 Packet

```
[8B udp hdr][12B routing hdr][DUML frame]          the routing hdr is only on pktType 0x05

udp hdr:
  0  u16-LE  0x8000 | (8 + payload_len) & 0x3FFF
  2  u16-LE  sessionId          random 0x1000..0xFFFD per session; the camera echoes it
  4  u16-LE  seq
  6  u8      pktType
  7  u8      XOR of bytes 0..6

routing hdr:
  0  u16-LE  ackSeq = seq − 8
  2  u16-LE  seq                the same seq as in the udp hdr
  4  4×00
  8  u8      cmdCounter         ++ before every DUML command
  9  0x01
  10 0x00                       0x60 on drones only
  11 0x00
```

| pktType | what |
|---|---|
| `0x00` | handshake |
| `0x01` | camera status and telemetry; the 34-byte ones carry the window cursors |
| `0x02` | the camera's live view: H.264 frames in fragments (§4.10) |
| `0x03` | camera replies carrying DUML frames |
| `0x04` | our ACK of the camera's stream |
| `0x05` | our command carrying a DUML frame |

### 4.3 Sequencing

- After the handshake: `seq = channel + 8` (channel: see §4.4).
- **Every** packet sent as `0x00`/`0x05` → `seq += 8` (mod 0x10000).
- ACKs (`0x04`) go out with `seq = 0` and do not advance it.
- `ackSeq` is our own previous seq, never the camera's.
- The DUML seq (frame bytes 6–7) starts at `0xA000` and grows by 1 per frame.

The camera **silently drops** packets outside its receive window: reads and pushes keep flowing, the
session looks alive, but commands get no answer. So the counters must never interleave: osmo-sync
picks the seq, writes the packet and advances the counters under one lock, and in practice all sends
come from the hold loop (§4.6).

### 4.4 Bringing a session up

1. **TCP poke:** connect to `192.168.2.1:7001` (1.2 s timeout), write the BLE frame
   `SetPairingPIN("osmo")` with the shared identifier and message id `0x8092`, wait 400 ms, close. If
   the poke fails, carry on.
2. **base:** a random number in 0x1000..0xF000, 8-aligned (`& 0xFFF8`), new on every connect: reusing one
   base can leave the camera's session state wedged.
3. **Handshake:** pktType `0x00` with a 40-byte payload:
   `[base u16-LE] 64 00 64 00 c0 05 14 00 00 64 00 00 01 90 01 c0 05 14 00 00 64 00 14 00 64 00 c0 05 14 00 00 64 00 01 01 04 01 02`
   (window 100, MTU 1472 = `c0 05`). Up to 20 attempts of 350 ms. Any pktType `0x00` packet is the answer.
4. **Drain:** receive 5 × 400 ms, with an ACK after each.
5. **channel:** the u16-LE at bytes 8–9 of the camera's **first** packet after the handshake (not the
   handshake packet, with our sessionId). Then `seq = channel + 8`.

   Why the first and not the last. Bytes 8–9 of the camera's packets start out echoing our base, but once
   the camera starts its `pktType 0x02` stream they move along with it. **Verified on the A5P:** in 9
   sessions out of 9 the first packet returned the base. In one session the stream started during the
   drain, and by its end the value had moved `0x0c30` ahead. The camera dropped every command whose seq
   followed that value (§4.8). If the channel has moved, the log says so.
6. **ACK** (pktType `0x04`, seq 0, 26-byte payload):
   `[video: u16 c, u16 c, u32 0][download: u16 d, u16 d, u32 0][control: base, base, u32 0][00 00]`.
   `c` and `d` come from the camera's 34-byte pktType `0x01` packets: `c` = u16-LE @10, `d` = u16-LE @18.
   Without echoing `d` the camera cuts the manifest off halfway.

### 4.5 Registration

| # | frame | receiver | flags | payload | then |
|---|---|---|---|---|---|
| 1 | `0x00/0x81` device info | `0x48` | `0x80` | 62 bytes: `00 'A' 'P' 'P'`, zeros; `[41]=02`, `[50]=02`, `[51]=08` | receive 400 ms + ACK |
| 2 | `0x00/0x88` register / presence | `0x28` | `0x40` | `17 00 46 23 7c 41 50 50 00 00 00 00 00 02` | receive 400 ms + ACK |
| 3 | `0x03/0xDA` init | `0x03` | `0x40` | `05 ff ff ff ff` | receive 400 ms + ACK |

- `0x00/0x88` is presence sub-command `0x17` with ASCII `APP` at bytes 5–7. DJI Mimo varies bytes 2–4
  from one send to the next; a 15-byte variant `170008237b41505000000000000002` also exists.
- What `0x03/0xDA` means is unknown, but registration is not reliable without it.
- The `0x00/0x99` subscriptions only feed a status indicator; we do not send them.
- **Verified on the A5P:** `0x03/0xDA` gets no answer and `0x00/0x88` answers `18000000`. `0x00/0x81`
  usually gets no answer; once, in a session opened right after the previous one, it answered with 64
  bytes starting with ASCII `ac204` (`6163323034 00…00 0208 000000000000 0208 00…`), meaning unknown. The
  `0x00/0x88` reply came in every healthy session. Without it the session is deaf (§4.8): the datalink is
  reopened, once, with a new sessionId and base.

### 4.6 Playback mode

- **Enter:** `0x02/0x0c` → `0x01`, payload `01 01 00 01`. Wait up to 900 ms, up to 3 attempts.
- **Confirmation** is **bit 30** (`0x40000000`) of the u32-LE @0 in the camera's `0x02/0x80` push. The
  reply to `0x02/0x0c` itself only means "accepted".
- **Holding it.** Without a presence beat the camera drops out of playback after about a second. The hold
  loop: a ~500 ms tick (receive 200 ms, ACK, sleep 300 ms), `0x00/0x88` presence every 3 ticks, re-enter
  every 33 ticks. Listing, series expansion and downloads all run inside this loop.
- **Leave:** `0x02/0x0c` with payload `01 01 00 00`.
- **Never send** `0x02/0x8E`: polling parameters knocks the camera out of playback.
- Listing without playback mode works poorly: every query returns only the newest 45 records.
- The Pocket 3 and Action 4 may need `0x01/0x01`; the A5P does not, and the allowlist refuses it.

### 4.7 Pushes and camera requests over UDP (A5P)

All of these come unrequested from the start of every session, playback or live view; osmo-sync sends
nothing to get them.

- `0x02/0x80` at about 10 Hz: the playback bit; u32 @5 and @9 are the total and free space of the active
  storage in MiB (live view: §4.10, §8.2).
- `0x0d/0x02` from the **battery**, `0x05 → 0x02`, about once a second: the 34-byte payload of §2.7. u16
  @1 mV, i32 @5 mA (negative while the camera runs on its battery), u8 @20 charge in %. **Verified on the
  A5P** in live view: 3910 mV, −449 mA, 55 %. A Pocket 3 description reads byte 32 as charging (`00`
  no, `01` yes); on the A5P it was `00` in every capture, all taken on battery: not confirmed yet.
- `0x02/0xdc` from the camera, about 2.5 Hz, 40 bytes on the A5P: the storage list. u8 @2 is the number
  of stores, then one 18-byte record per store from @4:

  | offset in the record | field |
  |---|---|
  | +0 | store id |
  | +1 | state |
  | +2 | u32 total, MiB |
  | +6 | u32 free, MiB |
  | +10 | u32 photos left (photo mode) |
  | +14 | u32 seconds of recording left (video modes) |

  In every A5P capture: two stores. Record 0 is id `00`, state `02`, all figures 0: presumably the
  microSD slot, empty during these captures (to confirm with a card in). Record 1 is id `01`, state
  `01`, 48980 MiB total: the internal storage, with the same figures as `0x02/0x80`. osmo-sync reads
  `0x02/0x80` instead, which comes four times as often. The record layout follows a Pocket 3
  description (one 22-byte record there: total @6, free @10).
- `0x02/0x82`, `0x00/0xf1`: not decoded.
- Camera requests: `48→02 0x00/0x81` once a second, `88→02 0x00/0x74`, `28→02 0x00/0x88`. We do not
  answer them over UDP, and the camera works regardless.

### 4.8 Deaf session

**Verified on the A5P.** 23 s after the previous run the handshake succeeded, but:

- from the first milliseconds the camera streamed `pktType 0x02`: 3140 packets of 1472 bytes, against
  about 200 over a whole healthy session;
- not one of our commands got an answer (`flags 0xC0`): not `0x00/0x88`, not `0x02/0x0c`, not
  `0x00/0x26`. The camera's pushes and requests kept coming.

The cause is a seq outside the camera's receive window (§4.3, §4.4 step 5). Three layers of defence:

1. the channel is taken from the session's first packet;
2. no reply to `0x00/0x88` → reopen the datalink;
3. if no storage answered the list query, not even with an empty answer, `list`/`pull` fail with an
   error rather than report "0 files".

### 4.9 Camera clock (`--sync-time` only)

`0x00/0x6A` → `0x28`. Sent to `0x01`, the camera drops it silently.

```
01 00 | unix seconds u64-LE | UTC offset minutes i16-LE | len:u8 | IANA tz id ASCII
```

Sent after registration and before entering playback, followed by a 300 ms receive + ACK. The reply is
`C0 00 6A` with payload byte 0 = `0x00` for OK. The zone name comes from the `/etc/localtime` link
(macOS, Linux). This is the only command that changes camera state, so it is off by default.

### 4.10 Live view (`pktType 0x02`)

**Verified on the A5P** (December 2026; the measurements and the research receiver are in
`docs/research/LIVE_VIEW.md`; reassembly is `internal/datalink/video.go`).

**When it flows.** After the handshake and registration (§4.4, §4.5) the camera streams its preview
as `pktType 0x02` for as long as the session is **not** in playback mode (§4.6). Entering playback
stops it, which is why a healthy download session sees only about 200 such packets and a deaf one
thousands (§4.8). No extra command starts it; the stream needs the same ACKs as everything else
(§4.4 step 6), sent often enough that the camera's window never fills (100 packets, the value in our
handshake; inferred, not measured): at 350 packets a second that means at least every 250 ms. The
research receiver ACKs every 30 ms.

**Packet.** After the 8-byte udp hdr (§4.2) comes a 12-byte fragment header, then up to 1452 bytes
of one video frame:

```
fragment hdr (offsets after the udp hdr):
  0  u16-LE  varies; its value is what moves bytes 8–9 of the camera's packets (§4.4 step 5)
  2  u16-LE  the seq of the udp hdr again
  4  4×00
  8  u8      frame id, +1 per frame (wraps)
  9  u16-LE  bits 0–6   number of fragments of this frame
             bits 7–12  index of this fragment, from 0
             bits 13–15 constant within a frame, meaning unknown
  11 u8      constant within a frame, meaning unknown (mostly 0)
```

The udp hdr seq grows by 8 per packet. Every fragment but the last of a frame is full size (1472-byte
datagram).

**Reassembly.** Collect the fragments of a frame id by index; once all of them are in, concatenate
them in index order. A packet of another frame id ends the current frame: if it is still incomplete,
drop it, and drop the frames after it until the next keyframe (a P-frame refers to the one before).
The same holds when a frame id is skipped entirely; frame ids run on without a gap across mode
changes. Fragments of a frame arrive within a few milliseconds of each other.

**Frame.** Each reassembled frame starts with a 16-byte media header, then one H.264 access unit:

```
media hdr:
  0   00 00 01 ff  marker (it reads like a start code and a NAL header byte with the forbidden bit set)
  4   u32-LE       length of the access unit that follows (= frame length - 16; held in every frame)
  8   u32-LE       meaning unknown: the low u16 is constant (0x1190), the high u16 varies per frame
  12  u32-LE       timestamp, milliseconds: +33/+34 per frame at 30 fps, 1000.1 ticks a second over
                   34 s; it restarts at 0 when the camera changes mode (the next frame is a keyframe)
```

The access unit is in Annex B form (start codes, no length prefixes), in this order:

1. on keyframes, SPS (type 7) and PPS (type 8);
2. the slice: IDR (type 5) or non-IDR (type 1), one per frame;
3. an SEI NAL (type 6) with a buffering period that names SPS id 32, which the stream never sends;
4. an access-unit delimiter (type 9), at the end rather than the start.

Drop 3 and 4 before decoding: decoders reject or complain about them, and the picture does not
need them. What remains decodes as a standard stream. (Checked on 2,557 frames from two sessions:
every frame has the marker, its length field matches, and the order is as above.)

**Stream parameters (A5P, video mode):** H.264 High, level 3.2, 1280×720, 4:2:0, 8 bit, BT.709, limited
range, progressive; about 30 fps; a keyframe (IDR with SPS and PPS) every 30 frames, i.e. once a
second; I and P frames only (no B-frames, so no reorder delay); 3.7–4.1 Mbit/s, about 350 packets a
second; P frames around 16 KB, keyframes 17–36 KB, at most 25 fragments seen per frame.

**Timing.** The SPS carries no timing information; the media header's millisecond timestamp is the
only clock. A live viewer shows each frame as soon as it is complete and uses the timestamp for
statistics and to detect gaps (a jump of 491 ms when a recording started, 2,092 ms across the pause
while a photo was saved). A viewer joining mid-stream waits up to a second for the next keyframe.

**Verified:** 303 of 303 frames complete in 10 s and 1020 of 1020 in 34 s at about a metre, 30.00
fps; glass-to-glass latency about 115 ms through ffplay on a Mac. Not yet known: behaviour at
distance and under loss, and whether the preview changes with the recording mode.

**No second Bluetooth connection during the session (verified on the A5P).** While the datalink runs,
the camera does not advertise and does not accept a new Bluetooth connection, even after the wake's
link is closed: a separate R-SDK link (§10) cannot be opened alongside the live view. How DJI Mimo
controls the camera meanwhile is not established yet; DUML control frames over the datalink are the
likely way (refused by the allowlist today, §8).

---

## 5. Media list

### 5.1 Query `0x00/0x26` → `0x01`

A 42-byte payload:
`4a 00 2a 10 <ctr u16> 00000000 <cursor u32> 2d 00 0d 01 00 ffffffffffffffff 00 01 00×13`

| byte | field |
|---|---|
| `@4` | query counter: 1 = SD, 2 = internal. The camera echoes it in the reply |
| `@10–13` | u32-LE cursor: `0x00000001` newest on SD, `0x40000001` newest on internal, otherwise a handle (the page older than it) |
| `@14` | page size, `0x2d` = 45 |

Lifecycle frames, also `0x00/0x26` → `0x01`, counter at `@4`:
- release `4a 04 0e 10 <ctr u16> 00000000 01000000` (14 bytes) closes the transfer for that counter;
- proceed `4a 02 0f 10 <ctr u16> 00000000 0000000000` (15 bytes) is sent when the counter got only a
  `4A 03` state frame and no data.

### 5.2 One page

query(ctr 1, SD cursor) → wait for the answer → release(1) → query(ctr 2, internal cursor) → wait →
release(2). Release goes out once the answer is in, not on a timer. Everything runs on the hold-loop
ticks (§4.6).

- The camera first answers the query with a `0x00/0x26` frame: first byte `00` means accepted, `d8`
  "not ready".
- Right after entering playback the SD may answer empty; it is asked once more.
- **Verified on the A5P:** with no card, SD answers `d8` and then a start frame with no data (EMPTY), both
  times. So `d8` plus an empty answer means "no card".
- A storage that stays silent (not even a start frame) is waited for up to 15 ticks (SD) or 6 ticks
  (internal), then released. A whole page takes at most 16 s.

### 5.3 Reply `0x00/0x27`

Payload = `[10-byte sub-header][chunk]`. Filter on the `0x00/0x27` command, not on a `4A 01` prefix.

| off | field |
|---|---|
| +0 | `0x4A` |
| +1 | sub-type: `0x04` start · `0x01` data · `0x03` state |
| +2 | u16-LE: low 12 bits = length, `0x1000` = **last chunk** |
| +4 | u16-LE query counter |
| +6 | u16-LE chunk seq (resets every page) |
| +8 | 2 bytes |

Reassembly: `payload[10:]` of every data chunk for the counter, in arrival order. Frames are found in the
UDP stream at `0x55` with both CRCs checked and skipped whole by their length (a frame inside another
frame's payload does not count). Answer states:

- data and the last flag → DONE;
- data without it → STREAMING;
- only `start` → EMPTY (the storage is empty);
- only `state` → WAITING: send proceed;
- nothing → SILENT.

### 5.4 Manifest record (CompositePack)

The reassembled manifest starts with a u32-LE record count. **The A5P writes the real count there** (37
for 37 records), but firmware writing `0` has been seen, so records are counted by parsing and this field
is only cross-checked.

Length-prefixed fields:

```
1a <total:u8> 00 00 00 01 <ascii total-6>   media path "DCIM/…/<base>" without extension   ← record anchor
1a <total:u8> 00 00 00 02 <ascii>           thumbnail path "MISC/THM/…"
0d <len:u8> <ascii>                          file name "<base>.<ext>"
```

The A5P field order is `head · media path · thumb path · enum block · filename`. A record is searched for
only between the end of the previous path and the start of the next. No field depends on the file name
prefix (`DJI_`, `CAM_` and so on).

`T` is the offset of the `19 06` tag. It is preceded by the marker `[03|00][ff|fe]` (`03` video, `00`
photo; `ff`/`fe` normal/favourite). On the A5P, `T` sits exactly at `(start of the 1a…01 field) − 7`.

| field | where |
|---|---|
| mtime (FAT/DOS, 2 s steps) | u32-LE @ T−18 |
| file size | u32-LE @ T−14 |
| handle | u32-LE @ T−10 |
| duration, s (video) | u16-LE @ T−6 |
| fps code (video) | u8 @ T−4 |
| resolution code (video) | u8 @ T−3 |
| type (`03` MP4, `00` JPEG, `04` panorama) | u8 @ T−2 |
| normal / favourite (`ff`/`fe`) | u8 @ T−1 |

- **Frame-rate codes:** `02` 25, `03` 29.97/30, `05` 50, `06` 60, `07` 119.88/120, `0a` 100. **Resolution
  codes:** `0a` 1920×1080, `0c` 1920×1440, `10` 3840×2160, `2d` 2688×1512, `42` 1080×1920, `43`
  1512×2688, `5f` 2688×2016, `67` 3840×2880, `69` 1080×1080, `6a` 2160×2160, `6b` 3072×3072, `6c`
  1728×3072, `7d` 3840×3840. **Verified on the A5P** against ffprobe on the downloaded files: frame-rate
  codes `03 05 07 0a`, resolution codes `0a 2d`. Other models also store the rate as a rational
  (`u32 num`, `u32 den` = 1000 or 1001) inside the record; in A5P records a scan for it also hits
  unrelated bytes, so the code comes first and the rational is only a fallback for unknown codes.
- Photo width and height cannot be read from the A5P manifest: in its layout those offsets fall inside
  the path.
- The proxy size field (`T+28` in other layouts) also lands inside the path string on the A5P and is not
  used.
- Handles in one list follow `base + seq × step`. A line fitted over the whole list weeds out false
  matches of the scanner and gives the handle used to expand series (§5.7).
- **Verified on the A5P:** the FAT mtime agrees with the time in the name within 2 s on every record. The
  photo size from the manifest matched `Content-Length`.

**The date folder** comes from the first 14 digits `YYYYMMDDhhmmss` of the name
(`DJI_20261204144000_0118_D.MP4`), otherwise from the FAT mtime. Dates from names follow the camera's
clock.

### 5.5 Files over 4 GiB

For videos over 4 GiB the u32 size is `0`. Only such records carry a `14 <u64-LE>` field with the full
size; where it sits in the record varies. **Verified on the A5P:** for two files the field gave
5,342,111,962 and 5,519,774,968 bytes, and both matched `Content-Length` over HTTP. The size is still
taken from `HEAD`; the field is only cross-checked, and `pull` prints the result
(`size check (>4 GiB field) … MATCH`).

### 5.6 Storages and paging

- SD: ctr 1, `storage=0`, handles from `0x00040000`. Internal: ctr 2, `storage=1`, handles from
  `0x40040000`. Handle step `0x10`.
- A record's storage is the one its reply counter belongs to.
- The next page's cursor is per storage: **the lowest handle in that storage's part of the page**. The
  first page has no upper bound (its selector is not a handle); later pages only take handles below the
  current cursor. Adjacent pages overlap by one record; deduplicate by `store:path`.
- A storage has an older page if its cursor moved and its part of the page was cut short (fewer records
  than declared) or, without an end marker, filled the page. The end marker is `0c 01 0d` in the
  reassembled manifest.
- A storage left unanswered 2 pages in a row is given up on. At most 400 pages overall.

### 5.7 Series: bursts, interval shots, looping recordings

A series `…_0135_D_001.JPG`, `_002`, … appears in the list as a single record, the lead. A lead is any
file named `<base>_NNN.<ext>`, and not necessarily `_001`: a looping recording keeps only its newest
chapters, and the lead is the oldest of those (for example `_026`).

**Expansion** is the same `0x00/0x26`, in group mode:

| byte | value |
|---|---|
| `@4` | counter 1 |
| `@10–13` | the lead's fitted handle (`base + seq × step`) |
| `@14` | frame limit, 120 |
| `@16` | `0x10` (group mode) |
| `@39` | `0x01` |

The other bytes follow `4a002a10 0100 00000000 <handle> <limit> 00 10 01 00 ff×8 00 01 00×11 01 00 00`.

- release(1) goes out one tick after the query.
- Collection ends when every stream is closed (a state frame, or a start with no data, with data on at
  least one stream), or the path count has not changed for 5 ticks, or after 4 s.
- The reply is a small manifest of the same structure. Keep the files with the `base` prefix,
  deduplicate by path, sort by `NNN`. The reply may include neighbouring files, and the camera repeats
  looping-recording chapters until it fills the limit.
- All chapters of a looping recording carry the one group handle.
- **Verified on the A5P:** burst `DJI_20261208211242_0135_D` — one query, 9 frames `_001…_009`, all with
  a size (2.7–3.0 MiB).

### 5.8 Dumps

`--dump-manifest FILE` writes the raw DUML frames in arrival order: our `0x00/0x26` (query, group,
release, proceed), the camera's `0x00/0x26` answers and the `0x00/0x27` chunks. `list --replay FILE`
decodes such a file without a camera: each of our queries opens a new answer for its counter. Real A5P
dumps live in `internal/manifest/testdata/`.

---

## 6. Downloading

- `GET http://192.168.2.1/v2?storage=N&path=DCIM/DJI_001/DJI_…_D.MP4`. The path is not escaped.
- Always `Connection: close`. 5 s connect timeout; a read may not stall for more than 20 s.
- The client can only send `GET` and `HEAD`, and only to `/v2?`.
- Resuming: the file is written to `<name>.part`; a retry sends `Range: bytes=<off>-` and expects `206`. A
  `200` to a ranged request means writing the file from scratch.
- HTTP `404`/`500` and cuts in the middle of a long transfer can be transient. Retry with a pause of
  0.75 s × the number of attempts in a row without progress; give up after 5 such attempts in a row, and
  after 20 resumes overall. A stalled file is skipped and resumes on the next run.
- The datalink stays in the hold loop while downloading (§4.6).
- **`.LRF` proxies** are not listed in the manifest. The path is the media path with `.LRF` as the
  extension. `HEAD` first; a `404`/`500` is asked again once, a second later.
- `.DNG` (JPEG+RAW) and `.WAV` (backup audio) are not listed either, and are not downloaded.
- **Verified on the A5P:** about 80 MiB/s; every video has an `.LRF`; resuming from `.part` works.

---

## 7. Osmo Action 5 Pro constants

| what | value |
|---|---|
| model id / product type | `0x15` / `235` |
| BLE name | `OsmoAction` |
| datalink | UDP 9004 + TCP 7001 poke |
| Wi-Fi | WPA2, SSID `OsmoAction`, camera at `192.168.2.1` |
| paths | `DCIM/DJI_001/DJI_<YYYYMMDDhhmmss>_<NNNN>_D.<ext>`; with the suffix setting on, `DCIM/DJI_001_OA5/…_D_DOA5.<ext>` |
| storages | SD `0x00040000`, internal `0x40040000`, step `0x10`; `storage` 0/1 |
| proxies | `.LRF` |

---

## 8. Command set: read-only

Every frame goes through the allowlist (`internal/safety`, `Policy.CheckRaw`) right before it is sent.
Only what is listed below passes, with receiver, flags, transport and payload all checked.

| transport | set/id | receiver | purpose |
|---|---|---|---|
| BLE | `0x00/0x2b` `04 00`; `01 01` only with `--keepalive` | `0xF0` | open the session / keepalive |
| BLE | `0x07/0x45` (exactly two PackStrings) | `0x07` | pairing |
| BLE | `0x53/0x10` `00 00 00 00` | `0x1C` | wake |
| BLE | `0x07/0x07`, `0x07/0x0e`, empty payload | `0x07` | SSID and password |
| BLE | `0xC0` replies to the camera's requests | — | without them the camera drops the link |
| TCP 7001 | a `0x07/0x45` frame | — | poke |
| UDP | `0x00/0x81`, `0x00/0x88`, `0x03/0xDA` | `0x48`, `0x28`, `0x03` | registration |
| UDP | `0x02/0x0c`, only `01 01 00 01` and `01 01 00 00` | `0x01` | enter/leave playback |
| UDP | `0x00/0x26`: list query, group query (ctr 1), proceed, release | `0x01` | list and series |
| UDP | `0x00/0x6A` **only with `--sync-time`** | `0x28` | camera clock (§4.9) |

**Refused in any direction, including as `0xC0` replies:**
- `0x00/0x28` delete;
- `0x02/0xBF` favourite;
- `0x02/0x01`, `0x02/0x02` shoot, record, work mode;
- `0x02/0xE1` shooting mode;
- `0x02/0x8E` camera parameters;
- `0x00/0x6A` clock, unless `--sync-time` is set;
- `0x01/0x01` Pocket 3 playback control;
- `0x08/0x78` RTMP;
- `0x07/0x47` ConnectToWiFi.

`TestCapturedFramesClassification` runs all 39 captured frames through the allowlist: delete, shoot,
modes and parameters are refused under every flag combination.

### 8.1 Profiles: R-SDK frames

R-SDK frames (§10) go through a second allowlist, `safety.CheckRSDK`, under a **profile** that the
operation chooses. `Policy.CheckRaw` above refuses every R-SDK frame, so `scan`, `pair`, `list`, `pull`
and `sync` cannot send one; `CheckRSDK` refuses every DUML frame.

Each rule is a narrow template: the command set and id, exactly one cmd_type, the exact payload length
and every payload byte, with this install's device id and MAC where the payload carries them. The frame
header must have version 0, no encryption and zero reserved bytes, and hold exactly one frame.

| profile | used by | frames |
|---|---|---|
| `status` | `status`, `status --watch` | `00/19` connection request (cmd_type `02`, verify mode 0 or 1, verify data ≤ 9999); `00/19` ack of the camera's request (cmd_type `20`, our device id, rest zero); `1D/05` status subscription, exactly `03 14 00 00 00 00` (cmd_type `00`) |
| `control` | `shutter`, `record`, `photo`, `mode`, the UI's Camera control | everything `status` allows, and: `1D/03` record, cmd_type `02` only, our device id · `00` start or `01` stop · 4 zero bytes; `1D/04` mode switch, cmd_type `02` only, our device id · one of `01 05 00 02 0A 28` · `01 47 39 36` |

**Refused under every profile:** `00/17` GPS, `00/1A` sleep and wake, `00/11` key reports, a mode switch
to live streaming (`1A`), UVC (`23`), subject tracking (`34`) or any other code, and every command not
listed. Delete, format, factory reset, firmware and Wi-Fi or network settings have no R-SDK frame on the
list at all. The tests in `internal/safety/rsdk_test.go` change every payload byte (to every value for the control
frames), every length and every cmd_type of the allowed frames and check that only the listed variations
pass, under the right profile only.

### 8.2 Live-view control: DUML frames on the datalink

While the live view runs (§4.10) the camera offers no Bluetooth connection, so its controls travel as DUML
on the datalink, as DJI Mimo sends them. These frames go through a third check, `safety.CheckLiveControl`,
which only the live-view session calls. `Policy.CheckRaw` above keeps refusing all of them, so `scan`,
`pair`, `list`, `pull` and `sync` cannot send one.

Every allowed frame is one 14-byte template, `55 0e 04 66 02 01 SS SS 40 02 <id> <arg> CC CC`: app (`02`)
to camera (`01`), flags `40`, command set `02`; only the DUML seq `SS SS` and the CRC16 `CC CC` vary. Each
is wrapped in the usual type-`0x05` datalink packet with its routing header (§4.2).

| command | `<id> <arg>` | DJI Mimo's frame (from a capture) |
|---|---|---|
| record start | `02 01` | `55 0e 04 66 02 01 96 f8 40 02 02 01 66 de` |
| record stop | `02 00` | `55 0e 04 66 02 01 25 f9 40 02 02 00 a4 0a` |
| photo | `01 01` | `55 0e 04 66 02 01 8f fc 40 02 01 01 dd be` |
| mode video | `e1 01` | `55 0e 04 66 02 01 01 fd 40 02 e1 01 00 60` |
| mode photo | `e1 05` | `55 0e 04 66 02 01 0b fc 40 02 e1 05 6e 04` |
| mode slow motion | `e1 00` | `55 0e 04 66 02 01 87 fd 40 02 e1 00 d1 6c` |
| mode timelapse | `e1 02` | (ours) `55 0e 04 66 02 01 1f a0 40 02 e1 02 9f 20` |
| mode hyperlapse | `e1 0a` | (ours) `55 0e 04 66 02 01 26 a0 40 02 e1 0a 74 4e` |
| mode SuperNight | `e1 28` | (ours) `55 0e 04 66 02 01 2d a0 40 02 e1 28 41 61` |

The record argument is `01` start, `00` stop (the other way round from R-SDK, §10.7). The mode codes are
those of §10.5, the same six the R-SDK control profile allows. DJI Mimo was not seen selecting the last
three; the frames shown for them are osmo-sync's own. All nine were verified on the A5P: each answered `00`
and the status confirmed it.

The camera answers each command with flags `c0` and payload `00` when it accepts it (0.3–0.6 s for record
start and mode, about 15 ms for record stop and a photo). The status confirms a mode within about 0.6 s,
recording within 0.8 s, the end of a recording within 1.5 s and a photo at once. The preview keeps
running; it pauses about 0.5 s at a mode change and about 2 s while a photo is saved (@2 = `84`), and
in photo mode it is 960×720. A command may be sent again with the same DUML seq when the answer is
late, as DJI Mimo does; the camera answers each copy. The photo command is never sent twice.

The result shows in the `0x02/0x80` push (§4.7), which the camera sends at about 10 Hz on every datalink
session:

| offset | meaning |
|---|---|
| @0 | `01` idle; `+40` record start requested, `+80` recording, `c0` stopping; `+08` taking a photo |
| @2 | `80` idle, `88` finishing a video, `84` saving a photo |
| @13 | u16 LE photos left (photo mode) |
| @17 | u16 LE seconds of recording left (video modes) |
| @29 | u16 LE seconds recorded |
| @57 | the mode (§10.5) |

`02/18` (video resolution and frame rate), `02/8E` (parameters) and every other command stay refused.
`internal/safety/livecontrol_test.go` pins the nine frames above, changes every field to every value and
checks that only the listed commands pass.

---

## 9. Verified on the Osmo Action 5 Pro (December 2026, macOS 26.7.2, Apple Silicon)

| step | result |
|---|---|
| scan, GATT | advertises `OsmoAction`, id `0x15`; `fff3/fff4/fff5`; writes up to 512 bytes |
| pairing | `00 02` → confirmation → `0x07/0x46`; then `00 01`; wake answers `e0` |
| Wi-Fi | joins on the first or second attempt, address `192.168.2.132`; restored by power-cycling Wi-Fi |
| datalink | handshake on 9004 at the first attempt; `0x00/0x88` always answered, `0x00/0x81` once (below); playback confirmed at the first attempt |
| hold loop | one continuous loop (presence every ~1.5 s, playback every ~16.5 s) held a session through a ~8-minute, 26 GiB download of 30 files |
| channel drift | in a session opened shortly after the previous one, @8 had already moved from the base (`e698` → `f238`); with seq following the first channel the session was healthy (§4.4 step 5) |
| list | 37–49 internal files in ~2 s, one page; SD without a card: `d8` + EMPTY |
| series | a 9-frame burst expanded with one query |
| >4 GiB | the `14 <u64>` field matched `Content-Length` |
| download | ~80 MiB/s, skip by name and size, `.part` resume |
| deaf session | one occurrence; cause and defence in §4.8 |
| R-SDK status | pairing with the code on the camera screen, then reconnection without a prompt; `1D/02` mode, state, battery, free space and photos / time left match the camera; no `1D/06`; `list` and `sync` right after `status` work as before (§10.6) |
| R-SDK control | record start and stop answered with ret `00`; a photo; all six selectable modes, switched without an answer to `1D/04`; the shutter in video and photo mode (§10.7, §10.8) |

Not verified on the A5P: an SD card, a list longer than one page (45 files per storage), looping
recordings, the Linux and Windows Wi-Fi backends.

---

## 10. R-SDK: the camera as a Bluetooth remote sees it

Besides DUML, the camera speaks DJI's remote-control protocol, R-SDK, on the same GATT service: frames
are written to `fff5` (write without response) and arrive as notifications on `fff4` (§2.2). It needs
no Wi-Fi. osmo-sync uses it for the camera's status (`status`) and, under the control profile (§8.1),
for its shutter and modes (`shutter`, `record`, `photo`, `mode`).

A session, in short: connect as a remote (§10.2; the first time the user confirms a code on the camera
screen), subscribe to the status pushes (`1D/02`, §10.3), then, for control, send one command at a time
and watch the status for its effect (§10.7). Closing the Bluetooth connection ends the session; nothing
is left set on the camera except what the command did.

### 10.1 Frame

| offset | size | field |
|---|---|---|
| 0 | 1 | SOF `0xAA` |
| 1 | 2 | u16 LE: bits 0–9 the frame length (header, payload and CRC32), bits 10–15 the version (0) |
| 3 | 1 | cmd_type: `00` no response wanted, `01` response optional, `02` response required; `20`, `21` responses |
| 4 | 1 | encryption (0) |
| 5 | 3 | reserved (0) |
| 8 | 2 | u16 LE sequence number; a response carries the request's |
| 10 | 2 | CRC16 over bytes 0–9 |
| 12 | 1 | command set |
| 13 | 1 | command id |
| 14 | n | payload |
| 14+n | 4 | CRC32 over bytes 0 to 13+n |

Overhead 18 bytes, at most 1023 in all. Both CRCs are reflected, start from `0x3AA3` and have no final
XOR: CRC16 with polynomial `0xA001` (reflected `0x8005`), CRC32 with `0xEDB88320`. A frame may arrive in
several notifications; a stray `0xAA` is told from a frame start by the header CRC16.

A worked example, the status subscription (§10.2 step 5) with sequence number 1 (pinned by
`TestDocExample` in `internal/rsdk`):

```text
aa 18 00 | 00 | 00 | 00 00 00 | 01 00 | 51 1e | 1d 05 | 03 14 00 00 00 00 | 5a ed 8f a5
SOF len  | type| enc| reserved | seq   | CRC16 | 1D/05 | payload           | CRC32
```

Length `0x0018` = 24 bytes (18 overhead + 6 payload), version 0. CRC16 over the first 10 bytes is
`0x1E51`, stored little-endian; CRC32 over the first 20 bytes is `0xA58FED5A`.

### 10.2 Connection

A remote identifies itself with a 4-byte device id and a 6-byte MAC. osmo-sync mints both at random
(a non-zero id, a locally administered unicast MAC) the first time it needs them and keeps them in the
config file (mode `0600`). They are masked as `xx` in `--debug` logs.

1. We send `00/19`, cmd_type `02`, 33 bytes: device id (u32 LE) · `06` · MAC padded to 16 bytes ·
   firmware u32 `0` · connection index `0` · verify mode (`0` reconnect a known remote, `1` pair a new
   one) · verify data u16 LE (random, ≤ 9999) · 4 reserved bytes.
2. The camera answers (cmd_type `20`) with its device id and a result byte at offset 4.
3. The camera then sends its own `00/19` request with verify mode `2` at offset 26 and the outcome at
   offset 27: `0` accepted. When pairing, the camera first asks the user to confirm on its screen,
   showing the verify data from step 1 as a code; the request comes once they do (osmo-sync waits up
   to 40 s, and prints the code). Verified on the A5P: a reconnection (mode 0) is accepted without a
   prompt.
4. We answer it with cmd_type `20` and the camera's sequence number: our device id, `00`, 4 zero bytes.
5. We subscribe to the status pushes: `1D/05`, cmd_type `00`, `03 14 00 00 00 00` (push periodically
   and on change, at 2 Hz).

If the camera stays silent for more than 2 s, osmo-sync subscribes again. If a reconnection (mode 0)
is refused, osmo-sync asks to pair (mode 1) once; the camera may have forgotten the remote.

How many remotes the camera remembers, and whether pairing it with DJI Mimo or a DJI Mic makes it
forget them, is not documented in any reference and has not been checked.

### 10.3 Status push `1D/02` (38 bytes)

| offset | size | field |
|---|---|---|
| 0 | 1 | mode (§10.5) |
| 1 | 1 | state: `00` screen off, `01` live view, `02` playback, `03` capturing (recording or taking a photo), `05` pre-recording |
| 2 | 1 | resolution code |
| 3 | 1 | frame-rate code |
| 4 | 1 | stabilisation code |
| 5 | 2 | u16 LE recording time, seconds |
| 13 | 2 | u16 LE timelapse duration |
| 15 | 4 | u32 LE free space, MB |
| 19 | 4 | u32 LE photos left (photo mode only; 0 in the others, A5P) |
| 23 | 4 | u32 LE recording time left, seconds (0 in photo mode, A5P) |
| 28 | 1 | power: `00` on, `03` asleep |
| 29 | 1 | the mode the camera is switching to |
| 30 | 1 | overheat: `0` normal, `1` warm, `2` too hot to record, `3` shutting down |
| 37 | 1 | battery, percent |

### 10.4 Text push `1D/06` (46 bytes)

`01` · length · mode name in 21 bytes (as the camera shows it, e.g. `VIDEO`) · `02` · length · mode
parameters in 21 bytes (e.g. `4K 60fps`). Strings are padded with zeros. **The A5P does not send it**
(only `1D/02`, about every 0.5 s); osmo-sync decodes it if a camera does, but does not wait for it.

### 10.5 Mode codes

| code | mode | `mode` name | selectable (§10.7) | on the A5P |
|---|---|---|---|---|
| `00` | slow motion | `slow_motion` | yes | works |
| `01` | video | `video` | yes | works |
| `02` | timelapse | `timelapse` | yes | works |
| `05` | photo | `photo` | yes | works |
| `0A` | hyperlapse | `hyperlapse` | yes | works |
| `1A` | live | | no | |
| `23` | UVC (webcam) | | no | |
| `28` | SuperNight (low-light video) | `supernight` | yes | works |
| `34` | subject tracking | | no | |

The status reports every code; only the selectable ones can be sent. The A5P switches to each of the six
(verified).

### 10.6 Alongside DUML

The R-SDK link and the DUML/Wi-Fi path are never open at the same time. Running both at once on one
Bluetooth connection has been reported to drop the connection and to leave the camera showing a remote
that the app cannot find. osmo-sync opens R-SDK on a Bluetooth connection of its own, without the
`01 00` arm write and without answering DUML requests, closes it when the operation ends, and refuses
to read the status while a Wi-Fi connection is open (`media_connected`). Whether `sync` works as before
right after `status` works as before (verified on the A5P).

### 10.7 Control: record, photo, mode

Sent only under the `control` profile (§8.1), always with cmd_type `02`: the camera must answer.

| command | payload | answer |
|---|---|---|
| `1D/03` record | device id u32 LE · action · 4 zero bytes (9 bytes) | ret code (1 byte), `0` accepted |
| `1D/04` mode switch | device id u32 LE · mode (§10.5) · `01 47 39 36` (9 bytes) | ret code · 4 reserved bytes |

The record action is **`00` start, `01` stop**: the other way round from DUML. In photo mode, start takes
a photo. In the code these bytes exist only as `rsdk.RecordCtrlStart` and `rsdk.RecordCtrlStop`
(`TestControlEncoding`); the public API has `RecordStart` and `RecordStop`.

There is no separate photo or shutter command. osmo-sync's **shutter** (`shutter`, `space` in the UI)
does what the camera's button does, chosen from the status: in photo mode (`05`) a photo, that is
`1D/03` start; otherwise `1D/03` stop if the camera is recording, else start. It makes the same checks
as `photo` and `record` below.

osmo-sync checks the camera's status (§10.3) before sending, and sends nothing when the command does not
fit:

| command | refused when |
|---|---|
| record start | already recording (state `03` or `05` outside photo mode); photo mode; capturing; overheat ≥ 2; no free space (or no recording time left, in video mode); asleep |
| record stop | not recording; asleep |
| photo | not in photo mode (`05`); capturing; no free space or no photos left; asleep |
| mode | capturing; asleep; a mode not on the list (nothing sent, no error, if the camera is already in it) |

Then it waits for both the answer (up to 5 s) and the status showing the result: recording or not
(6 s), the new mode (8 s), a photo by state `03` or a change in photos left (5 s). The status decides:
**the A5P switches modes without answering `1D/04`** (verified), so a command the status confirms
succeeds without an answer; a non-zero ret code fails at once; no answer and no change is `not_acked`,
an answer without the change `not_confirmed`. A photo may leave no trace in a 2 Hz status, so an
answered but unconfirmed photo is a warning, not an error. The A5P answers `1D/03` with ret `00`
(verified). Nothing ever stops a
recording on its own: when osmo-sync exits, the camera keeps recording.

### 10.8 Verified on the A5P

| what | result |
|---|---|
| pairing (verify mode 1) | the camera shows the code and asks to confirm; then sends its verify-mode-2 request with `0` |
| reconnection (verify mode 0) | accepted without a prompt |
| `1D/02` | about every 0.5 s; mode, state, battery, free space, photos left (photo mode) and time left (other modes) match the camera |
| `1D/06` | never sent |
| `1D/03` start, stop | answered with ret `00`; the status shows the recording start and end |
| `1D/03` start in photo mode | takes a photo |
| `1D/04` | the camera switches to each of the six selectable modes, the status shows the new mode, **no answer** |
| shutter (§10.7) | a photo in photo mode, start and stop in video mode |
| `list`, `sync` after an R-SDK session | work as before |
