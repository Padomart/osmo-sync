# osmo-sync: notes for contributors and coding agents

Cross-platform Go CLI and terminal UI that pull photos and videos from DJI Osmo cameras over Bluetooth LE + Wi-Fi.
The protocol is described in `docs/PROTOCOL.md`; code comments refer to its sections as
`docs/PROTOCOL.md §N`.

## Rules

- **English only.** All code, comments, documentation and commit messages are in English.
- **Read-only.** Never send the camera commands that delete (`0x00/0x28`), format, shoot or change
  settings. Every outgoing frame goes through `internal/safety`; extend the allowlist only for read-only
  commands and add a test in `internal/safety` for every change.
- **R-SDK profiles.** R-SDK frames (the camera's remote protocol, `internal/rsdk`) pass only
  `safety.CheckRSDK` under an explicit profile, as narrow templates (one cmd_type, exact payload). The
  DUML path (`scan`, `pair`, `list`, `pull`, `sync`) refuses every R-SDK frame, and its allowlist does
  not change. A control profile may only be enabled by the control commands; never delete, format,
  reset, firmware, Wi-Fi/network settings or anything persistent. The remote device id and MAC are
  masked in debug logs.
- **Live-view control.** Record, photo and mode switches during the live view are DUML frames on the
  datalink; they pass only `safety.CheckLiveControl` (`docs/PROTOCOL.md` §8.2), exact 14-byte templates,
  called only by the live-view session. `Policy` keeps refusing them. A new frame there needs the exact
  bytes approved first and a test in `internal/safety`.
- **Live view only on request.** `StartLiveView` runs only on an explicit user action (front ends never
  start it implicitly, e.g. on connect or at start-up); it takes this computer off the internet, so it
  always ends on idle, on a maximum duration and on exit, with Wi-Fi restored. Media operations never end
  a live view on their own: only with `EndLiveView`, set after asking the user.
- **Privacy.** Never log the camera's Wi-Fi password, the names of the user's Wi-Fi networks, or the
  names of non-camera Bluetooth devices. The config file and debug logs are created with mode `0600`.
- **Self-contained.** The repository does not reference or depend on other protocol projects. The only
  attribution is the Acknowledgements line in `README.md` and `THIRD_PARTY_LICENSES`.
- **Front ends talk only to `pkg/osmo`.** The CLI (`cmd/osmo-sync`) and the TUI use the public core
  package, never `internal/` directly. The core never prints, exits or parses flags: it reports through
  events and returns typed errors (`docs/EVENTS.md` documents the JSON form; keep it in sync).
- **OS-independent protocol code.** Only `internal/wifi` (per-OS backends behind `wifi.Backend`) and
  small per-OS helpers (such as `internal/pull/free_*.go`, `internal/proclock/lock_*.go`) may contain
  OS-specific code. The one exception is the live view's decoder, `pkg/osmo/video`
  (`decode_darwin.go`, cgo with VideoToolbox; `decode_other.go` returns `ErrNoDecoder`): it decodes
  pictures and never talks to the camera.
- **One process at a time.** Every `Client` operation holds `camera.lock` in the config directory
  (`internal/proclock`, an OS file lock with the owner's PID) for its duration, and a Wi-Fi connection
  until `Disconnect`; another osmo-sync gets `ErrInUse` ("camera is busy"). Config paths go
  through `os.UserConfigDir()`.
- **One commit per task**, with a clear English message.

## Checks before committing

```bash
gofmt -l . && go vet ./... && go test ./...
GOOS=linux go build ./... && GOOS=windows go build ./...
go build ./...   # macOS: native only, the Bluetooth backend needs cgo
go run ./internal/tools/golicenses -check   # after go.mod changes: make licenses
```

(`make check` runs all of these.)

## Layout

| path | what |
|---|---|
| `licenses.go` | package `osmosync`: the license files, embedded for `osmo-sync licenses` |
| `cmd/osmo-sync` | CLI: `scan`, `pair`, `list`, `pull`, `sync`, diagnostics, `licenses`; `--json` |
| `pkg/osmo` | public core: `Client`, events, typed errors, `Transport` seam |
| `pkg/osmo/osmotest` | fake camera for tests |
| `pkg/osmo/video` | live-view frames to pictures: VideoToolbox on macOS, `ErrNoDecoder` elsewhere |
| `internal/tui` | the terminal UI (Bubble Tea); imports `pkg/osmo` only |
| `internal/duml` | DUML frame codec, CRCs, addresses |
| `internal/ble` | BLE scan, session, pairing, Wi-Fi credentials; the R-SDK remote link |
| `internal/rsdk` | R-SDK frame codec, CRCs, connection, status pushes |
| `internal/wifi` | joining the camera access point and restoring Wi-Fi, per OS |
| `internal/datalink` | UDP datalink: handshake, registration, playback hold |
| `internal/manifest` | media list queries and the manifest parser |
| `internal/download` | HTTP download with resume |
| `internal/pull` | planning and running a `pull` |
| `internal/safety` | the outgoing-frame allowlist |
| `internal/config` | identifier and per-camera credentials |
| `internal/proclock` | the cross-process camera lock (flock / LockFileEx, PID inside) |
| `internal/tools/golicenses` | generates `THIRD_PARTY_LICENSES_GO` (`make licenses`) |
| `reference/` | local research checkouts, git-ignored, never committed |
