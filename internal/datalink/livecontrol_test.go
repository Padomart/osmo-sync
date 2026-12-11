package datalink_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/internal/datalink"
	"github.com/Padomart/osmo-sync/internal/datalink/dltest"
	"github.com/Padomart/osmo-sync/internal/duml"
	"github.com/Padomart/osmo-sync/internal/safety"
)

func liveCmd(id, arg uint8) duml.Frame {
	return duml.Frame{Receiver: duml.AddrCamera, Flags: duml.FlagRequest, CmdSet: 0x02, CmdID: id, Payload: []byte{arg}}
}

// Live-view control frames go out only through SendLiveControl, checked by the
// live-control profile; a resend keeps the DUML seq and takes a new datalink seq;
// a refused frame never reaches the wire and advances no counter.
func TestSendLiveControl(t *testing.T) {
	cam := dltest.Start(t, nil)
	cam.AllowLiveControl()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := datalink.Open(ctx, datalink.Options{IP: "127.0.0.1", Port: cam.Port()})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Register(); err != nil || !ok {
		t.Fatalf("register: %v %v", ok, err)
	}

	start, err := s.T.SendLiveControl(liveCmd(0x02, 0x01))
	if err != nil {
		t.Fatalf("record start: %v", err)
	}
	if err := s.T.SendDUML(liveCmd(0x02, 0x01)); !errors.Is(err, safety.ErrBlocked) {
		t.Errorf("record start through SendDUML (Policy): err = %v, want ErrBlocked", err)
	}
	if _, err := s.T.SendLiveControl(liveCmd(0xE1, 0x1A)); !errors.Is(err, safety.ErrBlocked) {
		t.Errorf("mode live streaming (1a): err = %v, want ErrBlocked", err)
	}
	if _, err := s.T.SendLiveControl(duml.Frame{Receiver: duml.AddrCamera, Flags: duml.FlagRequest,
		CmdSet: 0x02, CmdID: 0x18, Payload: []byte{0x10, 0x06, 0, 0, 0}}); !errors.Is(err, safety.ErrBlocked) {
		t.Errorf("video format: err = %v, want ErrBlocked", err)
	}
	if _, err := s.T.SendLiveControl(liveCmd(0xE1, 0x0A)); err != nil {
		t.Errorf("hyperlapse: %v", err)
	}
	if err := s.T.ResendLiveControl(start); err != nil {
		t.Errorf("resend: %v", err)
	}
	photo := duml.Frame{Sender: duml.AddrApp, Receiver: duml.AddrCamera, Seq: 7, Flags: duml.FlagRequest,
		CmdSet: 0x02, CmdID: 0x01, Payload: []byte{0x01}}.MustEncode()
	if err := s.T.ResendLiveControl(photo); !errors.Is(err, datalink.ErrNoPhotoResend) {
		t.Errorf("photo resend: err = %v, want ErrNoPhotoResend", err)
	}
	time.Sleep(200 * time.Millisecond)
	s.T.Close()

	var live []dltest.Packet
	for _, p := range cam.Packets() {
		if p.Header.Session == s.T.Session && p.Header.Type == datalink.TypeCommand && p.Frame.CmdSet == 0x02 {
			live = append(live, p)
		}
	}
	if len(live) != 3 {
		t.Fatalf("%d live-control commands on the wire, want 3 (start, hyperlapse, start again): %+v", len(live), live)
	}
	want := []struct{ id, arg uint8 }{{0x02, 0x01}, {0xE1, 0x0A}, {0x02, 0x01}}
	for i, p := range live {
		if p.Frame.CmdID != want[i].id || p.Frame.Payload[0] != want[i].arg {
			t.Errorf("command %d: %s %x, want %02x/%02x", i, p.Frame.Cmd(), p.Frame.Payload, 0x02, want[i].id)
		}
		if p.RSeq != p.Header.Seq || p.AckSeq != p.Header.Seq-8 {
			t.Errorf("command %d: routing header does not follow the datalink seq", i)
		}
		if i > 0 && (p.Header.Seq != live[i-1].Header.Seq+8 || p.Counter != live[i-1].Counter+1) {
			t.Errorf("command %d: datalink seq or counter did not advance by one step (refused frames must not count)", i)
		}
	}
	if live[1].Frame.Seq != live[0].Frame.Seq+1 {
		t.Errorf("DUML seq %04x after %04x, want +1", live[1].Frame.Seq, live[0].Frame.Seq)
	}
	if live[2].Frame.Seq != live[0].Frame.Seq {
		t.Errorf("resend has DUML seq %04x, want the original %04x", live[2].Frame.Seq, live[0].Frame.Seq)
	}
}
