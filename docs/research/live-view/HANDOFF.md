# Handoff (2026-12-11)

Research-branch only: delete this file before the PR into main.

## Branches

- `research/live-view` (pushed, not merged). Live view works with no new command: the A5P streams
  720p30 H.264 (~4 Mbit/s) over the datalink when not in playback; ~115 ms glass to glass.
  `docs/PROTOCOL.md` §4.10 written. The DJI Mimo capture (2026-12-11) showed that Mimo controls the
  camera over the datalink; the approved live-view control profile is in `internal/safety/livecontrol.go`
  (`CheckLiveControl`, PROTOCOL.md §8.2), sent through `datalink.Transport.SendLiveControl`.
  `docs/research/LIVE_VIEW.md` has the results, the capture analysis, the test-run plan and the
  parked `0x07/0xBA` candidate. Tool: `docs/research/live-view/liverecv` (`--pipe`, `--replay`,
  `--with-control`, `--ble-diag`, `--dl-control`).
- `fix/windows-native-wifi` (local only, commit 4013804, not pushed). Windows Native Wifi backend,
  locale-independent netsh fallback, `wifi_location_denied`, default destination in the videos
  folder. Test builds: `~/osmo-captures/win-test-4013804/`.

Captures and analysis scripts stay outside the repository: `~/osmo-captures/mimo1/` (with
`analysis/`), decrypt check `~/osmo-captures/check-capture.py`.

## Waiting on the user

1. Live view: the `liverecv --dl-control` run on the camera (LIVE_VIEW.md, "Control over the
   datalink: test run"), output in `~/osmo-captures/dlctl1`.
2. Live view, later: `0x07/0xBA` (named status pushes, parked as the candidate for reading the video
   parameters) is decided together with `02/18` (resolution and frame rate) and a narrow CLAUDE.md
   rule change; not now (decision of 2026-12-11).
3. Windows: the `--debug` log of `osmo-sync.exe --debug list` from the laptop, and the real Russian
   `netsh wlan show interfaces` output file (to anonymize into `internal/wifi/testdata/`).

## Next steps

1. After the test run: promote each trial mode that passed (timelapse `02`, hyperlapse `0A`,
   SuperNight `28`) from `liveTrialModes` to `liveModes`, drop the rest and `CheckLiveControlTrial`
   once nothing is on trial; update PROTOCOL.md §8.2 and the tests.
2. Finish "Proposed API" (control part: `LiveView.Record`, `Photo`, `SetMode`, status from
   `0x02/0x80`). Then: strip other projects' names from LIVE_VIEW.md (sources stay on this branch),
   THIRD_PARTY_LICENSES for anything from djictl, delete this file, PR into main with a light
   independent review (sonnet, effort medium, reviewer gets a `git archive`), squash-merge, no release.
3. Windows: analyse the log, swap in the anonymized fixture, push, watch CI, PR, release v0.3.1 only
   when the user says so.
