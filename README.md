# osmo-sync

Cross-platform command-line tool and terminal UI to pull photos and videos from DJI Osmo cameras over
Wi-Fi, without DJI Mimo.

osmo-sync wakes the camera over Bluetooth LE, moves your computer onto the camera's Wi-Fi for the
duration of the download, sorts files into `YYYY-MM-DD` folders, and then puts your Wi-Fi back the way
it was.

The protocol is documented in [`docs/PROTOCOL.md`](docs/PROTOCOL.md).

## Features

- **Read-only by construction.** Every frame passes an allowlist right before it is sent; delete,
  format, shoot and settings commands are refused in code.
- **Incremental.** Files already on disk with the same name and size are skipped; interrupted downloads
  resume from a `.part` file.
- **Both storages.** SD card and internal storage, with paging for long lists.
- **Series.** Bursts, interval shots and looping-recording chapters are expanded into all their files.
- **Files over 4 GiB.**
- **Date folders.** Files go into `YYYY-MM-DD/` by capture date; the file's modification time is set to
  the capture time.
- **Optional `.LRF` proxies** (low-res 720p copies of each video).
- **Wi-Fi restore** on exit, including after Ctrl-C.
- **Terminal UI.** Run `osmo-sync` with no arguments to browse the camera, pick files and watch the
  downloads; the commands stay for scripts, with `--json` output.
- **Private by default.** The camera's Wi-Fi password, the names of your saved networks and the names of
  other Bluetooth devices never reach the output or the debug log.

## Requirements

| OS | status | Bluetooth LE | Wi-Fi switching |
|---|---|---|---|
| macOS | **tested** on macOS 26.7.2, Apple Silicon | CoreBluetooth | `networksetup` |
| Linux | implemented, untested | BlueZ over D-Bus | NetworkManager (`nmcli`) |
| Windows | implemented, untested | WinRT (Windows 10 or later) | `netsh wlan` |

Other operating systems are not supported: the Bluetooth library has no backend for them, and the Wi-Fi
step reports a clear error.

**Cameras:**

| camera | status |
|---|---|
| DJI Osmo Action 5 Pro | tested |
| Other Osmo cameras with the same protocol | may work, untested |

**Build:** Go 1.25 or later. The only third-party dependency is
[`tinygo.org/x/bluetooth`](https://github.com/tinygo-org/bluetooth).

### macOS

- Xcode Command Line Tools (`xcode-select --install`). The Bluetooth backend uses cgo, so the macOS
  binary must be built on macOS; it cannot be cross-compiled.
- Bluetooth access for your terminal app. macOS grants Bluetooth to the app the command runs in
  (Terminal, iTerm2, VS Code), not to the binary:
  1. Run `osmo-sync scan`. The first time, macOS asks for permission: click **Allow**.
  2. If no prompt appears, or you get `not authorized`, open **System Settings → Privacy & Security →
     Bluetooth** and enable your terminal.
  3. Restart the terminal.
- Location access is **not** needed. Without it macOS hides the name of the current Wi-Fi network,
  which affects how Wi-Fi is restored (see [Limitations](#limitations)).

### Linux

- BlueZ 5.48 or later, running (`bluetoothd`), with the adapter powered on. Your user needs access to
  BlueZ over the system D-Bus; on most desktop distributions the logged-in user has it, otherwise check
  your distribution's `bluetooth` group or polkit rules.
- NetworkManager managing the Wi-Fi adapter, and permission for your user to create, activate and
  delete connections with `nmcli` (the default for the logged-in user of a desktop session).

### Windows

- Windows 10 or later with a Bluetooth LE adapter (the WinRT Bluetooth APIs).
- The WLAN AutoConfig service (on by default) for `netsh wlan`.
- Nothing else to install: the Windows binary builds with the Go toolchain alone.

## Install

```bash
git clone <this repository> osmo-sync && cd osmo-sync
go build -o bin/osmo-sync ./cmd/osmo-sync
# optional: put it on your PATH
go install ./cmd/osmo-sync
```

On Windows, build `bin\osmo-sync.exe` the same way.

## Quick start

Turn on the camera's wireless connection (Bluetooth), as you would for DJI Mimo.

```bash
osmo-sync scan                      # the camera shows up: OsmoAction, model OsmoAction5Pro
osmo-sync pair                      # the first time, confirm the request on the camera screen
osmo-sync list                      # what is on the camera
osmo-sync pull --dest ~/Movies/Osmo # download what is new
```

`pair` is needed only once: after that the camera recognises this computer without confirmation. `list`
and `pull` pair on their own if needed.

While `list` or `pull` runs, your computer is off your network and on the camera's access point, so
**you have no internet access** during that time. Wi-Fi is restored at the end, including after Ctrl-C.

## Terminal UI

Run `osmo-sync` with no arguments in a terminal (it needs one for input and output; global flags such
as `--camera` or `--debug` still apply). The screen fits 80×24 and follows resizes; `NO_COLOR` turns
colours off, and every state is also spelled out in text.

> **No internet while connected.** Syncing and browsing put this computer on the camera's Wi-Fi. The
> status bar says `Wi-Fi: CAMERA, no internet` while that lasts. Wi-Fi is put back when the operation
> ends, on errors, on Esc, and before the UI quits on `q`, Ctrl-C or a signal.

| screen | what it does | keys |
|---|---|---|
| Home | status bar (camera, last sync, Wi-Fi) and the menu | `↑↓`/`1`–`6`, `enter`, `q` |
| Sync new files | like `osmo-sync sync`; the first time it asks whether to take everything or start from a date | `a`, `d`, `esc` cancels |
| Browse camera files | connects and lists both storages: name, type (video/photo/series), storage, size, length, resolution and fps, `✓` if already downloaded. A series is one row | `↑↓`, `space` select, `a` all, `/` filter, `tab` storage, `→`/`←` open/close a series, `enter` download, `esc` leave (restores Wi-Fi) |
| Downloads | file and overall progress, speed, ETA, files skipped and not finished | `esc` cancels |
| Pair camera | waits for the confirmation on the camera screen, with its timeout | `esc` cancels |
| Settings | destination folder, storage shown first, debug log; saved in the config file | `tab`, `space`, `ctrl+s` |
| Diagnostics | Bluetooth probe: the frames the camera sends for 15 s | `esc` cancels |

Errors appear under the screen with a hint. `q` quits from anywhere except while typing in a field,
where Ctrl-C does.

## Commands

| command | what it does |
|---|---|
| `scan [--timeout 8s]` | finds DJI cameras nearby. Names of other Bluetooth devices are not printed |
| `pair` | pairs (one on-screen confirmation the first time) and saves the camera's Wi-Fi SSID and password |
| `list` | lists files on the SD card and internal storage: date, size, duration, path |
| `pull` | downloads what is not on disk yet into `<dest>/YYYY-MM-DD/` |
| `sync [--dest DIR] [--since DATE \| --all] [--with-lrf] [--dry-run]` | the whole routine in one go: find the camera, pair if needed, download what is new since the last sync, restore Wi-Fi |
| `probe`, `session` | diagnostics: BLE only / the whole path up to playback mode, without downloading |

### `pull`

| flag | default | |
|---|---|---|
| `--dest DIR` | the UI's setting, else `~/Movies/Osmo` | where to put the files |
| `--since YYYY-MM-DD` | all | only files taken on or after this date |
| `--with-lrf` | off | also fetch the `.LRF` low-res proxy (720p) of each video |
| `--dry-run` | off | show what would be downloaded, download nothing |
| `--dump-manifest FILE` | | save the raw list frames, for debugging |

How it works:

- **Folder.** Taken from the capture date in the file name (`DJI_20261204144000_0118_D.MP4` →
  `2026-12-04/`). If the name has no date, the file time from the camera's list is used. The file's
  modification time on disk is set to the capture time.
- **Skipping.** A file is skipped if one with the same name and size already exists, so a repeated
  `pull` fetches only what is new.
- **Resuming.** Files are written to `<name>.part` first. After a dropped connection or Ctrl-C the next
  run continues where it stopped (`resuming … at 326.0 MiB`). Transient camera errors (`404`/`500`)
  are retried. A file that keeps stalling is skipped, the run moves on and reports an error at the end;
  run `pull` again to finish it.
- **Disk space** is checked before downloading starts.

Examples:

```bash
osmo-sync pull --dry-run                         # what would be downloaded
osmo-sync pull --since 2026-12-01                # December only
osmo-sync pull --dest /Volumes/SSD/Osmo --with-lrf
osmo-sync --camera OsmoAction pull               # when several cameras are nearby
```

### `sync`

`sync` remembers, per camera, when it last finished successfully, the capture time of the newest file
the camera had then, and the highest file number (the `NNNN` in `DJI_<time>_NNNN_D.MP4`) per storage. The
next `sync` takes the files taken from that time on, by the camera's own clock, so a camera clock that
is off does not make files go missing, and also those numbered after the last sync. The number covers
a camera clock that went backwards (a reset clock stamps new files with an old date): such files are
taken, with a warning to check the camera's date and time. Files that are already in `--dest` are
skipped as with `pull`, so overlap costs nothing. A sync where a file did not finish records nothing;
the next one starts from the same place.

The first `sync` with a camera has nothing to start from and stops (before touching Wi-Fi) with a hint:
say where to start once, and from then on plain `sync` is enough.

```bash
osmo-sync sync --since 2026-12-01   # first time: from December on
osmo-sync sync --all                # or: everything on the camera
osmo-sync sync                      # every time after that
```

### `list`

```bash
osmo-sync list
osmo-sync list --dump-manifest a5p.bin   # save the camera's raw answer
osmo-sync list --replay a5p.bin          # decode a saved answer without a camera
```

### Global flags

Global flags can go before or after the command name.

| flag | |
|---|---|
| `--json` | print newline-delimited JSON events instead of text, for scripts (schema: [`docs/EVENTS.md`](docs/EVENTS.md)) |
| `--debug` | write a log with a hex dump of every BLE/UDP frame to `./osmo-sync-debug-<time>.log` |
| `--log FILE` | the same, to the given file |
| `--camera NAME\|ID` | which camera to use: part of its name, or the ID printed by `scan` |
| `--home-wifi SSID` | the network to rejoin afterwards (see [Limitations](#limitations)) |
| `--wifi-timeout 45s` | how long to wait for the camera's access point to come up |
| `--shared-identifier` | pair with a well-known fixed identifier instead of this install's own. A fallback for when normal pairing fails |
| `--keepalive` | send a BLE keepalive once a second (off by default: the link holds without it) |
| `--sync-time` | set the camera clock and time zone to this computer's. This is the only command that changes camera state, so it is off by default |

## How it works

1. **Bluetooth LE.** osmo-sync finds the camera by its DJI manufacturer data, opens a session, pairs
   with a per-install identifier (the camera asks for confirmation once), wakes the camera and reads
   its Wi-Fi SSID and password.
2. **Wi-Fi.** It records your current Wi-Fi state and joins the camera's access point (`192.168.2.1`).
3. **Datalink.** Over UDP it performs a handshake, registers, puts the camera into playback mode and
   keeps that mode held for the rest of the run.
4. **Media list.** It pages through the file list of both storages and expands series into their files.
5. **Download.** Files come over plain HTTP from the camera, with `Range` resume.
6. **Cleanup.** It leaves playback mode, drops the camera network and restores your Wi-Fi.

The details, frame formats and constants are in [`docs/PROTOCOL.md`](docs/PROTOCOL.md).

## Using it as a Go library

The CLI is a thin front end over [`pkg/osmo`](pkg/osmo): a `Client` with `Scan`, `Pair`,
`Connect`/`Disconnect`, `Battery`, `List` and `Pull`, all cancellable through a `context.Context`, with
progress as typed events on a channel and errors that match sentinels such as `osmo.ErrWiFiJoin` with
`errors.Is`. Wi-Fi is restored on success, error and cancellation. `pkg/osmo/osmotest` provides a fake
camera for tests. See the runnable examples in [`pkg/osmo/example_test.go`](pkg/osmo/example_test.go).

## Security and data

- **Read-only.** Every frame goes through an allowlist (`internal/safety`) right before it is sent.
  Delete, format, shoot and settings commands are blocked in code, even if one were built by mistake.
  The HTTP client can only send `GET`/`HEAD` to `/v2`. Files on the camera are **never deleted** after
  downloading.
- **Config.** `osmo-sync/config.json` in the user config directory, mode `0600`, directory `0700`:
  - macOS: `~/Library/Application Support/osmo-sync/`
  - Linux: `$XDG_CONFIG_HOME/osmo-sync/` (usually `~/.config/osmo-sync/`)
  - Windows: `%AppData%\osmo-sync\`

  It holds the pairing identifier, the camera's Wi-Fi SSID and password, and where the last sync
  ended. `OSMO_SYNC_CONFIG_DIR`
  overrides the directory. A config from an older version in `~/.config/osmo-sync/` is moved to the new
  location on first run, so the camera keeps recognising this computer.
- **Wi-Fi password.** Never written to the output or the debug log: frames that carry it are masked in
  the hex dumps.
- **Debug log.** Created with mode `0600`. It contains camera file names and protocol data. Names of
  other Bluetooth devices and of your Wi-Fi networks, including `--home-wifi`, do not appear in it.

## Limitations

- **Only the Osmo Action 5 Pro on macOS is tested.** The Linux and Windows Wi-Fi backends are covered
  by unit tests only. The test camera had no SD card: SD reads follow the protocol description but have
  not run on hardware. Lists longer than 45 files per storage (several pages) are tested against a
  simulated camera only.
- **Restoring Wi-Fi on macOS.** macOS 14+ hides the current network name from apps without Location
  access, so osmo-sync does not know which network you were on. Afterwards it removes the camera
  network from Known Networks (if it was not there before) and power-cycles Wi-Fi, and macOS rejoins
  its usual network. If it picks the wrong one, use `--home-wifi "Network name"`.
- **Restoring Wi-Fi on Linux and Windows.** The previously active connection or profile is
  reactivated, and the camera's connection or profile is deleted if osmo-sync created it.
- **The camera password on the command line (macOS only).** `networksetup` takes the password only as
  a command-line argument, so other users of the same Mac can see it in `ps` for the moment the join
  takes. This is the camera's access-point password, not your network's. On Linux it goes to `nmcli`
  through a `passwd-file`, and on Windows through a profile file; both are temporary files with mode
  `0600`, deleted as soon as the command returns. On Linux the password is also not stored in the
  NetworkManager profile (`wifi-sec.psk-flags 2`).
- **netsh output is localized.** The Windows backend parses English `netsh wlan` output; on other
  display languages it may not find the Wi-Fi interface.
- **Series.** The camera lists a photo series (burst, interval: `…_D_001.JPG`, `_002`, …) and the
  chapters of a looping recording as a single file. After the list, `list` and `pull` ask the camera for
  the contents of each series and download every file. Tested on the Action 5 Pro with a 9-frame burst;
  looping recordings are tested only against dumps from other models.
- **Hidden companion files.** The camera does not list `.DNG` (JPEG+RAW) or `.WAV` (backup audio), so
  they are not downloaded. `.LRF` proxies are downloaded only with `--with-lrf`.
- **Dates.** Dates from file names follow the camera's clock; if it is wrong, files land in the wrong
  folder. `--sync-time` sets the camera clock from this computer.
- **Sizes over 4 GiB.** For videos over 4 GiB the camera leaves the regular size field of the list
  empty, so `list` shows `?`. `pull` gets the size from the camera's HTTP server.

## Troubleshooting

| symptom | what to do |
|---|---|
| `not authorized` / camera not found | on macOS, give your terminal Bluetooth access (see [macOS](#macos)); on Linux, check that `bluetoothd` is running and the adapter is on. Make sure the camera's wireless connection is on and it is not connected to a phone running DJI Mimo |
| pairing hangs | confirm the request on the camera screen. If that does not help, try `--shared-identifier` |
| `could not join "OsmoAction"` | the camera is still bringing up its access point: increase `--wifi-timeout 90s` |
| your computer did not return to its network | pick the network manually, or pass `--home-wifi` next time |
| `automatic Wi-Fi switching is not implemented on this OS` | only macOS, Linux (NetworkManager) and Windows are supported |
| a download did not finish | run `osmo-sync pull` again: it resumes from the `.part` file |
| `the camera did not answer the list request` | run it again. If it keeps happening, turn the camera off and on |

When reporting a problem, run with `--debug` and attach the log.

## Development

```bash
go test ./...       # DUML codec, allowlist, pairing, datalink, list parser, download, Wi-Fi backends
go vet ./...
GOOS=linux go build ./... && GOOS=windows go build ./...
```

The list parser is checked against 16 reference dumps from other Osmo models
(`internal/manifest/testdata/models`) and real Osmo Action 5 Pro dumps
(`internal/manifest/testdata/a5p_*.bin`).

All code, comments, documentation and commit messages are in English (see [`CLAUDE.md`](CLAUDE.md)).

## Roadmap

Not planned for now, but the natural next steps for the Wi-Fi layer:

- **macOS: CoreWLAN** instead of `networksetup`. Joining through the CoreWLAN framework would keep the
  camera password off the command line.
- **Windows: Native Wifi API** (`WlanConnect` and related `wlanapi.dll` calls) instead of `netsh wlan`.
  It returns structured data, so the backend would no longer depend on the display language, and the
  profile would not need a temporary file.

## Acknowledgements

The protocol is based on reverse engineering by Konrad Iturbe ([Osmosis](https://github.com/KonradIT/osmosis), MIT) and Dmytro Antonov ([dji-remote](https://github.com/dimadesu/dji-remote), MIT); the license texts are in [`THIRD_PARTY_LICENSES`](THIRD_PARTY_LICENSES).

## License

[MIT](LICENSE) © 2026 Artur Dzhankulanov. Third-party notices are in
[`THIRD_PARTY_LICENSES`](THIRD_PARTY_LICENSES).
