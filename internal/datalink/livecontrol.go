package datalink

import (
	"errors"

	"github.com/Padomart/osmo-sync/internal/duml"
	"github.com/Padomart/osmo-sync/internal/safety"
)

// SendLiveControl stamps f with our DUML seq and sends it as a type-0x05 command,
// like SendDUML, but checked by the live-view control profile (safety.CheckLiveControl)
// instead of the transport's Policy.
// Only the live-view session calls it. It returns the frame as sent, for
// ResendLiveControl.
func (t *Transport) SendLiveControl(f duml.Frame) ([]byte, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	f.Sender = duml.AddrApp
	f.Seq = t.dumlSeq
	raw, err := f.Encode()
	if err != nil {
		return nil, err
	}
	if err := t.sendLiveControl(raw); err != nil {
		return nil, err
	}
	t.dumlSeq++
	return raw, nil
}

// ResendLiveControl sends a frame SendLiveControl sent again, with the same DUML seq
// (the camera answers each copy; DJI Mimo resends the same way when an answer is
// late) and a new datalink seq. It is checked again. It refuses the photo command:
// a second copy could take a second photo.
func (t *Transport) ResendLiveControl(raw []byte) error {
	if len(raw) > 10 && raw[9] == 0x02 && raw[10] == 0x01 {
		return ErrNoPhotoResend
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sendLiveControl(raw)
}

// ErrNoPhotoResend is ResendLiveControl's answer for the photo command.
var ErrNoPhotoResend = errors.New("datalink: the photo command is never sent twice")

// sendLiveControl checks raw and writes it; the caller holds mu.
func (t *Transport) sendLiveControl(raw []byte) error {
	if err := safety.CheckLiveControl(raw); err != nil {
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
