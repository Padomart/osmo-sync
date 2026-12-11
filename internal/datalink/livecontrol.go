package datalink

import (
	"github.com/Padomart/osmo-sync/internal/duml"
	"github.com/Padomart/osmo-sync/internal/safety"
)

// SendLiveControl stamps f with our DUML seq and sends it as a type-0x05 command,
// like SendDUML, but checked by the live-view control profile (safety.CheckLiveControl,
// or CheckLiveControlTrial when trial is set) instead of the transport's Policy.
// Only the live-view session calls it. It returns the frame as sent, for
// ResendLiveControl.
func (t *Transport) SendLiveControl(f duml.Frame, trial bool) ([]byte, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	f.Sender = duml.AddrApp
	f.Seq = t.dumlSeq
	raw, err := f.Encode()
	if err != nil {
		return nil, err
	}
	if err := t.sendLiveControl(raw, trial); err != nil {
		return nil, err
	}
	t.dumlSeq++
	return raw, nil
}

// ResendLiveControl sends a frame SendLiveControl sent again, with the same DUML seq
// (the camera answers each copy; DJI Mimo resends the same way when an answer is
// late) and a new datalink seq. It is checked again. Never used for the photo
// command: a second copy could take a second photo.
func (t *Transport) ResendLiveControl(raw []byte, trial bool) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sendLiveControl(raw, trial)
}

// sendLiveControl checks raw and writes it; the caller holds mu.
func (t *Transport) sendLiveControl(raw []byte, trial bool) error {
	check := safety.CheckLiveControl
	if trial {
		check = safety.CheckLiveControlTrial
	}
	if err := check(raw); err != nil {
		t.log.Eventf("BLOCKED %v", err)
		return err
	}
	t.cmdCounter++
	rt := RoutingHeader(t.seq, t.cmdCounter)
	if err := t.write(TypeCommand, t.seq, append(rt, raw...)); err != nil {
		return err
	}
	t.seq += 8
	if t.OnSend != nil {
		t.OnSend(raw)
	}
	return nil
}
