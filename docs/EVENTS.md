# osmo-sync JSON events

With `--json`, osmo-sync prints one JSON object per line on stdout instead of text. Each object is one
event from package `pkg/osmo` (the Go type is named in brackets). Diagnostics such as the debug log path
still go to stderr.

Every object has:

| field | type | |
|---|---|---|
| `type` | string | the event type, below |
| `time` | string | when it was printed, RFC 3339 with nanoseconds |
| `op_id` | int | the operation the event belongs to, as `state.op.id`; omitted when there is none: an `error` of kind `busy` or `in_use` (the operation never started; other refusals, such as `camera_busy`, carry it), `state_changed`, the end of a media session held open by a program (`Disconnect` outside an operation), lines of the command itself |
| `op_kind` | string | its kind, as `state.op.kind`: e.g. `sync`, or `control` for the control link: its statuses, commands, and its reopening after an operation |

All other fields belong to the event. Conventions:

- Durations are integers in nanoseconds; their names end in `_ns`.
- Sizes are integers in bytes.
- Times are RFC 3339 strings in the computer's zone. The camera writes times in its own clock.
- Fields marked "omitted" are left out when empty or zero.
- The camera's Wi-Fi password never appears in any event.

Consumers should ignore unknown types and fields: new ones may be added. **String enums are open**
(`link`, `wifi`, `control`, `op.kind`, `op.phase`, error `kind`, camera `mode` and `state`, …):
consumers must tolerate values they do not know; new ones (a thumbnail operation, live view, …) will
come.

### Changes in 0.4.2

- **A `list`, `pull` or `sync` asking to end a live view while the camera records** fails with
  `camera_busy` and leaves the live view running; it used to end the live view first.
- **A command right after a live view starts** (`live_record`, `live_photo`, `live_mode`, `live_shutter`)
  waits up to 2 s for the camera's first status over the datalink instead of failing at once with
  `no_status`.
- **New `live_view_state` values `saving` and `switching`** (also in the state's `live_view`): the
  picture paused for a photo being saved (or a video finished) or for a mode change, from the app or
  the camera's buttons. `stalled` now means only a pause with no known cause.
- **`camera_status` during a live view keeps `mode_name` and `mode_params`** of the last Bluetooth
  status while the mode stays the same; they used to be empty for the whole live view.

### Changes in 0.4.1

- **`camera_status` during a live view now has the battery** (`battery_percent`, 0 until its first
  push, within a second) and the new `storage_total_mb`, omitted when not known.

### Changes with live view

- **New operation `live_view`** (`state.op.kind`), for as long as a live view runs (`StartLiveView`;
  the `live` command). Meanwhile `list`, `pull`, `sync`, `connect` and the Bluetooth operations fail with
  the new error kind `live_view_active` (nothing sent, no `error` event: like `busy`, the operation never
  started), unless a media operation asks to end the live view first.
- **New state field `live_view`** and the link value `live_view` (Wi-Fi and the datalink outside
  playback mode).
- **New events:** `live_view_started`, `live_view_state`, `live_view_ended`. `camera_status` also comes
  during a live view (from the datalink, about once a second while something changes).
- **Frames are never events**: they have no JSON form. The `live` command writes the video to stdout
  and its events (with `--json`, these JSON lines) to **stderr**.

### Changes with client state

- **`op_id` and `op_kind` on every event**, so that events of the control link and of a media
  operation (both can raise `approval_needed`, `scan_started`, `remote_connecting`, …) are told apart.
- **New event `state_changed`**, with the whole client State (below) after every change of the link,
  Wi-Fi, control link, operation or its phase, camera or camera status. It comes right after the event
  that caused the change. Download progress alone does not send it. With `--json` it is printed like any
  event, so **the result event is no longer necessarily the last line**: look for it by type
  (`listed`, `pull_done`, `result`), not by position.
- **A control link is suspended, not refused.** Any operation (`scan`, `pair`, `battery`, `probe` and
  the media operations alike: the camera has one Bluetooth remote slot, and these operations use its
  Bluetooth) while a control link is open suspends it and reopens it afterwards
  (`state_changed` with `control`: `suspended`, `opening`, `live`); it used to fail with `busy`. A
  media session held open (`Connect`) keeps it suspended until `Disconnect`. Commands while suspended
  fail with the new kind `control_suspended` and send nothing.
- **`busy`** now means only another operation of the same process; another osmo-sync process is
  `in_use`, as before.
- **A media operation is refused while the camera records** (its last status, live or seen in the last
  minute, by this or another osmo-sync, says so): kind `camera_busy`, nothing joins. With no recent
  status it goes ahead as before.
- `error.op` may be `control` (opening or reopening a control link) and `disconnect` (an idle session
  ended by `IdleDisconnect`).
- **`pull_planned` comes after the skips** and counts what will be downloaded: new `to_download`
  (equal to every `file_started.count`) and `total_bytes`. `file_skipped` events for files already
  there now come before it. `considered` keeps its meaning (candidates after the date filter), so it
  can be larger than `to_download`.

### Changes with Camera control

What a consumer written against the earlier events must know:

- **Renamed:** the result `session` prints every 5 s had `"command":"status"`; it is now
  `"command":"session"`. `"command":"status"` is the result of the new `status` command (a
  CameraStatus).
- **`camera_status` comes many times.** `status` prints it once; `status --watch`, `shutter`, `record`,
  `photo` and `mode` print it at the start and again on every change of the camera's status while their
  Bluetooth link is open. Take the last one as the current state; the command's `result` holds the state
  after the command.
- **`shutter`'s result names what it did**: `action` is `take_photo`, `start_recording` or
  `stop_recording`, next to `status`. Its `control_acked` and `control_done` carry the underlying
  command (`photo`, `record_start` or `record_stop`).
- **New events:** `remote_connecting`, `remote_connected`, `camera_status`, `remote_disconnected`,
  `control_acked`, `control_done`. `pairing_approval_needed` gains `code` (omitted when pairing over
  DUML).
- **New error kinds:** `in_use` (another osmo-sync is using the camera) and the remote and control kinds
  from `no_remote_reply` to `camera_asleep` (below).

## Objects used inside events

**Camera**

| field | type | |
|---|---|---|
| `name` | string | advertised Bluetooth name, e.g. `OsmoAction` |
| `id` | string | OS address: a per-host UUID on macOS, the MAC elsewhere |
| `rssi` | int | signal strength, dBm |
| `model_id` | int | model id from the advertisement (`21` = Osmo Action 5 Pro), 0 if unknown |
| `model` | string | model name, e.g. `OsmoAction5Pro` |

**File**

| field | type | |
|---|---|---|
| `name` | string | file name |
| `path` | string | path on the camera, e.g. `DCIM/DJI_001/DJI_20261204144000_0118_D.MP4` |
| `ext` | string | upper-case extension |
| `kind` | string | `photo`, `video`, `panorama` or `unknown` |
| `storage` | string | `sd`, `internal` or `unknown` |
| `size` | int | bytes; 0 when the list does not give it (files over 4 GiB) |
| `size_hint` | int | omitted; a candidate size for files over 4 GiB |
| `duration_ns` | int | omitted; video length |
| `taken` | string | omitted; capture time (from the name, else the file time) |
| `modified` | string | omitted; file time from the camera's list |
| `proxy_ext` | string | omitted; extension of a proxy the list names |
| `resolution` | string | omitted; video resolution, e.g. `2688x1512` |
| `fps` | int | omitted; video frame rate, whole (119.88 is `120`) |
| `series` | string | omitted; base name shared by a burst, interval series or looping recording |
| `series_index` | int | omitted; position in the series, from 1 |

**Battery**: `percent` (int), `millivolts` (int), `milliamps` (int, negative while discharging).

**CameraStatus** (read over Bluetooth, `status`)

| field | type | |
|---|---|---|
| `mode` | string | `slow_motion`, `video`, `timelapse`, `photo`, `hyperlapse`, `live`, `uvc`, `supernight`, `tracking`, or `mode_0x..` for an unknown code |
| `mode_code` | int | the camera's mode code |
| `mode_name` | string | omitted; the mode as the camera shows it, e.g. `VIDEO` |
| `mode_params` | string | omitted; e.g. `4K 60fps`. During a live view (whose datalink lacks both), `mode_name` and `mode_params` are those of the last Bluetooth status the same process got (at most 5 minutes before the live view started) while the mode stays, omitted after a mode change |
| `state` | string | `screen_off`, `idle`, `playback`, `capturing`, `pre_recording`, or `state_0x..` |
| `recording` | bool | capturing or pre-recording outside photo mode |
| `record_time_ns` | int | length of the current recording |
| `battery_percent` | int | 0 while not known yet (a live view's first second) |
| `storage_free_mb` | int | free space, MB |
| `storage_total_mb` | int | capacity of that storage, MB; omitted if not known (known during a live view) |
| `photos_left` | int | photos left; reported in photo mode only (0 in the others) |
| `time_left_ns` | int | recording time left; reported outside photo mode only (0 in photo mode) |
| `asleep` | bool | |
| `overheat` | int | `0` normal, `1` warm, `2` too hot to record, `3` shutting down |

**State** (`state_changed`; `Client.State()` in Go)

| field | type | |
|---|---|---|
| `version` | int | grows with every `state_changed`; of two snapshots the higher is newer |
| `camera` | object | omitted if no camera is known: `id`, `name`, `model` (omitted), `paired` (bool: for syncing), `remote_approved` (bool: as a remote, for control), `last_sync` (omitted) |
| `link` | string | `none`, `ble_control` (the Bluetooth remote link), `media_session` (Wi-Fi and the datalink), `live_view` (Wi-Fi and the datalink outside playback mode) |
| `wifi` | string | `usual`, `joining` (leaving it for the camera's), `camera` (no internet), `restoring`, `unknown` (restoring failed) |
| `control` | string | the control link: `closed`, `opening`, `live`, `suspended` |
| `op` | object | omitted when idle: the running operation, else the open control link. `id` (also in every event's `op`, see below), `kind` (`scan`, `pair`, `connect`, `list`, `pull`, `sync`, `status`, `control`, `probe`, `battery`, `disconnect`, `live_view`), `phase` (`starting`, `finding`, `pairing`, `joining_wifi`, `opening_datalink`, `connected`, `listing`, `downloading`, `restoring_wifi`, `suspending_control`, `resuming_control`, `connecting_remote`, `live`, `command`), `started`, `progress` (omitted: `list_page`, `files_done`, `files_total`, `bytes_done`, `bytes_total`, `file`, `file_done`, `file_size`, `bytes_per_sec`), `approval` (omitted: `code`, `until`: the camera waits for confirmation on its screen) |
| `status` | object | omitted if never seen: the camera's last known CameraStatus, plus `seen` (time) and `live` (bool: from an open control link right now). When not live it may come from an earlier run or another osmo-sync (kept per camera in the config directory); its age is the time since `seen`. A status another process saw changes `Client.State()` without a `state_changed` |
| `live_view` | string | `off`, `starting` (waking the camera, joining its Wi-Fi), `waiting_keyframe` (the datalink is up, no picture yet), `live`, `saving` (no frame for a second while the camera takes or saves a photo, or finishes a video), `switching` (no frame for a second after a mode change), `stalled` (no frame for a second, for no known reason), `ending` (closing the datalink, restoring Wi-Fi) |

**PullSummary**: `saved` (int), `saved_bytes` (int), `skipped` (int, already downloaded), `no_proxy`
(int, videos without a proxy), `failed` (array of file names, omitted).

## Events

### Finding and pairing

| type | fields | when |
|---|---|---|
| `scan_started` [ScanStarted] | `timeout_ns`, `find` (bool: looking for the one camera to use) | a Bluetooth scan begins |
| `camera_found` [CameraFound] | `camera`, `selected` (bool: the camera that will be used), `identified` (bool: matched by model or name, not just the only one) | a camera is seen |
| `pairing_started` [PairingStarted] | `identity` (`own identifier` or `shared identifier`), `explicit` (bool: `pair` command) | Bluetooth pairing and wake-up begin |
| `pairing_approval_needed` [ApprovalNeeded] | `timeout_ns`, `code` (omitted; the number the camera shows, when connecting as a remote) | the user must confirm on the camera screen |
| `paired` [Paired] | `camera`, `state` (`already_paired`, `approved`), `ssid` (omitted) | pairing concluded |
| `battery` [BatteryRead] | `battery` | the battery was read |

### Camera status (Bluetooth remote)

| type | fields | when |
|---|---|---|
| `remote_connecting` [RemoteConnecting] | `camera`, `pair` (bool: first time; the camera asks for confirmation, `pairing_approval_needed` follows) | connecting to the camera as a Bluetooth remote |
| `remote_connected` [RemoteConnected] | `camera` | the camera accepted the remote |
| `camera_status` [StatusReport] | `status` (CameraStatus) | the status was read; with `status --watch`, at the start and on every change |
| `remote_disconnected` [RemoteDisconnected] | | the remote link is closed |
| `control_acked` [ControlAcked] | `command` (`record_start`, `record_stop`, `photo`, `mode`), `mode` (omitted; for `mode`) | the camera accepted a control command |
| `control_done` [ControlDone] | `command`, `mode` (omitted), `confirmed` (bool: the status shows it took effect), `status` (CameraStatus) | the command is over; for a photo, `confirmed` may be false, followed by a `warning` |

`shutter`, `record`, `photo` and `mode` (and the UI's Camera control screen) report the camera's status as
`camera_status` while their control link is open: the status they start from, before anything is sent,
then every change. A recording started with `record start` goes on after osmo-sync exits.

### Connection

| type | fields | when |
|---|---|---|
| `wifi_connecting` [WiFiConnecting] | `ssid`, `interface` | joining the camera's access point |
| `wifi_connected` [WiFiConnected] | `ssid`, `address` | on the camera's network: **no internet from here until `wifi_restored`** |
| `datalink_opening` [DatalinkOpening] | | opening the camera's UDP datalink |
| `connected` [Connected] | `camera`, `playback` (bool: the camera confirmed playback mode) | ready to list and download |
| `wifi_restoring` [WiFiRestoring] | | leaving the camera's network |
| `wifi_restored` [WiFiRestored] | `error` (omitted on success) | Wi-Fi is back, or why not |
| `disconnected` [Disconnected] | | the session is closed |

### Live view

| type | fields | when |
|---|---|---|
| `live_view_started` [LiveViewStarted] | `camera`, `ssid`, `interface`, `no_internet` (bool, always true), `idle_timeout_ns`, `max_duration_ns` | the live view's datalink is up; frames follow. **No internet from here until `wifi_restored`** |
| `live_view_state` [LiveViewState] | `state` (`waiting_keyframe`, `live`, `saving`, `switching`, `stalled`) | the picture started, stopped or came back |
| `live_view_ended` [LiveViewEnded] | `reason`, `error` (omitted), `duration_ns`, `frames` (delivered), `dropped` (received, not delivered: before a keyframe, or the reader was slow), `lost` (never arrived whole), `recording` (bool: the camera was recording; the recording goes on) | the live view is over; Wi-Fi was restored before it (`wifi_restoring`, `wifi_restored`) |

`reason` is one of `user` (stopped), `idle` (nobody watched for `idle_timeout_ns`), `max_duration`,
`canceled` (the program is quitting), `camera_lost` (no picture for 3 s; 10 s while a photo is being saved
or after a mode change), `wifi_lost` (the datalink failed: this computer left the camera's network),
`media_operation` (a `list`, `pull` or `sync` asked to end it), `error`. The sequence is
`wifi_connecting` … `datalink_opening`, `live_view_started`, then `live_view_state` and `camera_status`
while it runs, then `wifi_restoring`, `wifi_restored`, `live_view_ended`.

During a live view, record, photo, mode and shutter go over the camera's Wi-Fi datalink instead of
Bluetooth: their `control_acked`, `control_done` and `error` events carry `op_kind` `live_view`, and the
same checks apply (nothing is sent when the status says the command does not fit). A photo pauses the
preview while the camera saves it (`live_view_state` `saving`, then `live`); a mode change pauses it
for about half a second (`switching`, then `live`), whether the command or the camera's own buttons made
it. `stalled` means the picture stopped for no known reason. Only the modes `video`, `photo`, `slow_motion`, `timelapse`, `hyperlapse` and
`supernight` can be selected then.

### Listing

| type | fields | when |
|---|---|---|
| `list_started` [ListStarted] | | reading the media list begins |
| `list_page` [ListPage] | `page` (from 1), `label` | a page of the list is requested |
| `series_expanding` [SeriesExpanding] | `count` | series are being expanded into their files |
| `listed` [Listed] | `files` (array of File), `storage_total`, `storage_free` (bytes of the active storage, 0 if unknown) | the list is complete; this is the result of `list` |

### Downloading

| type | fields | when |
|---|---|---|
| `sync_since` [SyncSince] | `camera`, `since` (omitted: every file), `by_number` (bool, omitted if false), `last_sync`, `through` (omitted when there is no history) | `sync` knows where to start: files taken from `since` on, in the camera's clock, and with `by_number` also those numbered after the last sync (catches a camera clock that went backwards; a `warning` says so when it happens). `last_sync` is when the previous successful sync ended (this computer's clock); `through` is the capture time of the newest file at that sync |
| `pull_planned` [PullPlanned] | `on_camera`, `considered` (after the date filter, proxies added), `to_download` (what will be fetched: `considered` less the `file_skipped` ones, which come before this event; equals `file_started.count`), `total_bytes` (their size, where known), `dest` | the files to download are known |
| `file_started` [FileStarted] | `index`, `count`, `name`, `dest`, `size` | a download begins (`index` counts from 1) |
| `file_progress` [FileProgress] | `index`, `count`, `name`, `done`, `size`, `bytes_per_sec`, `all_done`, `all_total` | at most every 200 ms per file |
| `file_done` [FileDone] | `index`, `count`, `name`, `dest`, `bytes`, `elapsed_ns` | a file is saved |
| `file_skipped` [FileSkipped] | `name`, `dest`, `reason`: `same_size` (already downloaded), `unknown_size` (a local copy exists, the camera gives no size), `no_proxy` (no `.LRF` on the camera) | a file is not downloaded |
| `file_failed` [FileFailed] | `index`, `count`, `name`, `error` | a download stalled; `<dest>.part` is kept and resumes on the next pull |
| `pull_done` [PullDone] | `summary` (PullSummary) | the pull is over; this is the result of `pull` and `sync` |

### Diagnostics and messages

| type | fields | when |
|---|---|---|
| `probe_listening` [ProbeListening] | `duration_ns` | `probe` starts listening |
| `probe_frame` [ProbeFrame] | `at_ns` (since the link came up), `char` (`fff4`/`fff5`), `desc`, `note` (omitted) | `probe` received a frame |
| `note` [Note] | `message` | a detail line, as printed in text mode |
| `warning` [Warning] | `message` | something went wrong but the operation goes on |
| `error` [Failure] | `op`, `error`, `kind`, `hint` (omitted) | an operation failed; see below |
| `state_changed` [StateChanged] | `state` (a State, above) | the client's state changed, right after the event that changed it; see "Changes with client state" |

### Command results

`list` ends with `listed` and `pull`/`sync` with `pull_done`. The other commands end with a `result` object
that is not a core event:

```json
{"type":"result","time":"…","command":"scan","result":{"cameras":[…],"others":3}}
```

| `command` | `result` |
|---|---|
| `scan` | `cameras` (array of Camera), `others` (int: other Bluetooth devices, never named) |
| `pair` | `camera`, `state`, `ssid`, `password_length`, `config_path` |
| `probe` | `received`, `replies`, `invalid`, `session_reply`, `session_opened` |
| `status` | CameraStatus (`status --watch` ends with no result: its output is the `camera_status` events) |
| `record`, `photo`, `mode` | CameraStatus after the command |
| `shutter` | `action` (`take_photo`, `start_recording`, `stop_recording`: what it did), `status` (CameraStatus after it) |
| `mode` (`--list`) | `modes` (array of mode names) |
| `live` | `reason` (why it ended), `frames`, `dropped`, `lost` |
| `live_record`, `live_photo`, `live_mode`, `live_shutter` | CameraStatus after a command typed during `live` |
| `session` (every 5 s) | `playback_known`, `playback`, `storage_total`, `storage_free`, `battery` (omitted) |

## Errors

A failed command prints an `error` object and exits with status 1, or 130 if it was interrupted.
`kind` is stable and meant for programs; `error` and `hint` are for people.

| `kind` | meaning |
|---|---|
| `bluetooth_unauthorized` | the OS denied Bluetooth access |
| `bluetooth_unavailable` | Bluetooth is off or missing |
| `camera_not_found` | no camera, or none matching `--camera` |
| `several_cameras` | more than one camera and none named |
| `camera_disconnected` | the Bluetooth link dropped |
| `no_pair_reply` | the camera did not answer pairing |
| `pairing_timeout` | pairing was not confirmed on the camera in time |
| `pairing_rejected` | pairing was declined on the camera |
| `no_credentials` | the camera did not hand out its Wi-Fi credentials |
| `wifi_unsupported` | no Wi-Fi backend on this OS |
| `wifi_join_failed` | could not join the camera's access point |
| `wifi_restore_failed` | Wi-Fi could not be put back; pick a network by hand |
| `datalink_unavailable` | the camera's datalink did not come up |
| `session_expired` | the camera stopped answering |
| `not_enough_space` | the destination is too small |
| `incomplete` | some files stalled; pull again to resume |
| `no_sync_history` | `sync` without `--since` or `--all`, and no earlier sync with this camera |
| `busy` | another operation of the same process was running (operations are not queued) |
| `in_use` | another osmo-sync process is using the camera (`camera is busy`, with its PID); nothing was sent |
| `live_view_active` | a live view is running; stop it first (nothing was sent) |
| `control_suspended` | a control command while the control link is suspended for a media session (or reopening); nothing was sent |
| `no_remote_reply` | the camera did not answer the remote connection (`status`) |
| `remote_rejected` | the remote connection was declined on the camera |
| `no_status` | the camera accepted the remote but sent no status |
| `media_connected` | `status` while connected over Wi-Fi; disconnect first |
| `not_acked` | the camera did not answer a control command and its status did not change, or it refused the command |
| `not_confirmed` | the camera accepted it, but its status did not change as expected |
| `wrong_mode` | a photo outside photo mode, or a recording in photo mode (nothing sent) |
| `camera_busy` | the camera is capturing (also: `mode` while recording), or too hot to record; a media operation while it records (nothing sent) |
| `no_storage` | no space left (nothing sent) |
| `already_recording` | `record start` while recording (nothing sent; `shutter` stops instead) |
| `not_recording` | `record stop` while not recording (nothing sent) |
| `camera_asleep` | the camera is asleep (nothing sent) |
| `canceled` | interrupted (Ctrl-C) |
| `timeout` | a deadline passed |
| `error` | anything else |

## Example

`osmo-sync --json sync` (not the first one), abridged: most `state_changed` lines are left out, and
`"op_id":3,"op_kind":"sync"` (on every line but `state_changed`) is shown on the first lines only.

```json
{"type":"state_changed","time":"2026-12-08T22:30:01.0+07:00","state":{"version":1,"camera":{"id":"…","name":"OsmoAction","paired":true,"remote_approved":true,"last_sync":"2026-12-07T21:03:15.2+07:00"},"link":"none","wifi":"usual","control":"closed","op":{"id":3,"kind":"sync","phase":"starting","started":"…"},"status":{"mode":"video",…,"seen":"2026-12-08T21:58:40+07:00","live":false}}}
{"type":"scan_started","time":"2026-12-08T22:30:01.1+07:00","op_id":3,"op_kind":"sync","timeout_ns":10000000000,"find":true}
{"type":"camera_found","time":"…","op_id":3,"op_kind":"sync","camera":{"name":"OsmoAction","id":"…","rssi":-52,"model_id":21,"model":"OsmoAction5Pro"},"selected":true,"identified":true}
{"type":"pairing_started","time":"…","identity":"own identifier","explicit":false}
{"type":"paired","time":"…","camera":{…},"state":"already_paired","ssid":"OsmoAction"}
{"type":"sync_since","time":"…","camera":{…},"since":"2026-12-07T19:40:02+07:00","last_sync":"2026-12-07T21:03:15.2+07:00","by_number":true,"through":"2026-12-07T19:40:02+07:00"}
{"type":"wifi_connecting","time":"…","ssid":"OsmoAction","interface":"en0"}
{"type":"wifi_connected","time":"…","ssid":"OsmoAction","address":"192.168.2.132"}
{"type":"connected","time":"…","camera":{…},"playback":true}
{"type":"listed","time":"…","files":[…],"storage_total":…,"storage_free":…}
{"type":"file_skipped","time":"…","name":"DJI_20261201023127_0074_D.MP4","dest":"…","reason":"same_size"}
{"type":"pull_planned","time":"…","on_camera":49,"considered":2,"to_download":1,"total_bytes":30011523,"dest":"/Users/me/Movies/Osmo"}
{"type":"file_started","time":"…","index":1,"count":1,"name":"DJI_20261208211611_0137_D.MP4","dest":"…","size":30011523}
{"type":"file_progress","time":"…","index":1,"count":1,"name":"DJI_20261208211611_0137_D.MP4","done":15728640,"size":30011523,"bytes_per_sec":83886080,"all_done":15728640,"all_total":30011523}
{"type":"file_done","time":"…","index":1,"count":1,"name":"DJI_20261208211611_0137_D.MP4","dest":"…","bytes":30011523,"elapsed_ns":360000000}
{"type":"pull_done","time":"…","summary":{"saved":1,"saved_bytes":30011523,"skipped":1,"no_proxy":0}}
{"type":"wifi_restoring","time":"…"}
{"type":"wifi_restored","time":"…"}
{"type":"disconnected","time":"…"}
{"type":"state_changed","time":"…","state":{"version":21,…,"link":"none","wifi":"usual","control":"closed"}}
```

The last line is `state_changed`: find the result (`pull_done`) by its type.
