# Live view from the Osmo Action 5 Pro: feasibility study

Status: research, December 2026. Nothing here is in the product. Branch `research/live-view`.

**Control during live view works (2026-12-11).** DJI Mimo uses Bluetooth only to wake the camera's
Wi-Fi and controls everything over the datalink, as single DUML requests. Our own session sends the
same frames under a narrow profile (`safety.CheckLiveControl`, PROTOCOL.md §8.2): record start and
stop, photo, and all six modes were accepted and confirmed by the status in a test run, with the
preview running throughout. See [DJI Mimo capture](#dji-mimo-capture-2026-12-11) and
[Test run results](#test-run-results-2026-12-11). (Paused 2026-12-10 until this capture; no PR before
the control part is settled.)

Before merging into main (decision of 2026-12-10): the names of other protocol projects and their
file references are taken out of this document, as the repository's self-contained rule requires;
the full sources stay on the `research/live-view` branch. Anything taken from djictl into code or test
data (for example the `RMVT` bytes, if ever used) gets its entry in `THIRD_PARTY_LICENSES`, like the
other third-party material.

Decisions (2026-12-10): Step 0 and Step 1 of the [spike](#spike-plan) are approved; Step 1's receiver
may send only frames from the current allowlist and never enters playback. Step 2 (`RMVT`) is
deferred until Step 1 shows no usable stream, and then needs approval with exact bytes. RTMP is
dropped. The Mimo capture guide targets Android without root. R-SDK control alongside live view is an
[open question](#open-questions-after-step-1) for after Step 1.

**Step 1 result (2026-12-10): the live view works with no new command.** Opening the datalink as
osmo-sync does and *not* entering playback, the A5P streams its preview as **H.264 High, 1280×720,
≈ 30 fps, ≈ 4 Mbit/s**, an IDR every second, no B-frames. 303 of 303 frames arrived complete in 10 s and
decode with stock ffmpeg. See [Step 1 results](#step-1-results-2026-12-10).

**Step 3 result (2026-12-10): glass-to-glass latency ≈ 115 ms** (median of four readings, 116–174 ms)
with ffplay on the Mac, and an even 30.00 fps over the run with no lost frame. See
[Step 3 results](#step-3-results-2026-12-10).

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
| **A. Wi-Fi live view over the datalink (what DJI Mimo shows)** | **works (Steps 1 and 3, known)**: 720p30 H.264, ≈ 4 Mbit/s | **≈ 115 ms** measured (ffplay, 1 m) | none found; robustness at distance still to measure |
| B. Camera pushes RTMP to a server inside our app | feasible on paper, **conflicts with our rules; dropped** | 0.5–2 s (guess) | joining a router Wi-Fi (`0x07/0x47`) is a network-settings write; the camera's own AP goes away |
| C. USB webcam (UVC) | works today with any UVC client; not our product | 100–250 ms (guess) | cable; the camera is a webcam, no BLE/Wi-Fi features meanwhile (unknown) |

**Recommended path: option A** (confirmed by Step 1, see the note above; the paragraph below is the
plan as written before it). The A5P already streams `pktType 0x02` (1472-byte, high-entropy
datagrams) to us on the datalink we open today, as long as we do not put it into playback mode. One
public project names that packet type "video, H.264/H.265". The smallest experiment that settles the
question needs **no new command**: open the datalink as `osmo-sync` does now, skip the playback
request, record `0x02` for 10 s, and look for an H.264/H.265 bitstream offline
(`docs/research/live-view/liverecv` records, `docs/research/live-view/stream_probe.py` analyses).
See [Spike plan](#spike-plan).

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
| live view + R-SDK BLE control (record, photo, mode) | Unknown. The datalink needs the camera's Wi-Fi up, which osmo-sync gets through a BLE DUML session; R-SDK and DUML are never open together on one connection (§10.6). R-SDK on its *own* BLE connection while the datalink runs is untested. Mimo itself controls the camera with DUML over the datalink while previewing (guess: commands we do not have in the allowlist). **Not tested by decision; an [open question](#open-questions-after-step-1) for after Step 1.** | unknown |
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
| A. datalink live view, OS decoder | **100–250 ms** (measured with ffplay: ≈ 115 ms, see Step 3 results) | unknown framing; possibly HEVC (Windows extension); B-frames or reorder delay in the stream; packet loss on 2.4 GHz; DJI could change the format in a firmware update; the preview may be low resolution (fine for framing, not for focus) |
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

- **A. Wi-Fi live view over the datalink: works (known, Step 1 on 2026-12-10).** The estimate before
  Step 1 follows for the record. **Feasible with high probability (≈ 70 %, inferred).** The
  bytes already arrive at our socket. What remains is reverse engineering the `0x02` framing, which a
  single capture should settle; no evidence suggests encryption (high entropy is expected from
  compressed video either way, see risk below). Main residual risks: an encrypted or obfuscated
  payload (low likelihood: nothing else on this link is encrypted), or a start condition we do not
  meet (then the `RMVT` candidate).
- **B. RTMP: feasible, not recommended; dropped (2026-12-10).** Works on the Action 4; needs a router/hotspot, gives up the
  camera's AP and our read-only stance (Wi-Fi network write). Seconds of latency. Revisit only if the
  product ever wants streaming to YouTube and the like, as an explicit, opt-in mode.
- **C. UVC: feasible today with no work from us; out of scope** except as documentation.

## 9. Recommended path

1. Run the **spike** below (Step 0 first: zero code, zero new commands).
2. If `0x02` decodes: write the framing down in `docs/PROTOCOL.md` (a new §4.10), add a
   `LiveView`-style operation in `pkg/osmo` that opens the datalink without entering playback,
   reassembles access units and hands them to the front end; decode with VideoToolbox on macOS first,
   an `ffmpeg` process elsewhere; Media Foundation and VA-API later if the feature proves out.
3. Keep RTMP (dropped) and UVC out of the product.

## Spike plan

Goal: prove that frames can be received and decoded, with the least risk. Each step stops if the
previous one already answers the question.

**Step 0: look at what we already receive (no code change, no new command).** Run it once, with the
camera on, its screen showing the live view (video mode), and the Mac within a few metres:

```bash
mkdir -p ~/osmo-captures
# Terminal 1, the Mac's own traffic with the camera (optional, but gives exact timing):
sudo tcpdump -i en0 -s 0 -w ~/osmo-captures/step0.pcap 'host 192.168.2.1'
# Terminal 2, once tcpdump says "listening":
osmo-sync --debug session --hold 5s
# then Ctrl-C terminal 1, and:
python3 docs/research/live-view/stream_probe.py <the debug log path osmo-sync printed>
python3 docs/research/live-view/stream_probe.py ~/osmo-captures/step0.pcap
```

The `session` command sends only allowlisted frames (handshake, ACK, registration, playback enter and
leave). `0x02` arrives only in the seconds before playback (≈ 200 packets in a healthy session), so
this may or may not contain a keyframe, but it shows the inner header and whether start codes are
there. `en0` sees only the Mac's own traffic, filtered to the camera.

**Step 1: `liverecv`, a research-only receiver that never enters playback (approved 2026-12-10).**
`docs/research/live-view/liverecv` (Go, in this module because it reuses `internal/`). It uses
`pkg/osmo`'s client for the Bluetooth wake, the Wi-Fi join and restore, the pairing identity and the
camera lock, through a `Transport` of its own whose `Open` brings the datalink up and registers exactly
as osmo-sync does, then only receives. Every frame it sends is already sent by osmo-sync and allowed by
`internal/safety` (which checks each one again): TCP 7001 poke, handshake, ACK, `0x00/0x81`,
`0x00/0x88`, `0x03/0xDA`, and the `0x00/0x88` presence beat every 1.5 s. It **never sends `0x02/0x0c`**
(playback), and closing never sends "leave playback" because it never entered it. One difference from
osmo-sync's hold loop: it ACKs every 30 ms instead of every ~500 ms, so a video window of 100 packets
is not starved at a few Mbit/s (`--ack` changes it).

```bash
go build -o ~/osmo-captures/liverecv ./docs/research/live-view/liverecv
~/osmo-captures/liverecv --for 10s --out ~/osmo-captures/step1
python3 docs/research/live-view/stream_probe.py ~/osmo-captures/step1/capture.pcap --out ~/osmo-captures/step1/probe
ffprobe -f h264 ~/osmo-captures/step1/stream.bin ; ffprobe -f hevc ~/osmo-captures/step1/stream.bin
```

It prints the `0x02` rate every second and a summary (datagrams, bytes, Mbit/s, packets/s, the
per-second min/median/max, longest gap, sizes, header-seq steps, and whether the camera reports
playback mode), and writes `capture.pcap` (all received datagrams, readable by Wireshark),
`stream.bin` (the `0x02` payloads with `--skip` bytes dropped, 8 by default) and `rate.csv`. Success:
`ffprobe` or `ffplay` shows a picture of what the lens sees. If an inner header shows up, rerun with
`--skip N` (or I adapt the reassembly once the framing is known).

### Step 1 results (2026-12-10)

One run of `liverecv --for 10s`, camera in video mode with its screen on, Mac about a metre away,
macOS 26. All **known** (measured), except where marked.

| what | value |
|---|---|
| playback mode reported by the camera | false throughout |
| `0x02` datagrams | 3526 in 9.99 s: **353 packets/s, 3.99 Mbit/s** (per full second: min 3.71, median 3.99, max 4.08) |
| datagram sizes | 1472 bytes (3224 of 3526); the last fragment of a frame is shorter |
| header seq | +8 per datagram, no gaps |
| longest gap between datagrams | 47 ms |
| other traffic | 942 `0x01` (status/ACK window), 6 `0x03` |
| codec | **H.264 High, level 3.2, 1280×720, yuv420p, BT.709, limited range, progressive** |
| frames | 303 complete, **0 incomplete** (no loss at 1 m), **30.3 fps**; inter-arrival median 33.2 ms (p10 28.1, p90 38.9, max 47.8) |
| GOP | IDR every 30 frames (1 s), I and P only (`has_b_frames=0`): no reorder delay |
| frame size | P ≈ 16 KB mean; IDR 17–36 KB; at most 25 fragments per frame |
| fragment spread | first to last datagram of a frame: median 1.8 ms, max 5.2 ms |
| start | the first three frames arrived within 2 ms (a small backlog), then at frame rate; the first IDR came 10 frames in |
| decode | `ffprobe`/`ffmpeg -f h264` on the reassembled stream: 293 frames decoded (all from the first IDR on); a picture of the room |

**The framing of a `0x02` datagram** (known from this capture, field meanings partly guesses):

```
0..7    datalink header (pktType 0x02, seq +8 per datagram)
8..9    varies, meaning unknown
10..11  the datalink seq again
12..15  zero
16      frame id, u8, +1 per frame
17..18  u16 LE: bits 0-6 fragment count, bits 7-12 fragment index (0-based),
        bits 13-15 constant within a frame (meaning unknown: guess, frame flags)
19      constant within a frame, mostly 0 (meaning unknown)
20..    up to 1452 bytes of the frame
```

Concatenating the fragments of a frame by index gives one access unit in Annex B form: SEI (with a
buffering period that names SPS 32, which ffmpeg warns about and ignores), access-unit delimiter, a
17-byte NAL with header byte `0xff` (type 31, forbidden bit set: DJI per-frame metadata, guess), the
slice(s); SPS and PPS precede each IDR. Strict decoders (VideoToolbox) will likely need the `0xff` NAL
and the odd SEI removed when we build their samples (**inferred**, to try). The stream has no VUI
timing (ffprobe reports a meaningless frame rate), so a player must clock frames by arrival time.

`liverecv` now does this reassembly (`stream.h264`, `frames.csv`, and complete frames on `--pipe`);
`--replay capture.pcap` reruns an earlier capture through it, without the camera. Replaying this
capture gives a `stream.h264` identical to an independent reassembly in Python.

**Step 2 (only if Step 1 gets no usable stream): the `RMVT` trigger.** Not needed: Step 1 got a usable
stream. Still deferred; it would need your approval with exact bytes first (see below).

**Step 3: latency (once Step 1 decodes).** Watch the stream live and compare against a stopwatch:

```bash
go build -o ~/osmo-captures/liverecv ./docs/research/live-view/liverecv
~/osmo-captures/liverecv --for 60s --pipe --out ~/osmo-captures/step3 \
  | ffplay -hide_banner -fflags nobuffer -flags low_delay -framedrop \
      -probesize 32 -analyzeduration 0 -vf setpts=0 -f h264 -
```

`--pipe` writes only complete frames; `-vf setpts=0` makes ffplay show each frame as soon as it is
decoded (the stream carries no timing, so without it ffplay paces at its default 25 fps and falls
further behind every second). The picture starts at the first IDR, within a second.

Open a millisecond stopwatch on the Mac screen (a browser page is fine), point the camera at it, put
the ffplay window next to it and take a few screenshots (⇧⌘3). In each, the stopwatch minus the
stopwatch-inside-the-preview is the glass-to-glass latency including ffplay's own decode and display.
The same with DJI Mimo on the phone, photographed together with the stopwatch, gives the baseline to
beat. `frames.csv` of the run also shows whether arrival stayed even over a minute.

### Step 3 results (2026-12-10)

One run of `liverecv --pipe | ffplay … -vf setpts=0` (34 s, Ctrl-C), camera about a metre from a
MacBook showing estopwatch.net, the ffplay window beside the stopwatch, four screenshots:

| screenshot | stopwatch | in the preview | latency |
|---|---|---|---|
| 1 | 02.339 | 02.223 | 116 ms |
| 2 | 05.089 | 04.973 | 116 ms |
| 3 | 06.955 | 06.781 | 174 ms |
| 4 | 08.124 | 08.007 | 117 ms |

**Glass-to-glass ≈ 115 ms (median; known)**, one reading at 174 ms. Each reading includes the
browser drawing the stopwatch, the camera's exposure and encoding, Wi-Fi, reassembly, ffplay's
decode and the display; it is quantised by the camera's 33 ms frame period and the display refresh,
which is enough to explain the 174 ms outlier (about two frame periods more, **inferred**). ffplay's
status line showed no queued audio/video (`aq=0KB vq=0KB`) and a constant 31–32 dropped frames
(`fd`), all from the backlog at start, so it was not falling behind.

`frames.csv` of the same run: 1020 frames in 34.0 s = **30.00 fps**, frame ids without a gap (**no
lost frame**), inter-arrival median 33.2 ms, p99 44.7 ms, max 52.3 ms; 34 IDRs (one a second). Rate
3.7–3.9 Mbit/s.

The run also showed ffmpeg complaining about two things on every frame: the SEI's buffering period
(names SPS 32) and the DJI metadata NAL (`0xff`, "Failed to parse header of NALU (type 0)"). Removing
both NAL kinds silences ffmpeg and decodes the same 1013 frames (**known**, replayed offline).
`liverecv --pipe` now sends frames that way and starts at the first IDR; `--pipe-raw` restores the
old behaviour, and `stream.h264` is always kept as received.

Not done yet: the DJI Mimo baseline on the phone, and a run at distance or through a wall.

Out of scope for the spike: the GUI, Windows and Linux decoding, packaging.

## Control during live view (2026-12-10)

Camera control while previewing is a product requirement, so it was tested before wrapping up, with
`liverecv --with-control` (it bypasses pkg/osmo's scheduler, which suspends control during a media
session, and sends only what osmo-sync's control commands send, under `safety.ProfileControl`).

**Run 1 (`~/osmo-captures/ctl1`): control did not connect; the stream was unaffected (known).**

| phase | what happened | stream |
|---|---|---|
| preview-before (10 s) | preview only | 305 frames, 30.5 fps, max gap 48 ms, 1280×720 |
| ble-handoff (1 s) | the wake's DUML Bluetooth link closed (one Bluetooth connection at a time, `docs/PROTOCOL.md` §10.6) | 30 frames, 29.9 fps |
| control-connect (15 s) | CoreBluetooth connect to the camera: **"timeout on Connect" after 15 s**; no R-SDK frame was sent, no approval prompt | 451 frames, 30.0 fps, max gap 47 ms; `0x01`/`0x03` kept coming: the datalink was healthy |

The script stopped there, as agreed, and Wi-Fi was restored. Nothing new was sent.

What the timeout means: on macOS a Bluetooth connect does not fail on its own; it waits until the
peripheral is connectable. For 15 s the camera never was. Two explanations were left: the A5P does
not accept a new Bluetooth connection while its Wi-Fi datalink session runs, or the peripheral handle
from the scan at the start of the session had gone stale.

**Run 2, `liverecv --ble-diag` (`~/osmo-captures/diag1`): the camera is not reachable over Bluetooth
during the session (known).** No frame of any protocol was sent: scans only, and one connect attempt
that would have discovered `fff0` without writing anything.

| phase | what happened | stream |
|---|---|---|
| preview-before (10 s) | preview only | 300 frames, 29.9 fps, max gap 50 ms |
| scan-connected (5 s) | scan while the wake's DUML link is still up: **camera not seen** (11 other devices seen, so the scan worked) | 30.0 fps |
| ble-handoff (1 s) | DUML Bluetooth link closed | 29.8 fps |
| scan-after-handoff (10 s) | **camera still not seen** (11 other devices) | 30.0 fps, max gap 53 ms |
| gatt-connect (15 s) | fresh connect attempt: **timeout on Connect** again | 30.0 fps |
| preview-after (10 s) | preview only | 30.0 fps, max gap 46 ms |

Over the 51 s: 1532 frames, 0 lost, 30.0 fps, longest gap between datagrams 50 ms, 1280×720
throughout, `0x01` and `0x03` steady. Neither the scans nor the connect attempts disturbed the stream.

Reading (**inferred**, strong):

- Not advertising while the DUML link is up is ordinary for a single-connection peripheral.
- After that link closed, the camera **did not advertise again for 10 s and did not accept a connect
  for 15 s more**. A stale handle is ruled out: the second attempt came after a fresh scan, and
  CoreBluetooth returns at once for a peripheral it still holds connected, so the link really was
  down on the Mac's side.
- So while the Wi-Fi datalink session runs, the A5P offers no new Bluetooth connection. **A separate
  R-SDK link during live view is not possible on the A5P** (as far as 25 s after the handoff shows; a
  much later re-advertisement is not excluded, but would be useless for a product anyway).
- The camera's screen showed nothing during run 1 (no prompt, no remote icon, no error), consistent
  with the connection never reaching it.

**What it points to: option B.** Control during live view has to travel on a link that is already
open: the Wi-Fi datalink (option B below) or the wake's Bluetooth link kept open with R-SDK on it
(step 3 below, not approved for now). The captured `record`/`mode` frames in our test data come from a
DJI Mimo capture over UDP, so Mimo very likely controls the camera over the datalink while the
preview runs; the Android capture (Appendix A) is to confirm that on the A5P and give the exact
frames, answers and status. Live-view work is paused until that capture (decision of 2026-12-10).

Remaining Bluetooth idea, not approved for now:

3. **Keep the wake's link and speak R-SDK on it** (no handoff). This is the combination §10.6 warns
   about (reported to drop the connection and confuse the camera). Only with explicit approval, and
   only if option B fails.

### Option B: control over the Wi-Fi datalink

If the camera allows no Bluetooth control during a Wi-Fi session, the remaining path is DUML control
frames on the datalink, as DJI Mimo most likely uses while it shows the live view.

- **Candidates we already have** (captured DUML frames in `internal/duml/testdata/frames.txt`,
  third-party test data, model not stated; the safety tests classify them as refused today):

  | name | frame (hex) | reading |
  |---|---|---|
  | `record-start` | `55 0e 04 66 02 01 02 04 40 02 02 01 4e 61` | `0x02/0x02` → camera `0x01`, payload `01` |
  | `record-stop` | `55 0e 04 66 02 01 02 04 40 02 02 00 c7 70` | `0x02/0x02`, payload `00` |
  | `mode-video` | `55 0e 04 66 02 01 02 04 40 02 e1 01 bf a2` | `0x02/0xE1`, payload `01` |
  | `mode-photo` | `55 0e 04 66 02 01 02 04 40 02 e1 05 9b e4` | `0x02/0xE1`, payload `05` |

  Unknown: whether the A5P takes them as they are, how a photo is triggered (`0x02/0x01` "shoot" is
  named in the refused list, payload unknown), what the camera answers, whether the preview keeps
  flowing, and how status comes back (the `0x02/0x80` push at 10 Hz carries the playback bit; mode and
  recording state over the datalink are not decoded yet).
- **Capture needed to learn it** (Appendix A, Android): one DJI Mimo session with the live view on
  screen, Wi-Fi traffic through PCAPdroid (or the Mac monitor-mode fallback) **and** the Bluetooth
  HCI snoop log at the same time, while noting the wall-clock time of each action: record start, record
  stop, switch to photo, take a photo, switch to video. Matching the two logs shows which link Mimo
  uses for each command (settling also whether Mimo keeps R-SDK or DUML on Bluetooth during the
  preview), the exact frames and their answers, and the status pushes that confirm them.
- **What it would take in osmo-sync:** a new, narrow DUML control profile for the datalink in
  `internal/safety` (today `0x02/0x02`, `0x02/0xE1`, `0x02/0x01` are refused in every direction),
  with exact templates and tests, approved byte for byte before the first send.

## DJI Mimo capture (2026-12-11)

Recorded with the Mac's Wi-Fi sniffer (monitor mode on the camera's channel, decrypted in Wireshark) and
the phone's Bluetooth HCI snoop log, because PCAPdroid's VPN stopped DJI Mimo from reaching the camera.
The camera was power-cycled just before Mimo connected. Files and analysis scripts stay outside the
repository (they contain the camera's Wi-Fi password, MAC address and serial number). All **known**
(seen in the capture) unless marked.

**Transport.** Mimo connects over Bluetooth only to wake the camera's Wi-Fi: `0x00/0x2b`, `0x07/0x45`,
`0x07/0xBA`, `0x00/0x32`, `0x02/0x8E`, `0x07/0x39`, `0x07/0x48`, then SSID, password and MAC
(`0x07/0x07`, `0x07/0x0e`, `0x07/0x0c`), about 1.5 s, and closes the link itself about 4 s later (HCI
reason `0x16`), in all three sessions of the log. No control and no R-SDK frame goes over Bluetooth.
Everything else is DUML on the datalink, in the same framing as ours (datalink header, 12-byte routing
header, DUML frame; Mimo alternates byte 10 of the routing header between `00` and `60`).

**Control.** Each action is one request from the app (`02`) to the camera (`01`), flags `40`, answered
with flags `c0` and payload `00`:

| t (s) | action | request | answer after |
|---|---|---|---|
| 16.9 | record start | `02/02` `01` | 460 ms |
| 23.8 | record stop (a 7 s clip) | `02/02` `00` | 18 ms |
| 31.4 | 1080p60 → 4K60 | `02/18` `10 06 00 00 00` | 315 ms |
| 37.9 | → 1080p60 | `02/18` `0a 06 00 00 00` | 390 ms |
| 45.2 | → 1080p30 | `02/18` `0a 03 00 00 00` | 330 ms |
| 53.0 | → 1080p60 | `02/18` `0a 06 00 00 00` | 310 ms |
| 57.8 | mode photo | `02/E1` `05` | 460 ms |
| 62.8 | photo | `02/01` `01` | 9 ms |
| 68.7 | mode video | `02/E1` `01` | 480 ms |
| 73.9 | mode slow motion | `02/E1` `00` | 460 ms |
| 81.0 | mode video | `02/E1` `01` | 510 ms |

- The mode codes are R-SDK's (PROTOCOL.md §10.5). The `02/18` resolution codes are R-SDK's too: `0a`
  1080p, `10` 4K, `2d` 2.7K, `67` 4K 4:3, `5f` 2.7K 4:3 (the 4:3 names inferred from R-SDK's list);
  frame rate `03` 30, `06` 60, `07` 120 (inferred), `08` 240 (inferred). The camera came up at 1080p60
  after the power cycle, so the first format change went to 4K.
- In an earlier short test Mimo sent a mode command a second time with the same DUML seq when the answer
  was late (≈ 470 ms); the camera answered both copies.
- The preview kept flowing through every action, with a pause of 0.3–1 s at each command (about 0.5 s for
  a mode or format change, 1 s for the photo). In photo mode it is 960×720 (4:3), otherwise 1280×720.
- Nothing in the capture shows a refusal, so the camera's refusal codes are unknown.

**Status.** Two sources:

1. The `0x02/0x80` push (10 Hz), which our sessions already receive: recording state, photo capture,
   mode, recording time and time left (layout in PROTOCOL.md §8.2). Enough to confirm record, photo and
   mode. Resolution and frame rate are not in it.
2. Named key-value pushes, `0x00/0x99` from `0x28` (about 50 a second): `cam_status`,
   `cam_video_param_v2` (`[resolution][frame rate]` as in `02/18`), `cam_record_time`, `cam_storage`,
   `cam_photo_param_new`, `cam_fov` and more, about 20 keys. Our sessions never receive them; see
   [Named status messages](#named-status-messages-0x000x99).

**Mimo's other traffic**, none of which we send or need for the profile: `0x07/0xBA` and `0x07/0xBD`
(Wi-Fi module key-value messages), `0x00/0x99` capability queries (`camcap_*`), `0x00/0x74`,
`0x00/0x76`, `0x00/0x32` (serial number), `0x00/0x6A` (clock, with the phone's time zone), `0x00/0x26`
(media list and thumbnails over HTTP), `0x02/0x68 [08]`, `0x09/0xA8`, `0xEE/0x05`, `0xEE/0x06`,
`0xEE/0x2F`, 1 Hz beats (`0x00/0x4F`, `0x00/0x51`, `0x00/0x81`, `0x00/0x82`, `0x02/0x61`, `0x07/0x44`)
and `0x02/0x8E` polling at 14 Hz. TCP 7001 stays open with a one-byte `00` every second. Whether the
camera accepts control from a session without them is what the test run settles.

### Control over the datalink: test run

Approved 2026-12-11: the six frames seen with Mimo under `safety.CheckLiveControl`, and one try each of
timelapse (`02`), hyperlapse (`0A`) and SuperNight (`28`) under a separate trial check, each to join the
profile only if it passed (all three did; the trial check is gone).
`liverecv --dl-control` runs, one command at a time, each confirmed by its answer and the `0x02/0x80`
status before the next:

preview 5 s → (video, if the camera is in another mode) → record start → 5 s → record stop → photo
mode → photo → video → slow motion → video → timelapse → video → hyperlapse → video → SuperNight →
video → preview 5 s

It stops at the first answer that is not `00`, a missing answer (5 s; a record or mode command is sent
once more with the same DUML seq after 1.5 s, a photo never), a status that does not confirm (6–8 s),
or a stalled preview. Then it stops a recording it started and switches back to video, and Wi-Fi is
restored as after any run. It leaves one short clip and one photo on the card.

```bash
go build -o ~/osmo-captures/liverecv ./docs/research/live-view/liverecv
~/osmo-captures/liverecv --dl-control --out ~/osmo-captures/dlctl1
```

`--pause` sets the wait between steps (3 s).

### Test run results (2026-12-11)

`liverecv --dl-control` (`~/osmo-captures/dlctl1`), camera about a metre away, in video mode at the
start. **Every step was accepted and confirmed (known):**

| step | answer `00` after | status confirmed after |
|---|---|---|
| record start | 366 ms | 774 ms (`starting` at 553 ms, then `recording`) |
| record stop (a 5 s clip) | 14 ms | 1.41 s (`stopping`, @2 `88`, then idle) |
| mode photo | 482 ms | 534 ms |
| photo | 16 ms | 36 ms (capturing, photos left 2651 → 2650) |
| mode video | 420 ms | 528 ms |
| mode slow motion | 352 ms | 572 ms |
| mode video | 449 ms | 628 ms |
| mode timelapse | 596 ms | 623 ms |
| mode video | 414 ms | 433 ms |
| mode hyperlapse | 341 ms | 404 ms |
| mode video | 543 ms | 866 ms |
| mode SuperNight | 341 ms | 506 ms |
| mode video | 453 ms | 568 ms |

No command needed a second copy. So the camera accepts control from a session without Mimo's extra
traffic (no `0x07/0xBA`, beats, polling or capability queries): registration as osmo-sync does it is
enough. All three trial modes joined the profile.

The preview, over 59 s: 1537 complete frames, none incomplete; 30 fps between commands. At each mode
change it paused 0.4–0.8 s and a new SPS came when the picture format changed (960×720 in photo mode,
1280×720 otherwise, level 3.1 or 3.2 by mode). After the photo it paused **2.1 s**, exactly while the
camera reported @2 = `84` (saving a photo): a "camera lost" timeout of 3 s is close to that, so the
live view should not count a pause as a stall while @2 shows the camera saving. Recording time left in
the status follows the mode (1934 s video, 1240 s slow motion, 1061 s timelapse, 2156 s SuperNight).

Open: during the recording the preview fell from about 2.3 to 0.14 Mbit/s (P-frames 9.7 KB → 0.6 KB,
still 30 fps). The lens saw darkness for the whole run (average luma 17, the black level), so this may
be only how a black picture compresses with recording's noise reduction; Mimo's preview held 3–4.5
Mbit/s while recording a lit scene. To check with a lit scene before relying on the preview while
recording, watching the preview while the camera records 10 s:

```bash
~/osmo-captures/liverecv --dl-record 10s --pipe --out ~/osmo-captures/dlrec1 \
  | ffplay -hide_banner -fflags nobuffer -flags low_delay -framedrop \
      -probesize 32 -analyzeduration 0 -vf setpts=0 -f h264 -
```

### Named status messages (`0x00/0x99`)

How Mimo gets them (**known** from the capture, cause **inferred**):

- The `cam_*` keys arrive as plain pushes (flags `00`, nothing to answer) from the moment Mimo's first
  `0x07/0xBA` is answered: 68 ms after it on the datalink, and 9–145 ms after it on Bluetooth in all
  three sessions of the log. Mimo's per-key `0x00/0x99` requests start later (0.3 s) and so are not what
  turns them on.
- Our own Bluetooth wake sends `0x00/0x2b [04 00]` as Mimo does and receives no `0x00/0x99` at all, and
  neither does any datalink session of ours: so `0x07/0xBA` is the one frame that comes right before
  the pushes in every Mimo session and never in ours.
- The camera answers `0x07/0xBA` with `e0`, which elsewhere means a refusal; the pushes start anyway.
- The per-key requests (`02 02 00 00 <id u16> 00×4 00 <len u16> <name len u16> <name> 00×4` to `0x28`)
  fetch the capability lists (`camcap_*`, for example the resolution and frame-rate pairs each mode
  offers). Those arrive with flags `40` and want an answer, which our policy never sends over UDP.

`0x07/0xBA` (to the Wi-Fi module `0x07`) carries `01 <op> 01 <counter> 00 45 33 a0 <len u16>` and then
`[key u16][len u8][value]` items. Mimo sends it in two forms: op `02` with keys 6, 7, 8 and 9 and no
values (by its shape a read: guess), on Bluetooth in every session and twice on the datalink; and, once
on the datalink, op `00` with key 0x0A set to a 15-digit string (by its shape a write of an identifier:
guess). Both were followed by the pushes.

**Parked candidate for reading the video parameters (decision of 2026-12-11: not now; to be decided
together with `02/18`).** Never sent. The read form only, on the datalink, once after registration,
byte for byte as Mimo sent it at 0.77 s:

```
55 23 04 2e 02 07 SS SS 40 07 ba 01 02 01 a2 00 45 33 a0 0c 00 06 00 00 07 00 00 08 00 00 09 00 00 CC CC
Mimo: 55 23 04 2e 02 07 ce f6 40 07 ba 01 02 01 a2 00 45 33 a0 0c 00 06 00 00 07 00 00 08 00 00 09 00 00 30 bd
```

App to Wi-Fi module `0x07`, flags `40`, 35 bytes, only the DUML seq and CRC16 varying. Expected: answer
`e0`, then `cam_status` and `cam_video_param_v2` pushes within about 150 ms. Risk: the meaning of keys
6–9 is unknown, and it is a Wi-Fi module command, so it would be a read-only exception to "no Wi-Fi
settings" by its shape, not by documentation. If it does not start the pushes, the next candidate would
be the write form, which I would not propose. With the pushes, a `02/18` change could be confirmed by
`cam_video_param_v2`. Which pairs are allowed would come from the capture's `camcap_video_format`,
hard-coded, since asking for it needs answers over UDP. In video mode it lists the resolutions `10`
(4K), `67` (4K 4:3), `2d` (2.7K), `5f` (2.7K 4:3) and `0a` (1080p), each at the rates `01 02 03 04 05 06
0a 07`, and 1080p also at `13` and `08` (read as 24, 25, 30, 48, 50, 60, 100, 120, 200 and 240 fps:
inferred from `03` = 30 and `06` = 60); in slow motion only `10`/`07`, `2d`/`07`, `0a`/`08` and
`0a`/`07`.

## Open questions after Step 1

- **Control during live view:** no second Bluetooth connection is possible during the session (runs
  1 and 2, [Control during live view](#control-during-live-view-2026-12-10)); option B (control over
  the datalink) works: record, photo and all six modes from our own session (test run of
  2026-12-11). Open: the preview's quality while recording (lit scene).
- **DJI Mimo latency baseline** (skipped for now, decision of 2026-12-10).
- **Behaviour at distance or through a wall** (skipped for now, decision of 2026-12-10).
- How the preview reacts to mode and resolution changes (new SPS, aspect ratio).
- Whether the `0x02` window is reliable (retransmissions) or lossy: no frame was lost at 1 m, so this
  needs a run at distance or through a wall.
- The unknown fragment-header fields (bytes 8–9, bits 13–15 of 17–18, byte 19) and the `0xff` NAL:
  harmless for decoding, possibly timestamps or exposure metadata.
- Whether the preview resolution or bit rate changes with the recording mode (4K, slow motion, photo).

## New frames that would need approval

None of these has been sent, and none is planned now.

1. **`RMVT` video handshake** (Step 2, only if Step 1 shows no usable stream). A datalink packet of
   type `0x00` (the handshake type) whose 16-byte payload is the ASCII `RMVT` followed by `01 01` and
   ten zero bytes:

   ```
   payload: 52 4d 56 54 01 01 00 00 00 00 00 00 00 00 00 00
   in our framing: [u16-LE 0x8000|24][sessionId][seq][00][xor] + payload  (24 bytes)
   ```

   Why: djictl sends it to "trigger video streaming" (`pkg/djiwifi/constants.go`, `controller.go`,
   CC0). Its README does not say it was verified on any model. Risk: unknown semantics at the transport
   layer; the worst plausible case is that the camera resets the datalink session, which osmo-sync
   already recovers from. It is not a DUML command, so `internal/safety` would need a separate
   datalink-level rule. I will ask again with the final bytes before sending it.

RTMP is dropped (decision of 2026-12-10); its frames are listed in §3 for reference only.

## What this means for the GUI architecture now

For Offshoot (the MyGo GUI), nothing has to be built now; these are the seams to leave room for.

1. **A preview surface in the camera screen layout.** A 16:9 area (the A5P also shoots 4:3) that can
   show a live bitmap, with states: off, starting, waiting for keyframe, live, stalled, ended (why).
   Until live view exists it can show the last thumbnail or nothing.
2. **Frames do not travel as events.** `pkg/osmo` events (and their JSON form, `docs/EVENTS.md`)
   carry state; video goes through a separate path (a callback or channel of
   encoded access units in order, dropped only up to the next keyframe, or decoded pictures, where
   latest wins). The CLI never sees it. Do not plan on funnelling frames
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
8. **No internet while live (product consequence, decision of 2026-12-10).** During live view the
   computer is on the camera's Wi-Fi access point, which has no internet; unlike a phone, a laptop
   usually has no mobile data to fall back on, so mail, chat, sync and calls stop for as long as the
   preview runs. Live view is therefore an **explicit mode the user enters** (a button, never
   started because a tab or window opened), shown with a clear notice for its whole duration
   ("connected to the camera's Wi-Fi, no internet until you leave live view"), and left
   **automatically** on exit, on idle and on errors, always returning to the usual network (the same
   restore as after a sync).

## Proposed API (design only, 2026-12-10)

A sketch for `pkg/osmo`, to be settled after the DJI Mimo capture (control). Nothing is implemented.

**An explicit operation.** Live view is a scheduler operation like `pull`: `OpLiveView`, holding the
camera lock, the Wi-Fi connection and the datalink (out of playback) for its duration.

```go
// StartLiveView joins the camera's Wi-Fi and starts the preview. Front ends call it
// only on an explicit user action; it emits LiveViewStarted with NoInternet set.
func (c *Client) StartLiveView(ctx context.Context, opt LiveViewOptions) (*LiveView, error)

type LiveViewOptions struct {
	// IdleTimeout ends the live view when the front end has not called Touch for
	// this long (default 2 min; 0 means the default, never "forever").
	IdleTimeout time.Duration
	// MaxDuration ends it in any case (default 30 min), so a forgotten window
	// cannot keep the computer off the internet.
	MaxDuration time.Duration
}

type LiveView struct{ /* … */ }

// Frames delivers complete access units in order. A P-frame depends on the one
// before it, so frames are never skipped one by one: when the reader is slow and
// the buffer fills, or a frame arrives incomplete, everything is dropped up to
// the next IDR, which is delivered first (Frame.Seq shows the gap). The picture
// then freezes for up to a second instead of corrupting. Closed when the live
// view ends.
func (v *LiveView) Frames() <-chan Frame
// Touch tells the live view the user is still watching (window visible, input).
func (v *LiveView) Touch()
// Stop ends it (reason "user") and restores Wi-Fi; Done/Reason report the end.
func (v *LiveView) Stop() error
func (v *LiveView) Done() <-chan struct{}
func (v *LiveView) Reason() EndReason

type Frame struct {
	AU       []byte    // H.264 Annex B, SEI and the DJI metadata NAL stripped (§4.10)
	Keyframe bool      // IDR, with SPS and PPS in AU
	Width    int       // from the SPS last seen
	Height   int
	Arrived  time.Time // the only clock the stream has
	Seq      uint64    // frames received; a gap means frames dropped up to this IDR
}
```

"Latest wins" belongs to decoded pictures only: the `Decoder` layer (below) keeps the newest
picture for the display and discards older ones, which is safe because decoding has already
happened in order.

**Exit reasons** (`EndReason`, also in the `live_view_ended` event): `user` (Stop), `idle` (no
Touch within IdleTimeout), `max_duration`, `canceled` (the caller's ctx, e.g. the app quits),
`camera_lost` (no complete frame for 3 s, or the datalink stops answering), `wifi_lost` (the computer
left the camera's network), `media_operation` (see below), `error`. Every reason ends the same way:
datalink closed, Wi-Fi restored, `wifi_restored` emitted; a failed restore is reported as today
(`wifi_restore_failed`).

**Events** (`docs/EVENTS.md`, JSON form): `live_view_started` (`ssid`, `interface`, `no_internet:
true`, `idle_timeout`, `max_duration`), `live_view_state` (`waiting_keyframe`, `live`, `stalled`),
`live_view_ended` (`reason`, `error`). **Frames never travel as events** and have no JSON form; the
`osmo-sync` CLI could offer `osmo-sync live --pipe` (H.264 on stdout for ffplay), itself an explicit
command that prints the no-internet notice to stderr.

**State.** `State` gains `LiveView` (`off`, `starting`, `waiting_keyframe`, `live`, `stalled`,
`ending`) next to `WiFi` (which shows the camera network, as during a sync). Media operations and
live view exclude each other: `List`, `Pull`, `Sync` while live fail with a new `ErrLiveViewActive`
(`live_view_active`, nothing sent), and the front end asks the user whether to leave live view
first; `media_operation` is the reason when it does.

**Control while live: pending option B.** If the Mimo capture confirms DUML control over the
datalink, `LiveView` gets `Record`, `Photo`, `SetMode` and a status derived from the datalink, under a
new, narrow `safety` profile approved byte for byte; `OpenControl` (R-SDK over Bluetooth) stays
unavailable while live, since the camera offers no Bluetooth connection then. Until that is settled,
front ends must not show control buttons during live view.

**Decoding: a per-OS interface in a public package.** Front ends talk only to `pkg/osmo`, so the
decoder lives under it, for example `pkg/osmo/video`:

```go
// Decoder turns Frames, fed in order, into pictures; NewDecoder picks the
// platform's. After a Seq gap it waits for the IDR that follows.
type Decoder interface {
	Decode(f osmo.Frame) (Picture, error) // may return no picture until a keyframe
	// Latest is the newest decoded picture, for a display that redraws at its own
	// pace (latest wins: older undisplayed pictures are discarded).
	Latest() (Picture, bool)
	Close() error
}

// Picture is 4:2:0 YUV as decoded, for a YUV-capable surface (MyGo Bitmap.UpdateYUV).
type Picture struct {
	Width, Height int
	Format        Format // NV12 or I420
	Planes        [3][]byte
	Strides       [3]int
}
```

Implementations: VideoToolbox (macOS, cgo, which the macOS build already needs for Bluetooth), Media
Foundation (Windows, through `golang.org/x/sys/windows` COM calls, no cgo), and an `ffmpeg` process
or VA-API (Linux). No FFmpeg linked into the binary.

**The CLAUDE.md rule change it needs:**

- "OS-independent protocol code" names the places allowed to hold OS-specific code; it would add
  the decoder package (`pkg/osmo/video/decode_*.go`), including cgo on macOS there.
- A new rule: live view starts only on an explicit user action, with the no-internet notice, and ends
  on idle and on exit with Wi-Fi restored; front ends never start it implicitly.
- When control over the datalink lands: the DUML control profile joins the R-SDK profiles in the
  "Read-only" / "R-SDK profiles" rules, with the same narrow-template discipline.

## Appendix A: capturing DJI Mimo's live view on Android (no root)

Written first for the live-view framing (settled by Step 1 without it), it now serves
[option B](#option-b-control-over-the-wi-fi-datalink): which link DJI Mimo uses to control the
camera while the preview runs, with which frames and answers. You run it; nothing here makes
osmo-sync send anything.

### What you need

- The Android phone with DJI Mimo, a USB cable, and on the Mac: `adb` (`brew install --cask
  android-platform-tools`) and Wireshark (it includes `tshark`).
- For Wi-Fi: PCAPdroid on the phone (Google Play or F-Droid), or, as the fallback, the Mac sniffing
  the camera's Wi-Fi (below).
- A folder outside the repository, for example `~/osmo-captures/` (or `reference/captures/`, which is
  git-ignored).

### Privacy before you start

- The Bluetooth log records **all** Bluetooth traffic of the phone while it is on: unpair or turn off
  other devices (watch, earbuds, car) for the recording.
- A bug report (`adb bugreport`) contains a lot of personal data besides the Bluetooth log (system
  logs, app names, accounts). Keep it local; I will only extract the Bluetooth log from it.
- Both captures will contain the **camera's Wi-Fi password** (Mimo reads it over BLE, and the Wi-Fi
  fallback needs it). Keep the files local; nothing is uploaded, nothing is committed.

### One-time setup on the phone

1. Developer options: Settings → About phone → tap "Build number" seven times.
2. Settings → System → Developer options (the path varies by vendor):
   - turn on **USB debugging**; connect the cable, accept the Mac's key on the phone; `adb devices`
     on the Mac must list the phone;
   - set **Enable Bluetooth HCI snoop log** to "Enabled" (some phones offer
     Disabled / Filtered / Enabled: choose Enabled, not Filtered, which drops payloads);
   - turn Bluetooth off and on again so the log starts.

### Wi-Fi with PCAPdroid, and whether it can see the camera traffic

PCAPdroid captures without root by acting as a local VPN. Set it up: Target app → DJI Mimo; Dump mode
→ "PCAP file" (saved on the phone); turn on "Full payload" if offered; start the capture and accept
the VPN prompt.

Can it see traffic to `192.168.2.1` when Mimo uses the camera's network? Most likely **yes, it is
routed into PCAPdroid**, but PCAPdroid may **not manage to pass it on**:

- PCAPdroid's VPN routes all IPv4 (`0.0.0.0/1` and `128.0.0.0/1`) and, as far as we can read its
  source (`CaptureService.java`), does not call `allowBypass()`. Android's documentation says that
  without `allowBypass()` "it is not possible for apps to side-step the VPN", even with
  `bindProcessToNetwork`. So Mimo's packets to the camera enter PCAPdroid (stated in the Android docs;
  inferred for PCAPdroid, whose docs say nothing about this case).
- PCAPdroid then forwards them through its own sockets on the phone's *default* network. A camera
  access point has no internet, so Android usually keeps mobile data as the default; the connection to
  `192.168.2.1` may then fail and Mimo may show no live view at all while capturing (inferred).
- Mitigation: turn **mobile data off** (and forget other saved Wi-Fi networks for the test) so the
  camera's Wi-Fi is the only network; accept "stay connected" if Android warns that it has no internet.
  On Samsung also turn off "Switch to mobile data" (Wi-Fi → Intelligent Wi-Fi), elsewhere "Adaptive
  connectivity" or "Wi-Fi assistant" if present.
- **Without PCAPdroid, Mimo does not need mobile data off**: it binds its own sockets to the camera's
  network. Mobile data off is needed only for the capture. Open Mimo once beforehand with internet
  (login, updates), since it may want the account at start.
- How to tell: in PCAPdroid's Connections tab, look for `192.168.2.1:9004` (UDP) from DJI Mimo with
  traffic flowing in both directions while Mimo shows the picture. If it is missing, marked as an
  error, or the live view breaks only while PCAPdroid runs, use the fallback below.

Its docs also say non-root mode captures only connections started by the phone; the datalink is
started by the phone, so that is not a limit here.

### Fallback: sniff the camera's Wi-Fi from the Mac (monitor mode)

1. Find the camera AP's channel: join the camera's Wi-Fi with the Mac once (osmo-sync does that), then
   Option-click the Wi-Fi menu: it shows the channel. Leave the camera network again.
2. Option-click the Wi-Fi menu → Open Wireless Diagnostics → menu Window → Sniffer; pick that channel
   and the widest bandwidth offered, Start. The Mac leaves its own network while sniffing; the file
   lands in `/var/tmp` (`*.pcap`).
3. **Start sniffing before the phone joins the camera's Wi-Fi**: Wireshark needs the WPA2 four-way
   handshake of the phone's connection to decrypt it. If Mimo is already connected, turn the phone's
   Wi-Fi off and on after sniffing has started.
4. After the recording, decrypt it yourself so the password never has to leave your hands: in
   Wireshark, Preferences → Protocols → IEEE 802.11 → enable decryption → Decryption keys → Edit → add
   a `wpa-pwd` key `password:SSID` (the camera's: the SSID shows in the Mac's Wi-Fi menu while osmo-sync is
   connected, the password is in osmo-sync's config file). Check that EAPOL frames 1–4 are present (filter `eapol`); without them nothing
   decrypts. Then export the camera's UDP as in "Handing the files over" below, with the extra `-o`
   options shown there.

### Recording

1. Start the Wi-Fi capture (PCAPdroid, or the Mac sniffer). Check that the HCI snoop log is enabled.
2. Keep the actions **at least 10 s apart**: then they can be matched to the packets by their order
   and the pauses, and the clocks of phone and Mac need not agree. Note each action with the time
   from the phone's clock (minutes are enough).
3. The script for option B (camera on, in video mode, idle, not connected to anything):

   | # | action | then wait |
   |---|---|---|
   | 1 | open Mimo, let it connect to the camera; open the camera view until the picture appears | 15 s |
   | 2 | tap record | 10 s |
   | 3 | tap stop | 10 s |
   | 4 | switch the mode to photo | 10 s |
   | 5 | tap the shutter (one photo) | 10 s |
   | 6 | switch the mode back to video | 10 s |
   | 7 | optional: switch to slow motion, wait 10 s, back to video | 10 s |
   | 8 | leave the camera view (preview off) | 10 s |
   | 9 | disconnect the camera in Mimo | 5 s |

   This leaves one short video and one photo on the camera. Mimo connecting may make the camera
   forget osmo-sync's remote (not known, `docs/PROTOCOL.md` §10.2); if so, osmo-sync asks for
   approval on the camera screen again next time.
4. Stop the Wi-Fi capture (PCAPdroid: stop; the file is where you chose when starting, typically
   `Download/`: `adb pull /sdcard/Download/<name>.pcap ~/osmo-captures/mimo1/`; Mac sniffer: Stop).
5. Bluetooth log: `adb bugreport ~/osmo-captures/mimo1/bugreport.zip` (takes a few minutes). The
   snoop log is inside, usually `FS/data/misc/bluetooth/logs/btsnoop_hci.log` (vendors differ;
   Samsung: `FS/data/log/bt/`). Unzip only that file if you prefer handing over less:
   `unzip -j ~/osmo-captures/mimo1/bugreport.zip '*btsnoop_hci*' -d ~/osmo-captures/mimo1/`.
6. Turn the HCI snoop log off again in Developer options.

### Handing the files over

Leave in `~/osmo-captures/`: the Wi-Fi pcap (for the Mac sniffer: the decrypted `udp.tsv` from the
commands below; the raw sniffer file is not needed), `btsnoop_hci.log` (or the bug report), the notes
with timestamps and the stopwatch photos. Do not write the password into the notes. Tell me the folder
path; I read the files locally. A first look you can do yourself:

```bash
tshark -r ~/osmo-captures/<wifi>.pcap -q -z conv,udp                 # which ports carry the bulk
tshark -r ~/osmo-captures/<wifi>.pcap -Y 'ip.addr==192.168.2.1 && udp' \
       -T fields -e frame.time_relative -e ip.src -e udp.srcport -e udp.payload > ~/osmo-captures/udp.tsv
python3 docs/research/live-view/stream_probe.py ~/osmo-captures/udp.tsv
```

(For the Mac-sniffer capture add `-o wlan.enable_decryption:TRUE -o 'uat:80211_keys:"wpa-pwd","<password>:<SSID>"'`
to the `tshark` calls.)


## Appendix B: `stream_probe.py`

`docs/research/live-view/stream_probe.py` (Python 3, standard library only) reads an osmo-sync debug
log, a classic pcap from `en0`, or a `tshark` TSV export, and for the `0x02` datagrams reports: count,
sizes, bitrate, seq steps, entropy, the first bytes of each datagram side by side (to spot an inner
header), offsets that never change, and Annex-B start codes with their H.264 and H.265 NAL types. It
writes the concatenated payloads (with a chosen header length skipped) to a `.bin` for `ffprobe`. It
never talks to a camera.

## Appendix C: `liverecv`

`docs/research/live-view/liverecv` is described in [Step 1](#spike-plan). Flags: `--for` (recording
time, default 10 s), `--out` (folder), `--skip` (bytes dropped per `0x02` datagram in `stream.bin`,
default 8), `--pipe` (complete H.264 frames to stdout, from the first IDR on, without SEI and the `0xff` NAL),
`--pipe-raw` (with `--pipe`: frames exactly as received), `--ack` (receive slice between ACKs, default
30 ms), `--dl-control` (the control test, with `--pause`), `--dl-record <d>` (preview, record for
`d`, stop, preview), `--camera`, `--debug` (the osmo-sync hex-dump log; large, since every `0x02` datagram is
dumped) and `--replay <capture.pcap>` (no camera: rerun a capture through the recorder). Output:
`capture.pcap`, `stream.bin` (raw payloads), `stream.h264` (reassembled frames), `frames.csv` (per
frame: id, fragments, bytes, first and last arrival in ms, IDR) and `rate.csv`. It takes the camera
lock like any osmo-sync command, so it cannot run alongside the CLI or the TUI. Its tests
(`go test ./docs/research/live-view/liverecv`) check the recorder's files and the reassembly (a lost
fragment, fragments out of order) and the cleaning of access units on synthetic data.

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
