package osmo

import (
	"context"
	"errors"

	"github.com/Padomart/osmo-sync/internal/ble"
	"github.com/Padomart/osmo-sync/internal/datalink"
	"github.com/Padomart/osmo-sync/internal/pull"
	"github.com/Padomart/osmo-sync/internal/rsdk"
	"github.com/Padomart/osmo-sync/internal/wifi"
)

// Errors returned by a Client match one of these with errors.Is. The message of the
// returned error says what happened in detail; Hint suggests what to do.
var (
	// ErrBluetoothUnauthorized: the OS denied Bluetooth access to this process.
	ErrBluetoothUnauthorized = errors.New("bluetooth access not authorized")
	// ErrBluetoothUnavailable: Bluetooth is off or there is no adapter.
	ErrBluetoothUnavailable = errors.New("bluetooth unavailable")
	// ErrCameraNotFound: no camera, or none matching Options.Camera, was seen.
	ErrCameraNotFound = errors.New("camera not found")
	// ErrSeveralCameras: more than one camera was seen and none was named.
	ErrSeveralCameras = errors.New("several cameras found")
	// ErrCameraDisconnected: the Bluetooth link dropped.
	ErrCameraDisconnected = errors.New("camera disconnected")
	// ErrNoPairReply: the camera did not answer the pairing request.
	ErrNoPairReply = errors.New("camera did not answer pairing")
	// ErrPairingTimeout: the user did not confirm pairing on the camera in time.
	ErrPairingTimeout = errors.New("pairing not confirmed in time")
	// ErrPairingRejected: the request was declined on the camera.
	ErrPairingRejected = errors.New("pairing rejected")
	// ErrNoCredentials: the camera did not hand out its Wi-Fi SSID and password.
	ErrNoCredentials = errors.New("camera did not return its Wi-Fi credentials")
	// ErrWiFiUnsupported: this OS has no Wi-Fi backend.
	ErrWiFiUnsupported = errors.New("Wi-Fi switching not supported on this OS")
	// ErrWiFiJoin: this computer could not join the camera's access point.
	ErrWiFiJoin = errors.New("could not join the camera's Wi-Fi")
	// ErrWiFiRestore: Wi-Fi could not be put back as it was.
	ErrWiFiRestore = errors.New("could not restore Wi-Fi")
	// ErrDatalink: the camera's UDP datalink did not come up.
	ErrDatalink = errors.New("camera datalink unavailable")
	// ErrSessionExpired: the camera stopped answering an open session.
	ErrSessionExpired = errors.New("camera session no longer answering")
	// ErrNotEnoughSpace: the destination cannot hold the files to download.
	ErrNotEnoughSpace = errors.New("not enough disk space")
	// ErrIncomplete: some downloads stalled; they resume on the next pull.
	ErrIncomplete = errors.New("some files did not finish")
	// ErrNoSyncHistory: Sync has no earlier sync with this camera to start from.
	ErrNoSyncHistory = errors.New("no earlier sync with this camera")
	// ErrBusy: another operation of the same Client is running.
	ErrBusy = errors.New("another operation is running")
	// ErrInUse: another osmo-sync process (or another Client on the same config
	// directory) is using the camera; the error names its PID.
	ErrInUse = errors.New("camera is busy")
	// ErrControlSuspended: a control command while the control link is suspended for
	// a media session (or reopening after it). Nothing was sent.
	ErrControlSuspended = errors.New("control is suspended")
	// ErrNoRemoteReply: the camera did not answer the remote (status) connection.
	ErrNoRemoteReply = errors.New("camera did not answer the remote connection")
	// ErrRemoteRejected: the camera refused this install as a remote.
	ErrRemoteRejected = errors.New("camera refused the remote connection")
	// ErrNoStatus: the camera sent no status after accepting the remote.
	ErrNoStatus = errors.New("camera sent no status")
	// ErrMediaConnected: the operation needs the remote link, which must not be open
	// alongside the Wi-Fi connection (Connect); Disconnect first.
	ErrMediaConnected = errors.New("camera is connected over Wi-Fi")
	// ErrLiveViewActive: the operation needs the camera, which a live view holds
	// (StartLiveView). Nothing was sent. List, Pull and Sync can end the live view
	// instead (EndLiveView), after asking the user.
	ErrLiveViewActive = errors.New("live view is running")

	// Control (Record, Photo, SetMode). Nothing is sent when one of the checks on the
	// camera's status fails (ErrWrongMode, ErrCameraBusy, ErrNoStorage,
	// ErrAlreadyRecording, ErrNotRecording, ErrCameraAsleep).

	// ErrNotAcked: the camera did not answer the command, or refused it.
	ErrNotAcked = errors.New("camera did not accept the command")
	// ErrNoAnswer: Remote.Record or Remote.SetMode got no answer in time (an
	// ErrNotAcked). The command may still have taken effect: the A5P switches modes
	// without answering. Control then goes by the camera's status.
	ErrNoAnswer = errors.New("no answer from the camera")
	// ErrNotConfirmed: the camera accepted the command but its status did not
	// change as expected.
	ErrNotConfirmed = errors.New("camera status did not confirm the command")
	// ErrWrongMode: the command does not fit the camera's mode (a photo outside
	// photo mode, a recording in photo mode).
	ErrWrongMode = errors.New("camera is in the wrong mode")
	// ErrCameraBusy: the camera is capturing, or too hot to record.
	ErrCameraBusy = errors.New("camera is busy")
	// ErrNoStorage: no space left for a recording or photo.
	ErrNoStorage = errors.New("no storage left on the camera")
	// ErrAlreadyRecording: record start while the camera records.
	ErrAlreadyRecording = errors.New("camera is already recording")
	// ErrNotRecording: record stop while the camera does not record.
	ErrNotRecording = errors.New("camera is not recording")
	// ErrCameraAsleep: the camera is asleep; osmo-sync does not wake it for control.
	ErrCameraAsleep = errors.New("camera is asleep")
)

// kindError attaches a sentinel to an error without changing its message.
type kindError struct{ kind, err error }

func (e *kindError) Error() string   { return e.err.Error() }
func (e *kindError) Unwrap() []error { return []error{e.kind, e.err} }

func withKind(kind, err error) error {
	if err == nil || errors.Is(err, kind) {
		return err
	}
	return &kindError{kind, err}
}

// classify maps errors of the internal packages to this package's sentinels.
func classify(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ble.ErrNotAuthorized):
		return withKind(ErrBluetoothUnauthorized, err)
	case errors.Is(err, ble.ErrUnavailable):
		return withKind(ErrBluetoothUnavailable, err)
	case errors.Is(err, ble.ErrNoPairReply):
		return withKind(ErrNoPairReply, err)
	case errors.Is(err, ble.ErrApprovalWait):
		return withKind(ErrPairingTimeout, err)
	case errors.Is(err, ble.ErrPairRejected):
		return withKind(ErrPairingRejected, err)
	case errors.Is(err, ble.ErrNoCreds):
		return withKind(ErrNoCredentials, err)
	case errors.Is(err, ble.ErrLinkLost):
		return withKind(ErrCameraDisconnected, err)
	case errors.Is(err, wifi.ErrUnsupported):
		return withKind(ErrWiFiUnsupported, err)
	case errors.Is(err, datalink.ErrNoHandshake):
		return withKind(ErrDatalink, err)
	case errors.Is(err, rsdk.ErrNoReply):
		return withKind(ErrNoRemoteReply, err)
	case errors.Is(err, rsdk.ErrRejected):
		return withKind(ErrRemoteRejected, err)
	case errors.Is(err, rsdk.ErrApproval):
		return withKind(ErrPairingTimeout, err)
	case errors.Is(err, rsdk.ErrLinkLost):
		return withKind(ErrCameraDisconnected, err)
	case errors.Is(err, rsdk.ErrNoStatus):
		return withKind(ErrNoStatus, err)
	}
	var space *pull.SpaceError
	if errors.As(err, &space) {
		return withKind(ErrNotEnoughSpace, err)
	}
	return err
}

var kinds = []struct {
	err  error
	name string
	hint string
}{
	{ErrBluetoothUnauthorized, "bluetooth_unauthorized", "Allow Bluetooth for the app osmo-sync runs in. On macOS: System Settings → Privacy & Security → Bluetooth, enable your terminal, then restart it."},
	{ErrBluetoothUnavailable, "bluetooth_unavailable", "Turn Bluetooth on. On Linux, check that bluetoothd is running and the adapter is powered."},
	{ErrCameraNotFound, "camera_not_found", "Switch the camera on and enable its wireless connection, and make sure no phone running DJI Mimo is connected to it."},
	{ErrSeveralCameras, "several_cameras", "Choose the camera by part of its name or by its ID."},
	{ErrCameraDisconnected, "camera_disconnected", "Keep the camera close and switched on, then try again."},
	{ErrNoPairReply, "no_pair_reply", "Try again. If it keeps failing, pair with the shared identifier."},
	{ErrPairingTimeout, "pairing_timeout", "Confirm the pairing request on the camera screen when it appears."},
	{ErrPairingRejected, "pairing_rejected", "The request was declined on the camera. Pair again and confirm it."},
	{ErrNoCredentials, "no_credentials", "Pair again; the camera hands out its Wi-Fi password after pairing."},
	{ErrWiFiUnsupported, "wifi_unsupported", "Wi-Fi switching works on macOS, Linux (NetworkManager) and Windows."},
	{ErrWiFiJoin, "wifi_join_failed", "The camera may still be starting its access point: try again, or allow more time for joining its Wi-Fi."},
	{ErrWiFiRestore, "wifi_restore_failed", "Pick your usual Wi-Fi network by hand, or name it as the home network next time."},
	{ErrDatalink, "datalink_unavailable", "Switch the camera off and on, then try again."},
	{ErrSessionExpired, "session_expired", "Try again. If it repeats, switch the camera off and on."},
	{ErrNotEnoughSpace, "not_enough_space", "Free some space or choose another destination folder."},
	{ErrIncomplete, "incomplete", "Run the pull again: unfinished files resume from their .part files."},
	{ErrNoSyncHistory, "no_sync_history", "This is the first sync with this camera: choose the date to start from, or take everything on the camera."},
	{ErrBusy, "busy", "Wait for the running operation to finish or cancel it."},
	{ErrLiveViewActive, "live_view_active", "Stop the live view first; the camera serves one of them at a time."},
	{ErrInUse, "in_use", "Another osmo-sync (the terminal UI, or a command in another window) is using the camera. Let it finish or quit it, then try again."},
	{ErrControlSuspended, "control_suspended", "The camera is serving a sync or the file list over Wi-Fi; control comes back when that ends (disconnect a held session)."},
	{ErrNoRemoteReply, "no_remote_reply", "Make sure no phone or remote is connected to the camera, then try again."},
	{ErrRemoteRejected, "remote_rejected", "The connection was declined on the camera. Try again and confirm it on the camera screen."},
	{ErrNoStatus, "no_status", "Wake the camera (press a button) and try again."},
	{ErrNotAcked, "not_acked", "Check the camera screen; try again."},
	{ErrNotConfirmed, "not_confirmed", "Check the camera screen: the command may or may not have taken effect."},
	{ErrWrongMode, "wrong_mode", "Switch the mode first: osmo-sync mode --list."},
	{ErrCameraBusy, "camera_busy", "Wait until the camera has finished, then try again."},
	{ErrNoStorage, "no_storage", "Free some space on the camera."},
	{ErrAlreadyRecording, "already_recording", "Stop it with: osmo-sync record stop."},
	{ErrNotRecording, "not_recording", ""},
	{ErrCameraAsleep, "camera_asleep", "Wake the camera (press a button) and try again."},
	{ErrMediaConnected, "media_connected", "Disconnect from the camera first: the status link and the Wi-Fi connection must not run at the same time."},
	{context.Canceled, "canceled", ""},
	{context.DeadlineExceeded, "timeout", ""},
}

// ErrorKind names the kind of err for machines, e.g. "camera_not_found", "canceled",
// or "error" if it matches none of this package's errors.
func ErrorKind(err error) string {
	for _, k := range kinds {
		if errors.Is(err, k.err) {
			return k.name
		}
	}
	return "error"
}

// Hint is advice for the user on how to get past err, "" if there is none.
func Hint(err error) string {
	for _, k := range kinds {
		if errors.Is(err, k.err) {
			return k.hint
		}
	}
	return ""
}
