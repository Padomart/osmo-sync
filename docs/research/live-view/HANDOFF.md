# Handoff (2026-12-10)

Research-branch only: delete this file before the PR into main.

## Branches

- `research/live-view` (pushed, not merged). Live view works with no new command: the A5P streams
  720p30 H.264 (~4 Mbit/s) over the datalink when not in playback; ~115 ms glass to glass.
  `docs/PROTOCOL.md` §4.10 written. `docs/research/LIVE_VIEW.md` has the results, the control
  experiments (no Bluetooth connection is possible during the session -> option B, DUML control over
  the datalink), the Android capture guide (Appendix A) and a drafted "Proposed API".
  Tool: `docs/research/live-view/liverecv` (`--pipe`, `--replay`, `--with-control`, `--ble-diag`).
- `fix/windows-native-wifi` (local only, commit 4013804, not pushed). Windows Native Wifi backend,
  locale-independent netsh fallback, `wifi_location_denied`, default destination in the videos
  folder. Test builds: `~/osmo-captures/win-test-4013804/`.

## Waiting on the user

1. Windows: the `--debug` log of `osmo-sync.exe --debug list` from the laptop, and the real Russian
   `netsh wlan show interfaces` output file (to anonymize into `internal/wifi/testdata/`, replacing
   the reconstructed fixture).
2. Live view: the DJI Mimo capture (LIVE_VIEW.md Appendix A) in `~/osmo-captures/mimo1/`.

## Next steps

1. Windows: analyse the log, swap in the anonymized fixture, push, watch CI (it checks the Native
   Wifi struct layouts on Windows), PR, then release v0.3.1 only when the user says so.
2. Live view, after the capture: find Mimo's control frames over the datalink and their answers and
   status; propose a narrow DUML control profile with exact bytes for approval; finish "Proposed API"
   (control part). Then: strip other projects' names from LIVE_VIEW.md (sources stay on this
   branch), THIRD_PARTY_LICENSES for anything from djictl, delete this file, PR into main with a light
   independent review (sonnet, effort medium, reviewer gets a `git archive`), squash-merge, no release.
