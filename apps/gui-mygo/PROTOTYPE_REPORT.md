# osmo-sync GUI prototype with MyGo

Throwaway prototype to compare desktop GUI frameworks. Branch `proto/mygo`, code only in `apps/gui-mygo/`
(own `go.mod`, `replace github.com/Padomart/osmo-sync => ../..`, no `go.work`). It runs only against the
simulated camera (`osmotest.Demo` + `SeedDemo`, temp config dir, temp download dir; no Bluetooth, no Wi-Fi
changes). Front end talks to `pkg/osmo` and `pkg/osmo/osmotest` only.

Run: `cd apps/gui-mygo && go run .` (or the packaged app, see Build). Test hooks (env): `OSMO_GUI_SCALE=2`
slows the demo camera, `OSMO_GUI_THEME=light|dark` pins the theme (default: follows the system),
`OSMO_GUI_SCRIPT=wait=5,sync,tab=1,...` + `OSMO_GUI_SHOTS=dir` drive the window and write screenshots
(used to produce `screenshots/`; no synthetic mouse events were needed).

## What MyGo is

- `github.com/egoist/mygo`: "Desktop apps in Go, with native UI or a web frontend", MIT. Created
  2026-09-26 (about 11 weeks old), 8,010 stars, 550 forks, 390 open issues (GitHub API, today); last
  commit 2026-12-09, same day as `v1.0.0-beta.10` (the 10th beta in two days; betas 8, 9 and 10 were
  released within about 16 hours). Very fast moving, pre-1.0.
- Version used: **v1.0.0-beta.10**. Note `go list -m -versions` lists v0.1.0 ... v0.11.1 and
  v1.0.0-beta.1 ... beta.10; `@latest` resolves to **v0.11.1** (a beta never wins over a release), but the
  1.0 line is the newest and its model differs (views run once and bind to signals; the migration guide
  says pre-1.0 views ran every frame). I used beta.10. Requires Go 1.27.3+ (installed here: 1.27.4).
- Two UI modes per window: (a) a web page in the system webview (WKWebView / WebKitGTK / WebView2) with a
  generated TypeScript client for `mygo.Bind`-ed Go services, or (b) **native UI**: Go-only package `ui`,
  drawn by MyGo on the GPU (Metal on macOS), no webview, no JS. I chose (b): no frontend toolchain, and it
  matches "keep any frontend minimal". Pure Go, no cgo of its own (purego on macOS/Linux, syscall on
  Windows).
- Docs are extensive (`docs/` in the module: ~100 widget pages, architecture guide, distribution guide,
  AGENTS.md) and accurate for everything I used; examples (`menubar-native`, `counter-native`, `gallery`)
  were enough to write the tray code almost verbatim.

## How pkg/osmo events reach the UI

Native UI state is `ui.Signal[T]` values read by bindings in a view that runs once. Signals belong to the
main thread, so:

1. `osmo.New(Options{Events: ch, Transport: demoCamera, ConfigDir: tmp})`; a goroutine `pump` does
   `for e := range ch { win.Update(func(){ g.handle(e) }) }`. `Window.Update` runs the closure on the main
   thread, batches the signal writes, and wakes the next frame. This is the whole "binding layer".
2. `handle` is one type switch over the osmo event types that `Set`s signals (phase text, Wi-Fi state,
   overall/current progress, file list, status, battery, last sync).
3. Operations (`Sync`, `List`, `Pull`, `OpenControl`, `Shutter`, `SetMode`) run in goroutines started from
   click handlers; results come back through `win.Update` too.
4. Elements bind directly to signals/functions: `ui.ProgressBar(g.overall)`, `ui.Text(g.phase)`,
   `.Disabled(g.busy)`, `ui.Table(g.files, key, cols, cell).SelectMany(set)`, `ui.Show(g.busy, ...)`.
   No serialization, no generated bindings, no channels beyond the one the core already has.

(With the webview mode the equivalent would be `mygo.NewEvent[T]` plus a generated TS client; not tried.)

Size of the code (Go, gofmt-clean): `gui.go` 534 (state, event handling, operations,
control link, tray, drawn tray icon), `view.go` 205 (all four screens + header), `main.go` 79 (demo wiring,
window, quit), `script.go` 60 (screenshot/test hook only) = **878 lines of Go, 0 lines of frontend
code** (no HTML/JS/CSS/TS). Of that, about 70 lines are the event-to-signal glue (`pump` + `handle` +
`setStatus`), about 60 the control-link/command code, about 70 the tray (including generating the icon in
code); the rest is state and layout. Plus `mygo.json` (6 lines).

## Features (scope 1-6)

1. Main window header: camera name, battery meter and percent, connection badge (Bluetooth connected / Wi-Fi
   session / Connecting / Disconnected), Wi-Fi state line, last sync, storage free.
2. Sync tab: "Sync new files", Cancel, spinner, phase text, overall + current-file progress bars with bytes
   and speed, result line, Wi-Fi line ends at "Wi-Fi restored" (or the error from `WiFiRestored`).
3. Files tab: Load file list (`List`), table (name, type, size, date, saved check from `osmo.Downloaded`),
   multi-select, "Download selected (n)" (`Pull` with `Files`), Cancel, progress bar while it runs.
4. Camera control tab: live mode / params / state, free space, REC timer, shutter button that follows
   `ShutterAction`, mode `Select` fed by `osmo.SwitchableModes()`, Reconnect.
5. Tray icon (macOS menu bar) with menu: Sync now, Open window, Quit. Closing the window hides it; the app
   lives in the tray.
6. Theme: the window follows the system light/dark by default (no code); only the env override pins it.

Verified end to end on the demo camera: sync (13 files, 214.7 MiB, Wi-Fi restored), list + select +
download, record start/stop, mode switch, tray menu appears under the icon. Not verified: clicking the tray
items by hand (menu is native NSMenu; handlers are one-liners), real mouse/keyboard interaction with the
window (I drove it through the scripted hook; synthetic clicks were unreliable because a non-bundled binary
is not activated, see below).

## Numbers (Apple Silicon, macOS, release build)

- **Binary**: `go build -trimpath -tags mygo_noinspector -ldflags "-s -w -X github.com/egoist/mygo.production=1"`
  gives **14.1 MB** (includes the whole osmo-sync core, the fake camera and CoreBluetooth glue). `mygo build`
  `.app`: 13 MB on disk, `.dmg` 4.3 MB (compressed). Linux binary 14.8 MB, Windows exe 15.4 MB (+ `.deb` and
  `.rpm` 6.1 MB each).
- **Memory (RSS, `ps -o rss= -p <pid>`)**: idle about **113 MB**; during a demo sync (about 6 s of
  downloading, scale 1) peak **116 MB**; one earlier unbundled run peaked at 153 MB. It is a **single
  process**: no helper or webview processes (`pgrep -P` = 0), which is the point of native UI. Most of the
  RSS is the Go runtime, GPU/Metal surfaces and the core, not widgets.
- **Startup**: the OS window exists about **0.15 s** after process start (first poll of the window list; 0.5
  to 0.8 s in runs that include script/launch overhead). I did not measure first painted frame separately.
  In practice the window is up immediately.
- Idle CPU 0.0 % (process is also App-Nap'd when not visible).

## Build and cross-compile

- macOS native: builds. **cgo is needed only because of osmo-sync's own CoreBluetooth backend** (tinygo
  `cbgo`), not because of MyGo. `mygo build` forces `CGO_ENABLED=0` unless the variable is set, so out of the
  box it fails with `github.com/tinygo-org/cbgo ... undefined: CentralManager`. Fix: `CGO_ENABLED=1 go run
  github.com/egoist/mygo/cmd/mygo@v1.0.0-beta.10 build` (works, 5.5 s including the dmg).
- Linux and Windows, from this Mac, no cross toolchain: `GOOS=linux CGO_ENABLED=0 go build` and
  `GOOS=windows CGO_ENABLED=0 go build` both **succeed** (core's Linux/Windows Bluetooth backends are
  pure Go). `mygo build -platform linux/amd64,windows/amd64` also works in 8 s and produced the Linux
  `.deb`, `.rpm`, tarball with `install.sh`, `PKGBUILD`, `.desktop`, and the Windows exe; it skipped only the
  Windows installer because NSIS (`makensis`) is not installed. Not run on Linux/Windows (no GPU/OS to try
  it on), so those builds are compile-only.
- No frontend toolchain, no Bun/Node, nothing global installed; the CLI ran via `go run ...@v1.0.0-beta.10`.
- The root `go.mod`/`go.sum` are untouched (`git diff origin/main -- . ':!apps'` is empty). Dependencies of
  the app module: mygo plus the core's own (tinygo bluetooth etc.), purego, go-text/typesetting.

## Packaging, signing, tray out of the box

- `mygo build`: `.app` + `.dmg` (macOS), Windows exe + NSIS installer, Linux binary + `.deb` + `.rpm` +
  tarball with install script + Arch `PKGBUILD`, all from one `mygo.json`. The macOS app is **ad-hoc signed
  automatically**; Developer ID signing, notarization and stapling, entitlements, Info.plist keys
  (`macos.infoPlist`), provisioning profiles, Mac App Store, Windows code signing, installer hooks, and signed
  delta auto-updates are documented in `docs/distribution.md`. Not exercised here (no certificates). A real
  build still needs `NSBluetoothAlwaysUsageDescription` in `macos.infoPlist` and an app icon
  (`resources/icon.png`, 1024x1024; I skipped it, the build does not require it).
- Tray: first-class API (`mygo.NewTray`, `TrayOptions{Icon, IconIsTemplate, Menu, ToolTip}`, `Bounds`,
  `OnClick`, `OnRightClick`, `PopUpMenu`; StatusNotifierItem on Linux, notification area on Windows). Works
  as documented on macOS (template icon tinted by the menu bar, NSMenu). Menu bar apps also supported:
  `SetActivationPolicy(Accessory)` / `LSUIElement`; I kept a Dock icon.

## What was painful

- **Beta churn and version ambiguity** (above). Names/semantics changed between 0.x and 1.0; docs are for
  beta.10 only.
- **A bare (unbundled) binary is not a foreground app on macOS**: it is not activated, the window stays
  inactive/occluded, App Nap throttles it (`SN` state), and **frames stop being presented**, so a screenshot
  or the real window shows stale content while state keeps changing. Launched as the `.app`'s executable it
  behaves normally. `open` of the generated `.app` from the agent shell did nothing (sandbox/LaunchServices
  here), so I ran `Osmo Sync.app/Contents/MacOS/Osmo Sync` directly. Cost me a while. The framework's own
  `Window.CapturePage()` renders offscreen and works regardless; I used it for most screenshots (it paints
  the accent color grey-ish compared with the real active window; real window shots show the blue accent).
- Native UI is **drawn by MyGo, not AppKit**: looks clean and follows light/dark, but it is not a native
  macOS look (no native table, select, scrollbars); IME/a11y are claimed but I did not test them. Text
  `NoWrap` and table cell sizing needed a few style tweaks; a `Table` scrolled itself to the middle after a
  selection change in one screenshot.
- Concurrency model is simple but strict: signals only on the main thread; forget `win.Update` and you
  panic or race. The `ui.Current()` context is only valid in the view and handlers.
- The osmo core has `Control` (Bluetooth) and Wi-Fi sessions that exclude each other; the GUI has to close
  and reopen the control link around every Sync/List/Pull (see below). That is a core issue, not MyGo's.
- Timing trap in my own script hook: pressing "download" the instant a previous operation's state is cleared
  is ignored by the `busy` guard (correct behaviour; only my screenshots needed longer waits).

## What is missing in the framework

- No built-in "reopen the window on Dock click" example for hide-on-close (I hide on close; "Open window"
  is only in the tray menu).
- Native tables/select are MyGo widgets with their own behaviour (no native selection or type-ahead as
  AppKit). Fine for a utility, not for a Mac-purist app.
- Unbundled/dev run has the activation problem above; `mygo dev` would normally handle that (it builds a
  dev `.app`) but I did not use it (it needs `go tool mygo` in the module or a CLI run, and I wanted plain
  `go run` for the comparison).
- Tray icon placement is up to macOS: with a crowded menu bar the icon can be hidden; MyGo does not warn.

## What is missing in pkg/osmo (concrete)

1. **A way to hold both a control link and a media session, or at least a state event.** `OpenControl`
   (Bluetooth) and `Connect`/`List`/`Pull`/`Sync` (Wi-Fi) are mutually exclusive, and a running operation
   makes everything else return `ErrBusy`. A GUI that shows live status must close the `Control` before every
   Wi-Fi operation and reopen it after (about 1.2 s on the demo, longer on the real camera).
   Wished for: `Client.State()` / a `StateChanged{Idle, Remote,
   Wi-Fi}` event, or `Sync`/`Pull` that transparently suspend and resume an open `Control`.
2. **Events carry no operation identity.** `ApprovalNeeded`, `ScanStarted`, `PairingStarted`,
   `RemoteConnecting` come both from the control link and from sync; the UI cannot tell whose they are and
   has to guess from its own `busy` flag (otherwise a stale "Confirm on the camera" shows as the sync phase).
   Wished for: an `Op string` or `Source` field on events, or the op name in `Options.Events` wrapper.
3. **`PullPlanned` has no byte total or file list**, only counts, and `Considered` (14) does not equal the
   `Count` of the later `FileStarted` (13, proxies/series). The overall bar cannot be drawn before the first
   file starts (`AllTotal` appears in `FileProgress`). Wished for: `PullPlanned.TotalBytes` and
   `Files []File`.
4. **No cached device state without a link.** Battery, last storage and last status are known only while
   connected (`Known()` gives name and `SyncHistory`). A window opened with the camera off shows 0 %.
   Wished for: persist last `CameraStatus`/`Battery`/`StorageFree` per camera in `KnownCamera`.
5. **osmotest does not advance `CameraStatus.RecordTime`** while recording (it stays 0), so a REC timer
   needs a local clock in the GUI (I take the max of both).
6. **Browse-then-download costs two Wi-Fi joins** unless the front end calls `Connect`, keeps the camera
   network up (no internet) and `Disconnect`s itself. A small `Session` handle with an idle timeout, or
   `Pull` accepting an already listed set without reconnecting, would make the Files tab nicer. (I chose
   two joins: simpler and keeps the user online between steps.)
7. `Downloaded`/`LocalPath` are per-file `os.Stat`s; a `Plan(files, dest)` returning
   done/not-done in one call would avoid doing this on the UI thread for large lists (fine for 49 files).
8. `ShutterAction` and `Control.Shutter` are handy; a `Control.Updates() <-chan CameraStatus` would avoid
   routing control status through the shared `Options.Events` stream and the main sync handler.

## Screenshots (`apps/gui-mygo/screenshots/`)

Most are the content-only offscreen render (`CapturePage`, no title bar); `window-sync-progress-light.png`
and `tray-menu.png` are real `screencapture` shots (window by id; tray menu cropped to avoid other content).

- main: `main-dark.png`, `main-light.png` (Sync tab idle)
- sync: `sync-wifi-dark.png` (on camera Wi-Fi), `sync-progress-dark.png`, `sync-progress-light.png`,
  `sync-done-dark.png`, `sync-done-light.png` (Wi-Fi restored, summary), `window-sync-progress-light.png`
  (real window, title bar, blue accent)
- files: `files-dark.png`, `files-light.png` (selection), `files-downloading-light.png` (progress bar while
  joining/downloading), `files-after-light.png` (checks in the Saved column)
- control: `control-idle-dark.png`, `control-idle-light.png`, `control-rec-dark.png`, `control-rec-light.png`
- tray: `tray-menu.png` (menu bar icon + Sync now / Open window / Quit)

Light and dark were produced by pinning the theme in the view (`OSMO_GUI_THEME`); the default path follows
the system (documented and used by default, but I did not flip the macOS appearance because the machine is
shared). Every process I started was closed.
