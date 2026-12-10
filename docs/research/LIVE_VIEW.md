# Live view from the Osmo Action 5 Pro: feasibility study

Status: research only, December 2026. Nothing here is implemented, and nothing was sent to the camera
for this study. Branch `research/live-view`.

Confidence tags used throughout:

- **known**: verified on hardware by us, or stated plainly in a source we read;
- **inferred**: follows from several independent facts, not observed directly;
- **guess**: plausible, no evidence. Treat as a hypothesis to test.

References to `reference/...` are local research checkouts (git-ignored): Osmosis at `0de3bfc`
(MIT), DJI-Remote at `8b264c2` (MIT, with DJI-EULA material). All protocol descriptions below are in
our own words; no code was copied.

## TL;DR

| option | verdict | latency (end to end) | blocker |
|---|---|---|---|
| **A. Wi-Fi live view over the datalink (what DJI Mimo shows)** | **likely feasible, unproven** | 100–250 ms (guess) | the framing of `pktType 0x02` is unknown; needs one capture |
| B. Camera pushes RTMP to a server inside our app | feasible on paper, **conflicts with our rules** | 0.5–2 s (guess) | joining a router Wi-Fi (`0x07/0x47`) is a network-settings write; the camera's own AP goes away |
| C. USB webcam (UVC) | works today with any UVC client; not our product | 100–250 ms (guess) | cable; the camera is a webcam, no BLE/Wi-Fi features meanwhile (unknown) |

**Recommended path: option A.** The A5P already streams `pktType 0x02` (1472-byte, high-entropy
datagrams) to us on the datalink we open today, as long as we do not put it into playback mode. One
public project names that packet type "video, H.264/H.265". The smallest experiment that settles the
question needs **no new command**: open the datalink as `osmo-sync` does now, skip the playback
request, record `0x02` for 10 s, and look for an H.264/H.265 bitstream offline
(`docs/research/live-view/stream_probe.py`). See [Spike plan](#spike-plan).

## 1. What we already know from our own work

These facts come from osmo-sync's own A5P sessions and code, not from other projects.

1. **The camera streams `pktType 0x02` on the datalink.** (known) `docs/PROTOCOL.md` §4.2 table:
   "1472-byte packets of high-entropy data (presumably video)". 1472 is exactly the MTU our handshake
   offers (`c0 05`, `internal/datalink/packet.go:83-90`).
2. **It streams heavily when we are not in playback, and little when we are.** (known numbers,
   inferred cause) `docs/PROTOCOL.md` §4.8: in a *deaf* session, where none of our commands got
   through, so the camera never entered playback, it sent 3140 `0x02` packets (≈ 4.6 MB) "from the first
   milliseconds"; a healthy session, which enters playback within seconds, sees about 200. In 1 session
   of 9 the stream started during the 2-s drain, before registration (§4.4 step 5). Entering playback
   mode switches the camera from its live view to its playback screen; the obvious reading is that
   `0x02` is the live preview and it stops when the preview stops. If the deaf session lasted 10–20 s,
   4.6 MB is 2–4 Mbit/s, a typical phone-preview bitrate (the session length was not logged: estimate).
3. **The transport already has a "video" window, and we already acknowledge it.** (known) The ACK we
   send carries three window groups: video, download, control (`docs/PROTOCOL.md` §4.4 step 6,
   `internal/datalink/packet.go:98-108`). We echo the camera's video cursor (u16 @10 of its 34-byte
   `0x01` packets, `internal/datalink/transport.go`). Osmosis documents the same cursor as "the peer's
   reliable video window end" and notes the camera "holds off streaming until its window is
   acknowledged" (`reference/osmosis/app/src/main/java/dev/konraditurbe/osmosis/net/DumlTransport.kt:64-67`).
   Osmosis's ACK is described as 34 bytes: that is our 26-byte body plus the 8-byte header, the same
   layout.
4. **Our handshake was replayed from a DJI Mimo capture** (known, `packet.go:83-84`). It declares
   per-channel parameters: window 100 (`64 00`), MTU 1472 (`c0 05`), 20 (`14 00`; djictl calls it a
   20 ms interval). The camera has no way to tell us from Mimo at this layer, which is why it starts
   streaming to us.
5. **Our debug log already records every received datagram in full.** (known)
   `internal/datalink/transport.go:178` calls `debuglog.Bytes("UDP<", ...)`, which hex-dumps the whole
   buffer without truncation (`internal/debuglog/debuglog.go:81-100`). So `osmo-sync --debug session`
   captures `0x02` payloads today, with no code change. None of our saved logs contain any: the debug
   logs we kept are from BLE work.
6. **R-SDK control and the DUML/Wi-Fi path are never open at the same time** in osmo-sync (known
   policy, `docs/PROTOCOL.md` §10.6): running both on one Bluetooth connection has been reported to
   drop it. Whether R-SDK on a separate connection works *while a Wi-Fi datalink is up* is untested.

## 2. Q1: Wi-Fi live view as DJI Mimo shows it

**Transport and channel.** (inferred, medium-high) The live view rides the same UDP datalink on 9004
that we use for media, as datalink packet type `0x02`. Evidence:

- our own observations above (§1, items 1–3);
- djictl, a CC0 Go project for DJI Osmo devices, names datalink type `0x02` "video" and describes it
  as H.264/H.265 video packets (`pkg/djiwifi/message_type.go` in
  https://github.com/xaionaro-go/djictl). It defines only one UDP port, 9004
  (`pkg/djiwifi/constants.go`);
- no project we found uses a separate port, RTSP or RTP for the preview. The A5P's only other open
  ports we know of are TCP 7001 (the poke) and HTTP for downloads (`docs/PROTOCOL.md` §4, §6).

What is **not** known:

- **Framing inside `0x02`.** Whether there is an inner header (frame number, fragment index, timestamp)
  before the bitstream, and whether the bitstream is Annex-B (`00 00 00 01` start codes) or
  length-prefixed. Nobody public documents it: not Osmosis (`MEDIA_PROTOCOL.md:657-662` lists no
  `0x02`), not DJI-Remote, not djictl (it names the type and stops there), not node-osmo or Moblin
  (both only drive RTMP). **Unknown.**
- **Codec, resolution, bitrate.** djictl's comment allows both H.264 and H.265. Phone previews from
  DJI cameras are commonly 720p-ish, a few Mbit/s (guess). Our 2–4 Mbit/s estimate above is the only
  number we have.
- **Reliability.** The transport has a window and an ACK; whether lost `0x02` packets are
  retransmitted (a reliable window) or skipped is unknown. Osmosis's comments call all three windows
  "reliable" (DumlTransport.kt:159-162), which suggests retransmission (inferred, low).

**Start and stop.** (inferred, medium)

- *Start:* apparently implicit. The camera starts sending `0x02` once the datalink is up, the camera
  is in a capture mode (its status byte "live view", `docs/PROTOCOL.md` §10.3), and we acknowledge the
  video window. This is what our deaf session showed.
- *Stop:* entering playback (`0x02/0x0c 01010001`, already in our allowlist) stops or nearly stops it
  (§1 item 2); closing the datalink stops it.
- djictl has an extra datalink handshake with the ASCII magic `RMVT`, commented as "triggers video
  streaming" (`pkg/djiwifi/constants.go`, `controller.go` `SendVideoHandshake`). We have never sent it
  and the A5P streamed without it. It is a candidate only if a no-playback session turns out *not* to
  stream (see [New frames that would need approval](#new-frames-that-would-need-approval)).
- Switching modes (photo, slow motion) presumably changes the preview's aspect ratio or resolution
  mid-stream; a decoder must handle a new SPS (guess; the capture guide covers it).

**Latency Mimo achieves.** Not published anywhere we could find (searched DJI forum, reviews, GitHub).
Estimate from the pipeline (camera encode ≈ 30–60 ms, Wi-Fi ≈ 5–30 ms with jitter, decode ≈ 5–15 ms,
display ≈ 16–33 ms): **100–250 ms glass to glass** (guess). The capture guide below includes a
stopwatch method to measure it.

**What the other projects offer, in short.**

| project | licence | live view over Wi-Fi | RTMP | notes |
|---|---|---|---|---|
| Osmosis (`reference/osmosis`) | MIT | no; HTTP playback of `.LRF` proxies only (`docs/01-protocol-map.md:336-347`) | yes, BLE DUML, verified on an Action 4 (`MEDIA_PROTOCOL.md:1310-1408`) | names the video window cursor |
| djictl (xaionaro-go) | CC0-1.0 | names `0x02` "video", `RMVT` trigger, no receiver | yes (its one working command) | no model list in README |
| node-osmo (datagutt) | MIT | no | yes, Action 3/4/5 Pro, Pocket 3 (`src/message.ts`) | credits earlier RE |
| Moblin (eerimoq) | MIT | no | yes, starts the camera's stream over BLE ("tested with OA4, OA3, OA6, OP3, Pocket 4") | iOS streaming app, `Moblin/Integrations/Dji/` |
| DJI-Remote (rhoenschrat) | MIT + DJI EULA parts | no | no | R-SDK mode codes `0x1A` live stream, `0x23` UVC (`protocol/dji_protocol_data_structures.h:61-62`) |
| DJI Osmo-GPS-Controller-Demo | DJI EULA / MIT | no | no | R-SDK has no stream or preview commands (`docs/protocol.md`) |

## 3. Q2: RTMP livestreaming built into the camera

**How it works** (known for the Action 4, inferred for the A5P). The phone app tells the camera, over
BLE DUML, which Wi-Fi network to join and which RTMP URL to push to; the camera joins that network and
pushes FLV/RTMP itself. The sequence, as documented by Osmosis from djictl
(`reference/osmosis/MEDIA_PROTOCOL.md:1310-1408`; builders at
`app/src/main/java/dev/konraditurbe/osmosis/duml/OsmoCommands.kt:161-222`):

1. prepare, two stages (`0x02/0xE1`, then `0x02/0x8E` to the video-transmission receiver `0x08`);
2. **join a network**: `0x07/0x47` with SSID and passphrase;
3. stabilization (`0x02/0x8E` to the camera, Action 4 and A5P only);
4. configure (`0x08/0x78`): resolution 480p/720p/1080p, bitrate in kbps, 25 or 30 fps, URL (≤ 228
   bytes), and a model byte (`0x2e` for the A5P, unverified);
5. start / stop (`0x02/0x8E`, payloads differing in the last byte).

Osmosis verified on an **Action 4** (October 2026, with ffprobe on the receiving host): all three
resolutions, 30 fps, 6000 and 10000 kbps honoured, stop and restart three times. The A5P values come
from djictl and are **unverified** (Osmosis `MEDIA_PROTOCOL.md:1317-1325`). Third parties put the
ceiling at 1080p30 (Magewell KB, https://www.magewell.com/kb/detail/0008020015/All, medium).

**Can we configure it ourselves?** Technically yes, over the same BLE DUML session we already open; it
is not part of R-SDK (the R-SDK command table has nothing for streaming:
https://github.com/dji-sdk/Osmo-GPS-Controller-Demo/blob/main/docs/protocol.md). **But our rules
forbid it as it stands:** CLAUDE.md allows no Wi-Fi/network-settings writes, and step 2 is exactly
that (we already know `0x07/0x47` as `ConnectToWiFi` and treat it as secret-bearing,
`internal/debuglog/debuglog.go:103-106`). `0x02/0x8E` is also on our "never send" list because it
knocks the camera out of playback (`docs/PROTOCOL.md` §4.6). Enabling RTMP would be a deliberate policy
change, not an allowlist extension.

**Pointing it at a local RTMP server in our app.** Possible: a pure-Go RTMP server
(`yutopp/go-rtmp`, Apache-2.0; `bluenviron/gortmplib`, MIT) receiving FLV, depacketizing AVC/HEVC.
The camera and the computer must be on the same network: **the camera must join a router or a phone
hotspot**, it cannot push over its own AP (known: the AP drops when it joins, Osmosis
`MEDIA_PROTOCOL.md:1406-1407`). With the computer on the same router, the RTMP URL would be
`rtmp://<computer-LAN-IP>:1935/...`.

**Latency.** No measurements published. RTMP from action cameras typically uses a 1–2 s GOP and the
encoder's rate control; with a receiver that renders immediately (no player buffer), 0.5–1 s is
plausible; with a player (ffplay defaults, OBS) 1–3 s (guess).

**BLE control meanwhile.** (inferred, medium) The BLE DUML session stays up: the camera pushes battery
frames (`0x0d/0x02`) over it while streaming, and stop is sent over it (Osmosis
`MEDIA_PROTOCOL.md:1400-1404`). R-SDK control *at the same time* is untested; our §10.6 policy keeps
R-SDK and DUML on separate connections, never both.

**Media access meanwhile.** None: the camera's AP is gone, so the datalink and HTTP downloads are
unavailable until the stream is stopped (possibly a power cycle). Pocket 3 users report that the
direct stream and Mimo's real-time preview are mutually exclusive
(https://forum.dji.com/thread-290285-1-1.html, search snippet only, low).

## 4. Q3: USB webcam (UVC) mode

For comparison only. When plugged into a computer the camera offers a USB-mode choice; webcam mode
makes it a standard UVC device (R-SDK mode code `0x23` "UVC live stream",
`reference/DJI-Remote/protocol/dji_protocol_data_structures.h:61`).

- Formats: user-submitted reports say 1280×720 at 30 fps for the A5P
  (https://webcamtests.com/reviews/198866) and 1080p for the Action 4
  (https://webcamtests.com/reviews/167113). Pixel format (MJPEG, YUY2 or H.264) is not documented.
  Low confidence. One command answers it on a Mac, with the camera in webcam mode:
  `ffmpeg -f avfoundation -list_devices true -i ""` then
  `ffmpeg -f avfoundation -list_options true -i "<index>"` (USB only, no BLE or Wi-Fi involved).
- Latency: typical UVC webcams are 100–200 ms glass to glass; nothing measured for this camera (guess).
- Limits: a cable; the camera is a webcam for the duration (no recording to card, unknown whether BLE
  stays usable); power draw and heat are reported as high.
- For osmo-sync: no protocol work at all, any OS reads UVC natively. It is a fallback to mention in
  the docs ("use the camera as a webcam"), not a feature of ours.

## 5. Q4: Coexistence

| combination | answer | confidence |
|---|---|---|
| live view (`0x02`) + media session (list / download) on one datalink | **No**, in practice: listing and downloads need playback mode, which stops the preview. The datalink itself carries both (separate windows), so a quick list *outside* playback is possible but returns only the newest 45 records (`docs/PROTOCOL.md` §4.6). | inferred, medium |
| live view + HTTP download | Same answer: downloads run inside the playback hold loop (§4.6, §6). | inferred, medium |
| live view + R-SDK BLE control (record, photo, mode) | Unknown. The datalink needs the camera's Wi-Fi up, which osmo-sync gets through a BLE DUML session; R-SDK and DUML are never open together on one connection (§10.6). R-SDK on its *own* BLE connection while the datalink runs is untested. Mimo itself controls the camera with DUML over the datalink while previewing (guess: commands we do not have in the allowlist). | unknown |
| RTMP + BLE DUML | Yes (battery pushes and stop over BLE). | known (Action 4) |
| RTMP + live view / media | No: the AP is gone. | known |
| UVC + anything | Unknown. | — |

The shape this suggests: **live view is an exclusive operation, like a media session**. It owns the
Wi-Fi datalink while it runs; list/pull either wait for it or end it (leaving live view to enter
playback). This is the same pattern as `ErrControlSuspended` today.

## 6. Q5: Decoding and display in our stack

**Pure Go.** No production-quality pure-Go H.264 or H.265 decoder exists. Demuxing and bitstream
parsing in pure Go are fine: `bluenviron/mediacommon` (MIT) parses NAL units, SPS/PPS, Annex-B/AVCC.
A WebAssembly build of a C decoder under `tetratelabs/wazero` (pure Go) is possible but speculative and
probably too slow for 1080p30 (inferred).

**ffmpeg / libavcodec.**

- In-process via cgo (`asticode/go-astiav`, MIT bindings): +2–5 MB per platform for a decode-only
  build (estimate), and cgo plus a cross-built FFmpeg per target. That breaks our cross-compiled
  Windows/Linux builds (`GOOS=windows go build` today needs no C toolchain).
- **Licensing:** FFmpeg is **LGPL-2.1+** by default; it becomes **GPL** with `--enable-gpl` or with
  libx264/libx265 (encoders we would not need). A decode-only build with the native h264/hevc decoders
  stays LGPL. LGPL obligations: notice and licence text, the exact source and build flags, and the
  user's ability to replace the library. Dynamic linking (shipped `.dylib/.dll/.so`) satisfies the last
  point simply; static linking into our binary means also shipping object files or a relink recipe.
  Our code stays MIT either way. `THIRD_PARTY_LICENSES` would need the FFmpeg notice.
- `dlopen` of a *user-installed* libavcodec via `purego` (no cgo): no shipping obligations, but the user
  must have FFmpeg installed and ABI versions drift.
- Spawning a user-installed `ffmpeg` process and piping raw YUV back: no linking at all, +5–20 ms, and
  ffmpeg must be told not to buffer (`-fflags nobuffer -flags low_delay -probesize 32
  -analyzeduration 0`). Good enough for a spike and as a Linux fallback.

**OS hardware decoders.** No codec licence cost for us: Apple and Microsoft carry the patent licences.

- **macOS: VideoToolbox.** H.264 and HEVC in hardware on Apple Silicon. Feed it length-prefixed NAL
  units plus a format description built from SPS/PPS(/VPS); out comes an NV12 `CVPixelBuffer`.
  Decode ≈ 3–10 ms. Our macOS build **already uses cgo** (the Bluetooth backend), so cgo here costs
  nothing new; `purego` is an alternative. ~300–500 lines.
- **Windows: Media Foundation** (DXVA). H.264 built in; **HEVC needs the "HEVC Video Extensions"**
  package from the Microsoft Store (paid for most users). Low-latency mode must be enabled. COM via
  `syscall` (no cgo, keeps the cross build). The most code of the three, ~500–800 lines.
- **Linux: VA-API** (libva via purego), or GStreamer, or V4L2; driver-dependent. A software fallback
  (ffmpeg process) is needed anyway.
- **Cisco OpenH264** via purego: BSD-2, H.264 only, patent coverage only for Cisco's own binaries
  (downloaded at runtime, as Firefox does). A reasonable Windows/Linux H.264 fallback.

Patents (not legal advice): H.264 pool patents are mostly expired or expiring by ~2027–2030; HEVC is
covered by several pools until ~2035. Using OS decoders keeps that risk off us. If the preview turns
out to be H.264, everything is easier.

**Display in the GUI (MyGo).** (known: read in the module cache,
`github.com/egoist/mygo@v1.0.0-beta.10`, MIT)

- `ui.NewBitmap` + `Bitmap.UpdateYUV(*ui.YUVImage)` (`ui/yuv.go:14`, `:74`) takes NV12 (hardware
  decoders) or I420 (FFmpeg) with BT.601/709/2020 and full or limited range; the GPU converts colour.
  The texture is reused and only images showing the bitmap repaint. Updates go through the main thread
  (`Context.Post`). 1080p30 is ≈ 90 MB/s of upload: trivial.
- MyGo's own `ui/video` player (AVPlayer / Media Foundation / GStreamer) plays files, HTTP and HLS. It
  cannot take an elementary stream and buffers by design: **not for live view**.
- **Webview, for comparison:** WebCodecs `VideoDecoder` exists in WebView2 (Chromium) and, for video,
  in WKWebView since Safari 16.4; WebKitGTK depends on the distro build. It would cost a Go→JS frame
  transport (WebSocket or bindings) and JS work, and buys nothing over `UpdateYUV`. MSE (fragmented MP4
  into `<video>`) adds 0.3–1 s of buffering: too slow.

| option | cgo | binary size | licence duty | decode + display |
|---|---|---|---|---|
| OS decoder + `UpdateYUV` | macOS: already; Windows/Linux: none (syscall/purego) | < 0.5 MB | none | 30–100 ms |
| FFmpeg static via cgo | all three | +2–5 MB | LGPL relink + source offer | 30–100 ms |
| FFmpeg shared, bundled | cgo or purego | +3–6 MB files | LGPL notice + source offer | 30–100 ms |
| `ffmpeg` process, user-installed | none | 0 | none | 50–150 ms |
| OpenH264 (Cisco binary) | none | ≈ 0.5 MB download | BSD-2 + Cisco terms | 40–120 ms |
| Webview + WebCodecs | none | 0 | none | 50–150 ms + JS hop |
| Webview + MSE | none | 0 | none | 300–1000+ ms |

All latency numbers in this table are estimates, not measurements.

## 7. Q6: Realistic end-to-end latency and main risks

| option | glass to glass (guess) | main risks |
|---|---|---|
| A. datalink live view, OS decoder | **100–250 ms** | unknown framing; possibly HEVC (Windows extension); B-frames or reorder delay in the stream; packet loss on 2.4 GHz; DJI could change the format in a firmware update; the preview may be low resolution (fine for framing, not for focus) |
| A. datalink live view, ffmpeg process | 150–300 ms | same, plus ffmpeg tuning and a user-installed dependency |
| B. RTMP, own receiver | 0.5–1 s | policy change (network-settings write, `0x02/0x8E`); needs a router or hotspot; no media access while live; A5P bytes unverified |
| B. RTMP, any player | 1–3 s | as above |
| C. UVC | 100–200 ms | cable; no wireless; format unknown; not our protocol |

Cross-cutting risks:

- **Decoder holding frames.** VideoToolbox and Media Foundation may delay output by a frame unless
  told low-latency; a stream with B-frames forces a reorder delay. Check `max_num_reorder_frames` in
  the first SPS we capture.
- **Loss.** A UDP stream needs keyframe-gated recovery (drop until the next IDR) and a "latest frame
  wins" policy. If the window is reliable (retransmission), loss shows up as stalls instead.
- **Battery and heat.** The camera encodes continuously while previewing.
- **Exclusivity.** Live view and media operations cannot run together (§5); the scheduler must model
  it.

## 8. Feasibility verdicts

- **A. Wi-Fi live view over the datalink: feasible with high probability (≈ 70 %, inferred).** The
  bytes already arrive at our socket. What remains is reverse engineering the `0x02` framing, which a
  single capture should settle; no evidence suggests encryption (high entropy is expected from
  compressed video either way, see risk below). Main residual risks: an encrypted or obfuscated
  payload (low likelihood: nothing else on this link is encrypted), or a start condition we do not
  meet (then the `RMVT` candidate).
- **B. RTMP: feasible, not recommended.** Works on the Action 4; needs a router/hotspot, gives up the
  camera's AP and our read-only stance (Wi-Fi network write). Seconds of latency. Revisit only if the
  product ever wants streaming to YouTube and the like, as an explicit, opt-in mode.
- **C. UVC: feasible today with no work from us; out of scope** except as documentation.

## 9. Recommended path

1. Run the **spike** below (Step 0 first: zero code, zero new commands).
2. If `0x02` decodes: write the framing down in `docs/PROTOCOL.md` (a new §4.10), add a
   `LiveView`-style operation in `pkg/osmo` that opens the datalink without entering playback,
   reassembles access units and hands them to the front end; decode with VideoToolbox on macOS first,
   an `ffmpeg` process elsewhere; Media Foundation and VA-API later if the feature proves out.
3. Keep RTMP and UVC out of the product.

## Spike plan

Goal: prove that frames can be received and decoded, with the least risk. Each step stops if the
previous one already answers the question.

**Step 0: look at what we already receive (no code change, no new command).**

```bash
# Terminal 1 (optional, gives a pcap with exact timing):
sudo tcpdump -i en0 -s 0 -w ~/osmo-captures/session.pcap 'host 192.168.2.1'
# Terminal 2:
osmo-sync --debug session --hold 5s
```

Then `python3 docs/research/live-view/stream_probe.py <debug-log or session.pcap>`. The `session`
command sends only allowlisted frames (handshake, ACK, registration, playback enter/leave). `0x02`
arrives only in the seconds before playback (≈ 200 packets in a healthy session), so this may or may
not contain a keyframe, but it shows the inner header and whether start codes are present. `en0`
captures the Mac's own traffic only; the debug log has the same datagrams.

**Step 1: a research-only receiver that does not enter playback (needs a small tool, no new
command).** A throwaway program under `docs/research/live-view/` (never part of the product) that
reuses `internal/datalink`: handshake, registration (`0x00/0x81`, `0x00/0x88`, `0x03/0xDA`), then
only receive + ACK (with the video cursor echoed, as now) for 10 s, writing every `0x02` payload to a
file; then close. Every frame it sends is already in `internal/safety`'s allowlist and already sent by
`osmo-sync session`; it simply never sends `0x02/0x0c`. The camera should stay in live view and keep
streaming, as in the deaf session. Run `stream_probe.py`, then `ffprobe -f h264` / `-f hevc`, then
`ffplay -fflags nobuffer -flags low_delay` on the reassembled file. Success: one decoded frame showing
what the lens sees.

**Step 2 (only if Step 1 gets no stream): the `RMVT` trigger, after your approval.** See below.

**Step 3: latency.** Point the camera at a millisecond stopwatch on the Mac screen, show the decoded
preview next to it, photograph both with a phone; the difference is glass-to-glass latency. Repeat
with Mimo on the iPhone for a baseline.

Out of scope for the spike: the GUI, Windows and Linux decoding, packaging.

## New frames that would need approval

None of these has been sent. Each needs your explicit go-ahead first.

1. **`RMVT` video handshake** (only for Step 2). A datalink packet of type `0x00` (the handshake
   type) whose 16-byte payload is the ASCII `RMVT` followed by `01 01` and ten zero bytes:

   ```
   payload: 52 4d 56 54 01 01 00 00 00 00 00 00 00 00 00 00
   in our framing: [u16-LE 0x8000|24][sessionId][seq][00][xor] + payload  (24 bytes)
   ```

   Why: djictl sends it to "trigger video streaming" (`pkg/djiwifi/constants.go`, `controller.go`,
   CC0). Not verified on any model by its author as far as the README says. Risk: unknown semantics at
   the transport layer; worst plausible case is that the camera resets the datalink session, which
   osmo-sync already recovers from. It is not a DUML command, so `internal/safety` would need a
   separate datalink-level rule.
2. **RTMP sequence** (not recommended, listed for completeness). Payloads as documented by Osmosis
   (`MEDIA_PROTOCOL.md:1326-1388`): `0x02/0xE1` `1a`; `0x02/0x8E` `00 01 1c 00`; `0x07/0x47`
   PackString(ssid)+PackString(passphrase); `0x08/0x78` with the layout in Osmosis §33; `0x02/0x8E`
   `01 01 1a 00 01 01` (start) and `... 01 02` (stop). It writes network settings and uses `0x02/0x8E`;
   both are outside our rules today, so this needs a policy decision, not only an allowlist change.

## What this means for the GUI architecture now

For Offshoot (the MyGo GUI), nothing has to be built now; these are the seams to leave room for.

1. **A preview surface in the camera screen layout.** A 16:9 area (the A5P also shoots 4:3) that can
   show a live bitmap, with states: off, starting, waiting for keyframe, live, stalled, ended (why).
   Until live view exists it can show the last thumbnail or nothing.
2. **Frames do not travel as events.** `pkg/osmo` events (and their JSON form, `docs/EVENTS.md`)
   carry state; video goes through a separate, lossy, latest-wins path (a callback or channel of
   encoded access units, or decoded frames). The CLI never sees it. Do not plan on funnelling frames
   through the event channel.
3. **Live view is an operation in the scheduler.** It holds the Wi-Fi datalink like a media session
   and is mutually exclusive with list/pull: the State model needs a `LiveView` op kind and a policy
   ("starting a download ends the preview" or "waits"). R-SDK control alongside is unknown: do not
   design a screen that assumes record/mode buttons work while previewing.
4. **Decoding lives behind an interface with per-OS implementations.** VideoToolbox (macOS),
   Media Foundation (Windows), ffmpeg process or VA-API (Linux), selected at build time. CLAUDE.md
   today allows OS-specific code only in `internal/wifi` and small helpers; a decoder package would
   need that rule extended (for example `internal/video/decode_*.go`).
5. **Display through `Bitmap.UpdateYUV` on the main thread.** Keep the decoder's NV12/I420 output; do
   not convert to RGBA on the CPU, and do not use MyGo's `ui/video` player. A webview is not needed.
6. **Keep the build pure Go on Windows and Linux.** No FFmpeg linked into the binary; this keeps the
   cross builds and avoids LGPL relinking duties.
7. **Battery and heat** become visible concerns: show the battery level and an overheat state while
   live (both already in `State`).

## Appendix A: capturing DJI Mimo's live view yourself

This produces the ground truth for Q1: how Mimo starts and stops the preview, what framing `0x02`
has, and Mimo's latency. You run it; nothing here makes osmo-sync send anything.

### What you need

- A Mac with Xcode installed (for `rvictl`), Wireshark (it includes `tshark`), and PacketLogger
  (from "Additional Tools for Xcode" at https://developer.apple.com/download/all/).
- The iPhone with DJI Mimo, connected to the Mac by **USB**, unlocked and trusting the Mac.
- A folder outside the repository, for example `~/osmo-captures/` (or `reference/captures/`, which is
  git-ignored).

### Privacy before you start

- `rvi0` sees **all** of the iPhone's traffic. Turn on Airplane mode, then turn Wi-Fi and Bluetooth
  back on, and close other apps.
- The BLE trace will contain the **camera's Wi-Fi password** (Mimo reads it over DUML). Keep the files
  local. Do not upload them anywhere; I will not commit them.

### One-time setup

1. **iPhone UDID:** `xcrun xctrace list devices` (the id in parentheses after the iPhone's name; it
   looks like `00008xxx-xxxxxxxxxxxxxxxx`).
2. **Bluetooth logging profile:** on the iPhone, open
   https://developer.apple.com/bug-reporting/profiles-and-logs/ , find "Bluetooth" for iOS, download
   it, install it in Settings → General → VPN & Device Management (it may say "Profile Downloaded" at
   the top of Settings), and restart the iPhone if asked. The profile expires after a few days.

### Recording

1. Start the virtual interface: `rvictl -s <UDID>`; check it exists with `ifconfig rvi0`.
2. Start the network capture (no filter, so we see every port):
   `sudo tcpdump -i rvi0 -s 0 -w ~/osmo-captures/mimo-liveview.pcap`
3. Start PacketLogger → File → New iOS Trace, pick the iPhone. (If live tracing is not offered, the
   profile still logs; after recording, trigger a sysdiagnose on the iPhone: press both volume buttons
   and the side button for about a second, wait about 10 minutes, then Settings → Privacy & Security →
   Analytics & Improvements → Analytics Data → `sysdiagnose_...`; AirDrop it to the Mac. The
   Bluetooth trace is a `.pklg` inside it.)
4. Open a notes file and a terminal; before each action below, run `date +%T` (or write the time
   down). The timestamps are what let me line actions up with packets.
5. The script (camera in video mode, on and idle, not connected to anything):

   | t | action |
   |---|---|
   | 0 | open Mimo, let it connect to the camera over Bluetooth; wait until it shows the camera |
   | 1 | open the camera view (live view); wait until the picture appears (Mimo joins the camera's Wi-Fi) |
   | 2 | wait **10 s** without touching anything |
   | 3 | point the camera at a millisecond stopwatch on the Mac screen; take a photo with another phone showing both the Mac screen and the iPhone screen (latency); repeat 3 times |
   | 4 | switch the mode in Mimo: video → photo, wait 5 s; → slow motion, wait 5 s; → back to video, wait 5 s |
   | 5 | change the resolution or aspect ratio once (e.g. 4K 16:9 → 4K 4:3), wait 5 s |
   | 6 | open the album (playback) in Mimo, wait 5 s, go back to the camera view, wait 5 s |
   | 7 | optional: start a 5-s recording in Mimo and stop it (this does create a file on the card) |
   | 8 | leave the camera view (live view off), wait 5 s |
   | 9 | disconnect the camera in Mimo, wait 5 s |

6. Stop: Ctrl-C the `tcpdump`; in PacketLogger, File → Save (`mimo-liveview.pklg`); then
   `rvictl -x <UDID>`.

### Optional second capture from osmo-sync (only allowlisted frames)

`sudo tcpdump -i en0 -s 0 -w ~/osmo-captures/osmo-session.pcap 'host 192.168.2.1'` in one
terminal, `osmo-sync --debug session --hold 5s` in another. This gives the same datalink from our side
to compare against Mimo's.

### Handing the files over

Leave in the folder: `mimo-liveview.pcap`, `mimo-liveview.pklg` (or the sysdiagnose archive), the
notes with timestamps, the stopwatch photos, and optionally `osmo-session.pcap` with its debug log.
Tell me the folder path; I will read the files locally. A first overview you can run yourself:

```bash
tshark -r ~/osmo-captures/mimo-liveview.pcap -q -z conv,udp          # which ports carry the bulk
tshark -r ~/osmo-captures/mimo-liveview.pcap -Y 'ip.addr==192.168.2.1 && udp' \
       -T fields -e frame.time_relative -e ip.src -e udp.srcport -e udp.payload > ~/osmo-captures/udp.tsv
python3 docs/research/live-view/stream_probe.py ~/osmo-captures/udp.tsv
```

### If `rvictl` does not work

Sniff the camera's Wi-Fi from the Mac instead: hold Option and click the Wi-Fi menu → Open Wireless
Diagnostics → Window → Sniffer, on the camera AP's channel. Start sniffing **before** the iPhone joins
the camera's Wi-Fi (Wireshark needs the WPA2 handshake), then in Wireshark set the decryption key
(`wpa-pwd`, camera password:camera SSID) under Preferences → Protocols → IEEE 802.11. The Mac drops
off its own network while sniffing.

## Appendix B: `stream_probe.py`

`docs/research/live-view/stream_probe.py` (Python 3, standard library only) reads an osmo-sync debug
log, a classic pcap from `en0`, or a `tshark` TSV export, and for the `0x02` datagrams reports: count,
sizes, bitrate, seq steps, entropy, the first bytes of each datagram side by side (to spot an inner
header), offsets that never change, and Annex-B start codes with their H.264 and H.265 NAL types. It
writes the concatenated payloads (with a chosen header length skipped) to a `.bin` for `ffprobe`. It
never talks to a camera.

## Sources

Our repository: `docs/PROTOCOL.md` §4.2, §4.4, §4.6, §4.8, §10.3, §10.6; `internal/datalink/packet.go:83-108`;
`internal/datalink/transport.go:107,178`; `internal/debuglog/debuglog.go:81-106`;
`pkg/osmo/real.go:225-260`; `cmd/osmo-sync/cmd_session.go`.

Local reference checkouts (git-ignored):

- Osmosis `0de3bfc`: `MEDIA_PROTOCOL.md:640-662` (datalink, packet types), `:1310-1408` (RTMP);
  `app/src/main/java/dev/konraditurbe/osmosis/net/DumlTransport.kt:64-73,159-175` (window cursors,
  ACK); `.../duml/OsmoCommands.kt:161-222` (RTMP frame builders); `docs/01-protocol-map.md:336-347`
  (LRF preview over HTTP).
- DJI-Remote `8b264c2`: `protocol/dji_protocol_data_structures.h:61-62` (mode and state codes);
  `THIRD_PARTY_NOTICES.md` (DJI EULA parts: not used here).

Web (read December 2026):

- djictl, CC0-1.0: https://github.com/xaionaro-go/djictl (`pkg/djiwifi/message_type.go`,
  `constants.go`, `controller.go`); notes: https://github.com/xaionaro/reverse-engineering-dji
- node-osmo, MIT: https://github.com/datagutt/node-osmo (`src/message.ts`, `src/enums.ts`)
- Moblin, MIT: https://github.com/eerimoq/moblin (`Moblin/Integrations/Dji/`)
- DJI R-SDK protocol: https://github.com/dji-sdk/Osmo-GPS-Controller-Demo/blob/main/docs/protocol.md
- RTMP limits: https://www.magewell.com/kb/detail/0008020015/All , https://upstream.so/integrations/dji/
- Streaming vs Mimo preview (Pocket 3): https://forum.dji.com/thread-290285-1-1.html
- UVC reports: https://webcamtests.com/reviews/198866 (A5P), https://webcamtests.com/reviews/167113 (Action 4)
- MyGo, MIT: `github.com/egoist/mygo@v1.0.0-beta.10` (`ui/yuv.go`, `ui/image.go`, `docs/ui/video.md`)
- WebCodecs in WebKit: https://bugs.webkit.org/show_bug.cgi?id=262950 , https://bugs.webkit.org/show_bug.cgi?id=260124
- Drone-side analogies, not read in depth: https://github.com/samuelsadok/dji_protocol/blob/master/udp_protocol.md

Searched without result: any public description of the `0x02` framing, the Mimo preview codec or
latency, an A5P RTMP verification, UVC pixel formats for the A5P.
