# osmo-sync GUI prototype: Wails v2

Throwaway prototype to compare frameworks. Wails v2.17.2 (latest v2), plain HTML/JS/CSS frontend, no
Node. Talks only to the simulated camera (`osmotest.Demo`) with a temp config dir and a temp download
folder; never real Bluetooth or Wi-Fi. Machine: Apple Silicon Mac, macOS 26 (Darwin 25.6), Go 1.27.4.

Run: `cd apps/gui-wails && go run github.com/wailsapp/wails/v2/cmd/wails@v2.17.2 build -skipbindings -ldflags "-s -w"`,
then open `build/bin/osmo-sync-wails.app`. `OSMO_DEMO_SCALE=0.1` makes the demo camera 10x faster.

## What it does (scope 1 to 6)

1. Header: camera name, battery (Bluetooth read at start), connection pill
   (Idle / Bluetooth / Joining camera Wi-Fi / On camera Wi-Fi / Restoring Wi-Fi / Wi-Fi restored),
   last sync time, destination.
2. Sync tab: "Sync new files", Cancel, stage line, overall bar and current-file bar with speed, log,
   result line ("Done: 13 saved ... Wi-Fi restored."). Cancel verified: ends with "cancelled", Wi-Fi
   restored, last-sync time unchanged.
3. Files tab: `List()` into a table (name, type, size, date, downloaded mark), multi-select,
   "Download selected" (`Pull` with `Files`).
4. Camera control tab: open link (`OpenControl`), mode, state, REC timer, shutter button (REC/Stop/Photo),
   mode picker (`SwitchableModes`), battery and free space. Sync/List/Download close the link first,
   because the control link holds the `Client`.
5. Tray icon with "Open window", "Sync now", "Quit" (fyne.io/systray next to Wails; see Packaging).
6. Dark/light follows the system through `prefers-color-scheme` (CSS variables); the Mac WebView follows
   the system appearance. The Windows option `Theme: SystemDefault` is set.

How it was tested: no screen capture was possible (see Screenshots), so I drove the real app through the
macOS Accessibility API (AppleScript System Events): read the window's text and progress bars, pressed
buttons. Verified end to end that way: startup, battery, full sync with progress (13 files, 214.7 MiB,
Wi-Fi restored, last sync updated), cancel mid-download, file list (49 files, downloaded marks),
select + download, control link open, REC, timer, Stop, close link, and that a sync started while the
control link is open closes it. The tray icon exists (a second menu bar item in the process's AX tree).
Not verified: the tray menu items themselves (the menu is not exposed to Accessibility), dark/light
rendering, Windows and Linux runtime.

## How core events reach the UI, and the glue

- Core to UI: `Options.Events` is a Go channel. One goroutine (`App.pump`, 12 lines) reads it for the
  life of the app and calls `runtime.EventsEmit(ctx, "osmo", {type, data})`; `data` is the event struct,
  so the JS sees exactly the JSON of `docs/EVENTS.md` (the event structs' json tags just work).
  `file_progress` is thinned to 10 per second in Go. JS: `runtime.EventsOn("osmo", fn)` plus a `switch`
  on `type` (about 30 lines).
- UI to core: bound methods. Every exported method of `App` is callable from JS as
  `window.go.main.App.Method()` and returns a Promise; Go `error` becomes a rejected Promise with the
  message string; structs are marshalled with their json tags (`osmo.File`, `CameraStatus`,
  `PullSummary` pass through unchanged). Long calls (Sync, List, Download) just block the Promise; Wails
  runs each call in its own goroutine.
- Two extra custom events: `op` (sync start/end with summary, error, new last-sync time) so the tray's
  "Sync now" and the button drive the UI identically, and `control_closed` (link dropped).
- I did not use the generated `wailsjs` bindings: with no Node there is nothing to bundle, and the
  runtime injects `window.go` and `window.runtime` into a plain page. A real project would use
  `wails generate module` for typed JS/TS stubs.

Size (the Go files are the glue; the demo wiring in `startup` is about 20 lines of it):

| file | lines |
|---|---|
| `app.go` (bound methods, event pump, demo wiring, error text with `osmo.Hint`) | 266 |
| `main.go` (options, startup timing hook) | 55 |
| `tray.go`, `tray_darwin.go`, `tray_other.go`, `tray.png` | 69 |
| **Go total** | **390** |
| `frontend/app.js` | 157 |
| `frontend/index.html` | 78 |
| `frontend/style.css` | 44 |
| **Frontend total** | **279** |

## Numbers (release build, `-ldflags "-s -w"`, darwin/arm64)

- Binary: 12.3 MB (`Contents/MacOS/osmo-sync-wails`); the whole `.app` is 12 MB. Windows/amd64
  cross-build (`-H windowsgui`): 14.6 MB, no WebView2 bundled (uses the system runtime).
- Includes the core's real Bluetooth (CoreBluetooth via tinygo/cbgo, cgo) because `pkg/osmo` links it
  even though the prototype never uses it.
- Startup to visible window: DOM ready 220 to 280 ms after `main()` (three runs: 237, 279, 220 ms,
  measured with a hook in `OnDomReady`; the window is created before that). The Go process start is
  not included, it is a few ms.
- Memory (RSS from `ps -o rss= -p <pid>`). Wails is one app process plus three WebKit XPC helpers
  (`com.apple.WebKit.WebContent`, `.GPU`, `.Networking`); I summed the three that started with the app.
  - Idle (after load and the Bluetooth battery read): app 111 MB + helpers 84 MB = about **195 MB**
    (three runs: 194.8, 195.3, 193.5 MB).
  - During a demo sync: app 112 to 117 MB + helpers 89 to 93 MB = **202 to 210 MB** peak (213 MB of
    demo files written at 55 MiB/s).
  - The helpers are shared system WebKit processes; part of their cost is the OS's, not the app's, but
    they are what Activity Monitor attributes to it.

## Build

- macOS (this machine, Apple Silicon): builds. Needs Xcode command line tools, i.e. cgo (Wails' Cocoa
  and WKWebView layer is cgo; the core's CoreBluetooth backend is cgo too). First build about 25 s,
  rebuilds 2 s. Harmless linker warnings from tinygo's cbgo (deployment target 10.13) are printed.
- Windows from macOS: `GOOS=windows GOARCH=amd64 go build -tags production -ldflags "-s -w -H windowsgui"`
  succeeds, no cgo needed (go-webview2 is pure Go). Built only, not run.
- Linux from macOS: fails, as expected, because Wails on Linux is cgo + GTK3 + WebKit2GTK:
  without cgo: `.../wails/v2@v2.17.2/internal/frontend/desktop/linux/browser.go:12:10: undefined: Frontend`
  (the whole linux frontend is cgo-only); with `CGO_ENABLED=1`:
  `linux_syscall.c:67:13: error: implicit declaration of function 'setresgid'` (the macOS clang cannot
  build runtime/cgo for linux). A Linux build needs a Linux host or container with
  `libgtk-3-dev libwebkit2gtk-4.x-dev` (I did not try Docker). The root module's pure-Go cross builds
  are unaffected.
- The framework's dependencies stay in `apps/gui-wails/go.mod`/`go.sum` (`replace
  github.com/Padomart/osmo-sync => ../..`); the root `go.mod`/`go.sum` are unchanged and `git diff
  --stat origin/main -- . ':!apps'` is empty. No `go.work` committed.
- No Node needed: `wails.json` has no `frontend:install/build`, and the frontend is static files embedded
  with `go:embed all:frontend`. Everything ran through `go run ...wails@v2.17.2`, nothing installed
  globally (a Wails project with a JS framework would need Node).

## Packaging, signing, tray

- `wails build` produces the `.app` bundle on macOS with `build/darwin/Info.plist` and `appicon.png`
  (generated on first build, committed here), and ad-hoc self-signs it ("Self-signing application:
  Done"). Build flags (from `wails build --help`): `-platform` (incl. `darwin/universal`,
  `windows/amd64`), `-nsis` and `-installscope` (NSIS installer, Windows only), `-webview2` (how the
  WebView2 runtime is installed), `-upx`, `-obfuscated` (garble), `-trimpath`, `-debug`/`-devtools`.
  There is **no signing or notarization flag in the CLI**: Developer ID signing, notarization and
  Windows signing are manual steps (`codesign`, `notarytool`, `signtool`) on the built bundle or
  installer. No Linux packaging (deb, AppImage) is built in. I did not run NSIS or any real signing.
- Tray: **Wails v2 has no tray/menu-bar API** (it is a headline feature of v3, alpha). I used
  `fyne.io/systray` v1.12.2 alongside. Findings: on macOS it works, but not through
  `systray.RunWithExternalLoop` as documented: its `nativeStart` creates the NSStatusItem and must run
  on the main thread, while Wails calls `OnStartup` on a goroutine, so the app aborted with
  "NSWindow should only be instantiated on the main thread". The fix is a 12-line cgo file
  (`tray_darwin.go`) that does `dispatch_async(dispatch_get_main_queue(), nativeStart)` and calls
  `systray.Register`. That relies on a C symbol of systray's cgo package, so it is brittle. On
  Windows/Linux the plain `systray.Run` path would be used (`tray_other.go`; compiled for Windows,
  never run). The icon is a template image (black alpha) so macOS tints it for dark/light.
- Closing the window only hides it (`HideWindowOnClose`); "Open window" shows it again; Quit is in the
  tray menu. Dock icon stays (no accessory/agent activation-policy option in v2 options).

## Pain points and gaps

Framework (Wails v2):
- No tray, no way to hop to the main thread from Go (needed the cgo workaround above), no
  accessory/"menu bar only" mode on macOS.
- The window cannot be inspected without a screen: the WebView is mostly opaque to automation. AX
  exposes the DOM as accessible text, which was enough for smoke testing, but there is no built-in test
  or debug harness besides `wails dev` (browser at localhost:34115; not used, no Node needed but I did
  not try it).
- `wails build` prints a lot of Go/cgo warnings from the core's BLE dependency; nothing to do with
  Wails.
- Bindings are untyped without `wails generate module` (I skipped it); event payloads are untyped
  `any` on both sides.
- Dark flash: the default window background is white until the page paints (not set up).
- Dev loop: without Node there is no hot reload; edit the embedded files and rebuild (2 s).

pkg/osmo (what I wished for):
- **Connection / Wi-Fi state as a value, not just events.** The UI derives "idle / joining / on camera
  Wi-Fi / restoring / restored" from `wifi_*` events; a `Client.State()` (or the last such event) would
  let a window opened later, or a reloaded WebView, show the right state. The same for "an operation is
  running and which": `Client` only says `ErrBusy`.
- **Battery without a scan each time.** `Client.Battery` does a Bluetooth find for a single number.
  The header wants a cheap, cached "last known battery and when".
- **Camera identity before connecting**: `Known()` gives the name and ID but I had to take
  `Known()[0]`; there is no "the camera this Client will use" accessor or model name.
- **`Control` and `Client` mutual exclusion is a UX problem.** An open control link blocks Sync/List
  (`ErrBusy`), so a GUI must close and reopen it, losing the live status. Wanted: a way to run a Wi-Fi
  operation while the Bluetooth control link stays up, or an explicit "pause control".
- **No typed `Event` union / no JSON helper.** `Event` is an interface with only `Type()`. I used
  `{type, data}` maps; a `MarshalEvent(Event) []byte` (the form `--json` uses in `cmd/osmo-sync`)
  in the public package would remove that glue and guarantee GUIs match `docs/EVENTS.md`.
- **`osmotest` demo record timer stays at 0**: `CameraStatus.RecordTime` never advances in the demo
  camera, so I count the timer in JS between status pushes (the real camera pushes it).
- **`Listed` does not tell which files are new** (Sync's `chooseNew` is private); the file list cannot
  mark "new since last sync", only "downloaded" (`osmo.Downloaded` is enough for that mark).
- **No progress for List** (it emits `list_page` but no total) and no `Pull` ETA field (`bytes_per_sec`
  is there, ETA is easy to compute).
- No way to cancel a single `Control` command except the context; fine.

## Screenshots

`screencapture` is not permitted on this machine ("could not create image from display": presumably no Screen
Recording permission for the shell this agent runs in), and no computer-use tool was available to me, so
there is no `screenshots/` folder. What the screens look like, as read back from the running app:

- Main (Sync tab, idle): title row "OsmoAction", "battery 87% - last sync 12/5/2026, 5:15:13 AM", the
  demo destination path, a pill "Idle". Tabs Sync | Files | Camera control. "Sync new files" (blue),
  "Cancel" (disabled), "Ready.", two empty progress bars.
- Sync in progress: pill "On camera Wi-Fi", stage "Downloading...", overall bar with "55.2 MiB /
  214.7 MiB", current file "DJI_20261208164403_0133_D.MP4 (1/13) 55.2 MiB / 153.9 MiB at 55.0 MiB/s",
  log lines (found camera, paired, "14 files considered of 49", saved ...). At the end: "Done: 13 saved
  (214.7 MiB), 1 skipped. Wi-Fi restored." in green, pill "Wi-Fi restored", last sync updated.
- Files: 49 rows with checkbox, name, type, size, date, and a check mark for downloaded ones; "Download
  selected" enabled when rows are ticked; "0 saved, 3 already there. Wi-Fi restored." afterwards.
- Camera control: big timer "--:--:--" (red `00:00:04` while recording), "video (4K 60fps) - idle",
  round shutter button (REC / Stop, red while recording), Mode picker, "battery 87% - 98000 MB free".
- Tray: a template-image ring icon in the menu bar with the menu Open window / Sync now / Quit (item
  presence not verified, see above).
- Light and dark: CSS variables switch on `prefers-color-scheme`; not seen rendered.

One mishap to disclose: while trying to click the tray menu by screen coordinates through System Events
I blindly clicked at a point that turned out to be the minimize button of a Terminal window (the
session's own); I restored it right away (`miniaturized` back to false). No other app state was changed.
The app process and its WebKit helpers were all stopped and its temp dirs removed.
