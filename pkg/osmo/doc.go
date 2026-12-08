// Package osmo pulls photos and videos from DJI Osmo cameras over Bluetooth LE and
// Wi-Fi, without DJI Mimo. It is the core of the osmo-sync command and its terminal UI,
// and can be used on its own.
//
// A Client finds the camera over Bluetooth LE, pairs with it (the camera asks for
// confirmation on its screen the first time), wakes it, moves this computer onto the
// camera's Wi-Fi access point, opens the camera's UDP datalink in playback mode, lists
// the media of both storages and downloads files over HTTP. Afterwards it puts this
// computer back on its previous Wi-Fi network: on success, on error and on
// cancellation.
//
// Every operation takes a context.Context and stops when it is cancelled. Progress is
// reported as typed events (see Event) on Options.Events; the package itself never
// prints. Errors match the sentinel errors of this package with errors.Is, and Hint
// turns them into advice for the user.
//
// The client is read-only: every frame is checked against an allowlist right before it
// is sent, and commands that delete, format, shoot or change settings are refused.
// The one exception, setting the camera clock, needs Options.SyncTime.
//
// While the client is connected, this computer is on the camera's Wi-Fi and has no
// internet access.
//
// The camera side is reached through a Transport. The default one talks to a real
// camera; package osmotest provides a fake camera for tests.
//
// The protocol is described in docs/PROTOCOL.md of the osmo-sync repository.
package osmo
