# osmo-sync

[![CI](https://github.com/Padomart/osmo-sync/actions/workflows/ci.yml/badge.svg)](https://github.com/Padomart/osmo-sync/actions/workflows/ci.yml)

Cross-platform command-line tool and terminal UI to pull photos and videos from DJI Osmo cameras over
Wi-Fi, without DJI Mimo.

osmo-sync wakes the camera over Bluetooth LE, moves your computer onto the camera's Wi-Fi for the
duration of the download, sorts files into `YYYY-MM-DD` folders, and then puts your Wi-Fi back the way
it was.

![osmo-sync terminal UI](docs/tui.gif)

The protocol is documented in [`docs/PROTOCOL.md`](docs/PROTOCOL.md).

Not affiliated with or endorsed by DJI. DJI and Osmo are trademarks of SZ DJI Technology Co., Ltd.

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

| OS      | status                                    | Bluetooth LE                | Wi-Fi switching          |
| ------- | ----------------------------------------- | --------------------------- | ------------------------ |
| macOS   | **tested** on macOS 26.7.2, Apple Silicon | CoreBluetooth               | `networksetup`           |
| Linux   | implemented, untested                     | BlueZ over D-Bus            | NetworkManager (`nmcli`) |
| Windows | implemented, untested                     | WinRT (Windows 10 or later) | `netsh wlan`             |

Other operating systems are not supported: the Bluetooth library has no backend for them, and the Wi-Fi
step reports a clear error.

**Cameras:**

| camera                                    | status             |
| ----------------------------------------- | ------------------ |
| DJI Osmo Action 5 Pro                     | tested             |
| Other Osmo cameras with the same protocol | may work, untested |

**Build:** Go 1.26 or later. Dependencies: [`tinygo.org/x/bluetooth`](https://github.com/tinygo-org/bluetooth)
for Bluetooth LE, and [Bubble Tea](https://github.com/charmbracelet/bubbletea), Bubbles and Lip Gloss
(v2, `charm.land/...`) for the terminal UI.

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

Each [release](https://github.com/Padomart/osmo-sync/releases) has prebuilt binaries for macOS
(`darwin`), Linux and Windows, on `amd64` and `arm64`, in two forms; `checksums.txt` covers both:

- **An archive**, `osmo-sync_<version>_<os>_<arch>.tar.gz` (`.zip` on Windows): the binary with the
  README and the license files.
- **The bare binary**, `osmo-sync_<version>_<os>_<arch>` (`.exe` on Windows). It carries the license
  texts itself: `osmo-sync licenses`. On macOS and Linux, make it executable after downloading:

  ```bash
  mv osmo-sync_*_darwin_arm64 osmo-sync && chmod +x osmo-sync   # e.g. on an Apple silicon Mac
  ```

The macOS binaries are not signed: clear the download quarantine with
`xattr -d com.apple.quarantine osmo-sync` (after unpacking the archive, or on the bare binary), or
build from source. With Go installed:

```bash
go install github.com/Padomart/osmo-sync/cmd/osmo-sync@latest
```

Or from a checkout:

```bash
git clone https://github.com/Padomart/osmo-sync.git && cd osmo-sync
go build -o bin/osmo-sync ./cmd/osmo-sync
```

On Windows, build `bin\osmo-sync.exe` the same way. On macOS, build on macOS (see [macOS](#macos)).

## Quick start

Turn on the camera's wireless connection (Bluetooth), as you would for DJI Mimo.

**Interactively:** run `osmo-sync` with no arguments and pick _Sync new files_ (see
[Terminal UI](#terminal-ui)).

**From the command line or a script:**

```bash
osmo-sync scan                 # the camera shows up: OsmoAction, model OsmoAction5Pro
osmo-sync pair                 # the first time, confirm the request on the camera screen
osmo-sync list                 # what is on the camera
osmo-sync sync --all           # the first time: everything on the camera
osmo-sync sync                 # from then on: what is new since the last sync
```

`pair` is needed only once: after that the camera recognises this computer without confirmation. The
other commands pair on their own if needed. Files go to `~/Movies/Osmo/YYYY-MM-DD/` unless you pass
`--dest` or set a folder in the UI's Settings.

> **No internet while connected.** While osmo-sync talks to the camera over Wi-Fi (`list`, `pull`,
> `sync`, `session`, and Browse and Sync in the UI), your computer is off your network and on the
> camera's access point. Wi-Fi is restored at the end, on errors, and after Ctrl-C.

## Terminal UI

Run `osmo-sync` with no arguments in a terminal (it needs one for input and output; global flags such
as `--camera` or `--debug` still apply). The screen fits 80×24 and follows resizes; `NO_COLOR` turns
colours off, and every state is also spelled out in text.

While the computer is on the camera's Wi-Fi the status bar says `Wi-Fi: CAMERA, no internet`. Wi-Fi is
put back when the operation ends, on errors, on Esc, and before the UI quits on `q`, Ctrl-C or a
signal: the UI waits for it (`Quitting when Wi-Fi is back.`).

| screen              | what it does                                                                                                                                                 | keys                                                                                                                                  |
| ------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------- |
| Home                | status bar (camera, last sync, Wi-Fi) and the menu                                                                                                           | `↑↓`/`1`–`7`, `enter`, `q`                                                                                                            |
| Sync new files      | like `osmo-sync sync`; the first time it asks whether to take everything or start from a date                                                                | `a`, `d`, `esc` cancels                                                                                                               |
| Browse camera files | connects and lists both storages: name, type (video/photo/series), storage, size, length, resolution and fps, `✓` if already downloaded. A series is one row | `↑↓`, `space` select, `a` all, `/` filter, `tab` storage, `→`/`←` open/close a series, `enter` download, `esc` leave (restores Wi-Fi) |
| Camera control      | **changes the camera's state.** Bluetooth only: live status (mode, recording time, battery, space); `space` is the shutter, like the camera's button: a photo in photo mode, else start or stop a recording (the key help says which). Leaving never stops a recording | `space` shutter, `m` mode, `esc` back |
| Downloads           | file and overall progress, speed, ETA, files skipped and not finished                                                                                        | `esc` cancels                                                                                                                         |
| Pair camera         | waits for the confirmation on the camera screen, with its timeout                                                                                            | `esc` cancels                                                                                                                         |
| Settings            | destination folder, storage shown first, debug log (its path is shown on Home); saved in the config file                                                     | `tab`, `space`, `ctrl+s`                                                                                                              |
| Diagnostics         | Bluetooth probe: the frames the camera sends for 15 s                                                                                                        | `esc` cancels                                                                                                                         |

Errors appear under the screen with a hint. `q` quits from anywhere except while typing in a field,
where Ctrl-C does. Settings are stored in the config file (see [Security and data](#security-and-data))
and also give the commands their default `--dest`.

## CLI reference

```text
osmo-sync [global flags]                      the terminal UI (needs a terminal)
osmo-sync [global flags] <command> [flags]    one command, for the shell and scripts
osmo-sync <command> --help                    the flags of a command
```

Global flags can go before or after the command name.

| command                         | what it does                                                              | Wi-Fi    |
| ------------------------------- | ------------------------------------------------------------------------- | -------- |
| [`scan`](#scan)                 | finds DJI cameras nearby                                                  | no       |
| [`pair`](#pair)                 | pairs and saves the camera's Wi-Fi SSID and password                      | no       |
| [`list`](#list)                 | lists the files on the SD card and internal storage                       | camera's |
| [`pull`](#pull)                 | downloads what is not on disk yet                                         | camera's |
| [`sync`](#sync)                 | downloads what is new since the last sync, and remembers where it stopped | camera's |
| [`status`](#status)             | the camera's mode, recording, battery and space, over Bluetooth           | no       |
| [`shutter`](#control-shutter-record-photo-mode) | like the camera's button: photo, or start/stop a recording | no |
| [`record`](#control-shutter-record-photo-mode) | starts or stops a recording, over Bluetooth                        | no       |
| [`photo`](#control-shutter-record-photo-mode)  | takes a photo, over Bluetooth                                      | no       |
| [`mode`](#control-shutter-record-photo-mode)   | switches the shooting mode, over Bluetooth                         | no       |
| [`probe`](#probe-and-session)   | diagnostics: Bluetooth only                                               | no       |
| [`session`](#probe-and-session) | diagnostics: the whole path up to playback mode, without downloading      | camera's |
| [`licenses`](#licenses)         | prints the license of osmo-sync and those of the code compiled into it    | no       |

### `scan`

| flag          | default |                  |
| ------------- | ------- | ---------------- |
| `--timeout D` | `8s`    | how long to scan |

Prints name, ID, model and signal strength. Names of other Bluetooth devices are not printed.

### `pair`

| flag          | default |                                 |
| ------------- | ------- | ------------------------------- |
| `--timeout D` | `10s`   | how long to scan for the camera |

The first time, the camera asks for confirmation on its screen. The SSID and password it gives are
stored in the config file (mode `0600`) and are never printed.

### `list`

| flag                   | default |                                                                       |
| ---------------------- | ------- | --------------------------------------------------------------------- |
| `--dump-manifest FILE` |         | save the camera's raw list answer, for debugging                      |
| `--replay FILE`        |         | decode a saved answer instead of asking the camera (no camera needed) |

Prints date, size, duration and path for both storages; with `--json`, videos also carry their
resolution and frame rate.

```bash
osmo-sync list
osmo-sync list --dump-manifest a5p.bin   # save the camera's raw answer
osmo-sync list --replay a5p.bin          # decode it later without a camera
```

### `pull`

Downloads every file that is not on disk yet into `<dest>/YYYY-MM-DD/`.

| flag                   | default                                |                                                          |
| ---------------------- | -------------------------------------- | -------------------------------------------------------- |
| `--dest DIR`           | the UI's setting, else `~/Movies/Osmo` | where to put the files                                   |
| `--since YYYY-MM-DD`   | all                                    | only files taken on or after this date                   |
| `--with-lrf`           | off                                    | also fetch the `.LRF` low-res proxy (720p) of each video |
| `--dry-run`            | off                                    | show what would be downloaded, download nothing          |
| `--dump-manifest FILE` |                                        | save the raw list frames, for debugging                  |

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

```bash
osmo-sync pull --dry-run                         # what would be downloaded
osmo-sync pull --since 2026-12-01                # December only
osmo-sync pull --dest /Volumes/SSD/Osmo --with-lrf
osmo-sync --camera OsmoAction pull               # when several cameras are nearby
```

### `sync`

The whole routine in one go: find the camera, pair if needed, download what is new since the last
sync, restore Wi-Fi.

| flag                 | default                                |                                                                    |
| -------------------- | -------------------------------------- | ------------------------------------------------------------------ |
| `--dest DIR`         | the UI's setting, else `~/Movies/Osmo` | where to put the files                                             |
| `--since YYYY-MM-DD` |                                        | take files from this date instead of those new since the last sync |
| `--all`              | off                                    | take every file on the camera instead                              |
| `--with-lrf`         | off                                    | also fetch the `.LRF` proxies                                      |
| `--dry-run`          | off                                    | show what would be downloaded; download and record nothing         |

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

### `status`

| flag          | default |                                                    |
| ------------- | ------- | -------------------------------------------------- |
| `--timeout D` | `15s`   | how long to look for the camera                    |
| `--watch`     | off     | keep printing the status as it changes, until Ctrl-C |

```text
$ osmo-sync status
mode:      video
state:     idle
battery:   25%
storage:   12658 MB free, 0:21:14 of video left
```

Bluetooth only, no Wi-Fi: osmo-sync connects to the camera as a remote, the way DJI's Bluetooth
remotes do (a protocol of its own, separate from the one `sync` uses). **The first time, the camera asks
you to confirm the remote on its screen**, showing the code osmo-sync prints. `status` changes nothing on the camera. It does not run while
another command is connected to the camera over Wi-Fi.

How many remotes the camera remembers, and whether pairing it with DJI Mimo or a DJI Mic makes it forget
this one, is not known. If that happens, the next `status` asks for confirmation again.

### Control: `shutter`, `record`, `photo`, `mode`

**These commands change the camera's state.** Everything else in osmo-sync only reads.

```text
osmo-sync shutter           what the camera's button does now: a photo in photo mode,
                            else start a recording, or stop the running one
osmo-sync record start      start a recording
osmo-sync record stop       stop it
osmo-sync photo             take a photo (photo mode only)
osmo-sync mode photo        switch the shooting mode
osmo-sync mode --list       the modes osmo-sync can select
```

The UI's **Camera control** screen does the same with the status live: `space` is the shutter and
`m` picks the mode. They work like
`status`: Bluetooth only, as a remote, confirmed on the camera screen the first time. Each
reads the camera's status first and **sends nothing** if the command does not fit: `record start`
while recording, `record stop` while not recording, `photo` outside photo mode or while capturing, a
recording in photo mode, no space left, too hot, asleep (`shutter` makes the same checks for what it
does). Then it waits for the camera to accept the
command and for its status to show the result (`--timeout D` is how long to look for the camera).

**A recording goes on after osmo-sync exits**, also after Ctrl-C or an error: nothing stops it but
`osmo-sync record stop` or the camera itself. osmo-sync says so whenever it leaves a recording running.

Modes: `video`, `photo`, `slow_motion`, `timelapse`, `hyperlapse`, `supernight` (low-light video). Live
streaming and webcam (UVC) are not selectable.

### `probe` and `session`

Diagnostics for when something does not work; attach their `--debug` log to a report.

| command   | flag          | default |                                                          |
| --------- | ------------- | ------- | -------------------------------------------------------- |
| `probe`   | `--listen D`  | `15s`   | how long to listen after connecting                      |
| `probe`   | `--no-ping`   | off     | only listen, send no status request                      |
| `probe`   | `--timeout D` | `10s`   | how long to scan for the camera                          |
| `session` | `--hold D`    | `15s`   | how long to hold playback mode before undoing everything |

### `licenses`

Prints, as plain text, the texts embedded in the binary: [`LICENSE`](LICENSE),
[`THIRD_PARTY_LICENSES`](THIRD_PARTY_LICENSES) and
[`THIRD_PARTY_LICENSES_GO`](THIRD_PARTY_LICENSES_GO). No camera is needed:
`osmo-sync licenses | less`.

### Global flags

| flag                  |                                                                                                                                                                                 |
| --------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `--json`              | print newline-delimited JSON events instead of text, for scripts (schema: [`docs/EVENTS.md`](docs/EVENTS.md))                                                                   |
| `--debug`             | write a log with a hex dump of every BLE/UDP frame: a new file in the log directory (see [Security and data](#security-and-data)); its path is printed at the start and at exit |
| `--log FILE`          | the same, to the given file (outside the rotation)                                                                                                                              |
| `--camera NAME\|ID`   | which camera to use: part of its name, or the ID printed by `scan`                                                                                                              |
| `--home-wifi SSID`    | the network to rejoin afterwards (see [Limitations](#limitations))                                                                                                              |
| `--wifi-timeout D`    | how long to wait for the camera's access point to come up (default `45s`)                                                                                                       |
| `--shared-identifier` | pair with a well-known fixed identifier instead of this install's own. A fallback for when normal pairing fails                                                                 |
| `--keepalive`         | send a BLE keepalive once a second (off by default: the link holds without it)                                                                                                  |
| `--sync-time`         | set the camera clock and time zone to this computer's. This is the only command that changes camera state, so it is off by default                                              |

Durations (`D`) are written like `8s`, `90s` or `2m`.

### Environment

| variable               |                                                                           |
| ---------------------- | ------------------------------------------------------------------------- |
| `OSMO_SYNC_CONFIG_DIR` | use this directory for `config.json` instead of the user config directory |
| `NO_COLOR`             | the terminal UI uses no colours                                           |

### Exit status

| code  | meaning                                                                                                |
| ----- | ------------------------------------------------------------------------------------------------------ |
| `0`   | done                                                                                                   |
| `1`   | failed; the error and a hint are on stderr (with `--json`, also an `error` event with a stable `kind`) |
| `2`   | wrong usage: unknown command or flag                                                                   |
| `130` | interrupted with Ctrl-C; Wi-Fi was restored first                                                      |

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

The CLI and the terminal UI are thin front ends over [`pkg/osmo`](pkg/osmo):

- a `Client` with `Scan`, `Pair`, `Connect`/`Disconnect`, `Battery`, `List`, `Pull`, `Sync` and
  `Probe`, all cancellable through a `context.Context`;
- over Bluetooth only: `Status`/`WatchStatus`, and `OpenControl` for a control link that reports the
  status live and takes `Record`, `Photo` and `SetMode` (also on `Client`, one link per command);
- progress as typed events on a channel (the same ones `--json` prints, see
  [`docs/EVENTS.md`](docs/EVENTS.md));
- errors that match sentinels such as `osmo.ErrWiFiJoin` with `errors.Is`, plus `osmo.ErrorKind` (a
  stable string) and `osmo.Hint` (advice for people);
- Wi-Fi restored on success, error and cancellation;
- `pkg/osmo/osmotest`, a fake camera for tests: set `Options.Transport` to it.

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"

	"github.com/Padomart/osmo-sync/pkg/osmo"
)

func main() {
	// Ctrl-C cancels the context; Wi-Fi is still put back before Sync returns.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	events := make(chan osmo.Event)
	printed := make(chan struct{})
	go func() {
		defer close(printed)
		for e := range events {
			switch e := e.(type) {
			case osmo.ApprovalNeeded:
				fmt.Println("confirm the pairing request on the camera screen")
			case osmo.WiFiConnected:
				fmt.Println("on the camera's Wi-Fi: no internet until it is restored")
			case osmo.FileDone:
				fmt.Printf("[%d/%d] %s\n", e.Index, e.Count, e.Name)
			case osmo.Warning:
				fmt.Println("warning:", e.Message)
			}
		}
	}()

	// The zero Options find the first Osmo Action 5 Pro nearby and use the same config as the CLI.
	c, err := osmo.New(osmo.Options{Events: events})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	sum, err := c.Sync(ctx, osmo.SyncOptions{Dest: "~/Movies/Osmo"}) // new since the last sync
	close(events)
	<-printed
	switch {
	case errors.Is(err, osmo.ErrNoSyncHistory):
		fmt.Println("first sync with this camera: set SyncOptions.All or SyncOptions.Since")
	case err != nil:
		fmt.Printf("%v (%s)\nhint: %s\n", err, osmo.ErrorKind(err), osmo.Hint(err))
	default:
		fmt.Printf("saved %d files, %s\n", sum.Saved, osmo.HumanBytes(sum.SavedBytes))
	}
}
```

To browse first and pick files, call `Connect`, then `List` and `Pull` with `PullOptions.Files`, and
`Disconnect` (deferred) to restore Wi-Fi. Runnable examples against the fake camera are in
[`pkg/osmo/example_test.go`](pkg/osmo/example_test.go) (`go test ./pkg/osmo -run Example`).

To use it in your module: `go get github.com/Padomart/osmo-sync/pkg/osmo`.

## Security and data

- **Read-only.** Every frame goes through an allowlist (`internal/safety`) right before it is sent.
  Delete, format, shoot and settings commands are blocked in code, even if one were built by mistake.
  `status` uses the camera's remote protocol under a profile of its own that allows only the
  connection and the status subscription. Only `shutter`, `record`, `photo` and `mode` use the control profile,
  which adds exactly two frame templates: start or stop a recording, and switch to one of the listed
  modes. Nothing on either list deletes, formats, resets, updates firmware or touches Wi-Fi or network
  settings. `scan`, `pair`, `list`, `pull` and `sync` cannot send remote-protocol frames at all
  (`docs/PROTOCOL.md` §8.1).
  The HTTP client can only send `GET`/`HEAD` to `/v2`. Files on the camera are **never deleted** after
  downloading.
- **Config.** `osmo-sync/config.json` in the user config directory, mode `0600`, directory `0700`:
  - macOS: `~/Library/Application Support/osmo-sync/`
  - Linux: `$XDG_CONFIG_HOME/osmo-sync/` (usually `~/.config/osmo-sync/`)
  - Windows: `%AppData%\osmo-sync\`

  It holds the pairing identifier, the camera's Wi-Fi SSID and password, where the last sync
  ended, and the random identity `status` uses as a remote (a device id and a made-up MAC; masked in
  debug logs). `OSMO_SYNC_CONFIG_DIR`
  overrides the directory. A config from an older version in `~/.config/osmo-sync/` is moved to the new
  location on first run, so the camera keeps recognising this computer.

- **Wi-Fi password.** Never written to the output or the debug log: frames that carry it are masked in
  the hex dumps.
- **Debug logs.** Only with `--debug`, `--log` or the UI's setting. A new file per run,
  `osmo-sync-<time>.log`, in the user cache directory; the newest 20 are kept and older ones deleted:
  - macOS: `~/Library/Caches/osmo-sync/logs/`
  - Linux: `$XDG_CACHE_HOME/osmo-sync/logs/` (usually `~/.cache/osmo-sync/logs/`)
  - Windows: `%LocalAppData%\osmo-sync\logs\`

  `--log FILE` writes to that file instead, which is never rotated. Logs are created with mode `0600`
  (directory `0700`). They contain camera file names and protocol data. Names of other Bluetooth
  devices and of your Wi-Fi networks, including `--home-wifi`, do not appear in them.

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

| symptom                                                   | what to do                                                                                                                                                                                                                                    |
| --------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `not authorized` / camera not found                       | on macOS, give your terminal Bluetooth access (see [macOS](#macos)); on Linux, check that `bluetoothd` is running and the adapter is on. Make sure the camera's wireless connection is on and it is not connected to a phone running DJI Mimo |
| pairing hangs                                             | confirm the request on the camera screen. If that does not help, try `--shared-identifier`                                                                                                                                                    |
| `could not join "OsmoAction"`                             | the camera is still bringing up its access point: increase `--wifi-timeout 90s`                                                                                                                                                               |
| your computer did not return to its network               | pick the network manually, or pass `--home-wifi` next time                                                                                                                                                                                    |
| `automatic Wi-Fi switching is not implemented on this OS` | only macOS, Linux (NetworkManager) and Windows are supported                                                                                                                                                                                  |
| a download did not finish                                 | run `osmo-sync pull` again: it resumes from the `.part` file                                                                                                                                                                                  |
| `the camera did not answer the list request`              | run it again. If it keeps happening, turn the camera off and on                                                                                                                                                                               |

When reporting a problem, run with `--debug` and attach the log: its path is printed when the command
ends (in the UI, on Home and when it quits).

## Development

```bash
go test ./...       # DUML codec, allowlist, pairing, datalink, list parser, download, Wi-Fi backends, UI
go vet ./...
GOOS=linux go build ./... && GOOS=windows go build ./...
make check          # all of the above, plus gofmt and the license check below
```

**Dependencies.** After changing `go.mod`, run `make licenses`: it regenerates
`THIRD_PARTY_LICENSES_GO` from the modules linked into the release builds (test-only modules are
left out). CI fails while the file is out of date.

**Without a camera.** The hidden global flag `--demo` runs the UI or any command against a simulated
Osmo Action 5 Pro: the file list of a real one (49 files, a 9-frame burst), its timing (a few seconds
to connect, about 55 MiB/s), no Bluetooth and no Wi-Fi changes. Config and downloads live in a
temporary folder that is deleted at exit; `--dest` is refused.

```bash
go build -o bin/osmo-sync ./cmd/osmo-sync && ./bin/osmo-sync --demo
./bin/osmo-sync --demo sync
```

**The UI recording.** `make gif` rebuilds `docs/tui.gif` from [`docs/tui.tape`](docs/tui.tape) with
[vhs](https://github.com/charmbracelet/vhs), on the demo camera. `TestDemoTape` replays the tape's
keys and waits against the UI, so a UI change that would break the recording fails the tests.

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

The protocol is based on reverse engineering by Konrad Iturbe ([Osmosis](https://github.com/KonradIT/osmosis), MIT) and Dmytro Antonov ([dji-remote](https://github.com/dimadesu/dji-remote), MIT); the remote protocol used
by `status` on Rhönschrat's [DJI-Remote](https://github.com/rhoenschrat/DJI-Remote) (MIT) and DJI's
[Osmo-GPS-Controller-Demo](https://github.com/dji-sdk/Osmo-GPS-Controller-Demo) (MIT); the license texts are in [`THIRD_PARTY_LICENSES`](THIRD_PARTY_LICENSES).

## License

[MIT](LICENSE) © 2026 Artur Dzhankulanov. Third-party notices are in
[`THIRD_PARTY_LICENSES`](THIRD_PARTY_LICENSES); the licenses of the Go modules compiled into the
binaries are in [`THIRD_PARTY_LICENSES_GO`](THIRD_PARTY_LICENSES_GO), generated by `make licenses`.
The binary carries all three: `osmo-sync licenses` prints them.
