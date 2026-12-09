package tui

import (
	"slices"
	"testing"

	"github.com/charmbracelet/x/exp/teatest/v2"

	"github.com/Padomart/osmo-sync/pkg/osmo"
	"github.com/Padomart/osmo-sync/pkg/osmo/osmotest"
)

// The Control screen shows the live status; space is the shutter (start or stop a
// recording, or a photo in photo mode) and says what it will do; m switches the
// mode.
func TestControlScreen(t *testing.T) {
	f := newFixture(t, osmotest.Camera{})
	tm := f.start(t)
	press(tm, "3")
	waitFor(t, tm, "Camera control", "Changes the camera's state", "never stops a recording", "video (4K 60fps)", "idle", "87%",
		"space start recording")

	press(tm, "space")
	waitFor(t, tm, "● REC", "Recording.", "space stop recording")
	press(tm, "space")
	waitFor(t, tm, "Recording stopped.", "space start recording")
	press(tm, "m")
	waitFor(t, tm, "Switch to:", "(current)")
	press(tm, "down", "enter")
	waitFor(t, tm, "Mode: photo.", "space take photo")
	press(tm, "space")
	waitFor(t, tm, "Photo taken.")
	press(tm, "esc")
	waitFor(t, tm, "Sync new files")
	press(tm, "q")
	finish(t, tm)
	if got := f.ft.Commands(); !slices.Equal(got, []string{"record start", "record stop", "mode photo", "record start"}) {
		t.Errorf("commands %v", got)
	}
	if f.ft.RemotesOpen() != 0 || len(f.ft.RemoteConnections()) != 1 {
		t.Errorf("remote links: %d open, %d made", f.ft.RemotesOpen(), len(f.ft.RemoteConnections()))
	}
}

// The checks still apply to the shutter: a photo while the camera is capturing is
// refused and nothing is sent.
func TestControlShutterChecks(t *testing.T) {
	f := newFixture(t, osmotest.Camera{})
	st := f.ft.CameraStatus()
	st.Mode, st.ModeCode, st.State, st.ModeName, st.ModeParams = osmo.ModePhoto, uint8(osmo.ModePhoto), osmo.StateCapturing, "", ""
	f.ft.SetStatus(st)
	tm := f.start(t)
	press(tm, "3")
	waitFor(t, tm, "space take photo", "taking a photo")
	press(tm, "space")
	waitFor(t, tm, "the camera is busy capturing", "Hint:")
	press(tm, "q")
	finish(t, tm)
	if got := f.ft.Commands(); len(got) != 0 {
		t.Errorf("commands %v", got)
	}
}

// Leaving the screen, or quitting, while recording closes the link and says the
// camera keeps recording; nothing stops it.
func TestControlLeaveWhileRecording(t *testing.T) {
	f := newFixture(t, osmotest.Camera{})
	tm := f.start(t)
	press(tm, "3")
	waitFor(t, tm, "idle")
	press(tm, "space")
	waitFor(t, tm, "● REC")
	press(tm, "esc")
	waitFor(t, tm, "Sync new files", "The camera keeps recording")
	press(tm, "3")
	waitFor(t, tm, "● REC")
	press(tm, "q")
	finish(t, tm)
	if got := f.ft.Commands(); !slices.Equal(got, []string{"record start"}) || !f.ft.CameraStatus().Recording {
		t.Errorf("commands %v, recording %v", got, f.ft.CameraStatus().Recording)
	}
	if f.ft.RemotesOpen() != 0 {
		t.Error("remote link left open")
	}
}

// The first connection waits for the confirmation on the camera, showing its code.
func TestControlApproval(t *testing.T) {
	f := newFixture(t, osmotest.Camera{RemoteDelay: 50e6, ApprovalDelay: 400e6})
	tm := f.start(t)
	press(tm, "3")
	waitFor(t, tm, "Confirm the pairing request on the camera screen: it shows the code")
	waitFor(t, tm, "idle", "space start recording")
	press(tm, "esc")
	waitFor(t, tm, "Sync new files")
	press(tm, "q")
	finish(t, tm)
}

// --demo: the simulated camera can be controlled too.
func TestControlDemo(t *testing.T) {
	m, cam, _ := demoFixture(t)
	tm := teatest.NewTestModel(t, m, teatest.WithInitialTermSize(80, 24))
	press(tm, "3")
	waitFor(t, tm, "Camera control", "idle")
	press(tm, "space")
	waitFor(t, tm, "● REC")
	press(tm, "space")
	waitFor(t, tm, "Recording stopped.")
	press(tm, "q")
	finish(t, tm)
	if len(cam.Commands()) != 2 {
		t.Errorf("commands %v", cam.Commands())
	}
}
