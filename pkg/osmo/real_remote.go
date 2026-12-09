package osmo

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"time"

	"github.com/Padomart/osmo-sync/internal/ble"
	"github.com/Padomart/osmo-sync/internal/rsdk"
	"github.com/Padomart/osmo-sync/internal/safety"
)

func (t *realTransport) Remote(ctx context.Context, cam Camera, req RemoteRequest) (Remote, error) {
	f, err := t.found(cam)
	if err != nil {
		return nil, err
	}
	say := sayTo(req.Note)
	id := rsdk.Identity{DeviceID: req.DeviceID, MAC: req.MAC}
	link, err := ble.ConnectRemote(f, ble.RemoteOptions{
		Options:  ble.Options{Log: t.log, Status: say},
		Profile:  safety.ProfileStatus,
		Identity: id,
	})
	if err != nil {
		return nil, err
	}
	var code [2]byte
	_, _ = rand.Read(code[:])
	s, err := rsdk.Connect(ctx, link, id, rsdk.ConnectOptions{
		Pair:           req.Pair,
		VerifyData:     binary.LittleEndian.Uint16(code[:]) % (rsdk.MaxVerifyData + 1),
		ApprovalNeeded: req.ApprovalNeeded,
		Note:           say,
	})
	if err != nil {
		link.Close()
		return nil, err
	}
	return &realRemote{link: link, s: s}, nil
}

type realRemote struct {
	link *ble.RemoteLink
	s    *rsdk.Session
}

func (r *realRemote) Watch(ctx context.Context, fn func(CameraStatus)) error {
	var (
		text rsdk.StatusText
		last rsdk.Status
		have bool
	)
	return r.s.Watch(ctx, func(st rsdk.Status) {
		last, have = st, true
		fn(cameraStatusOf(last, text))
	}, func(t rsdk.StatusText) {
		text = t
		if have {
			fn(cameraStatusOf(last, text))
		}
	})
}

func (r *realRemote) Close() error { return r.link.Close() }

// cameraStatusOf merges the numeric status push with the latest text push.
func cameraStatusOf(st rsdk.Status, text rsdk.StatusText) CameraStatus {
	cs := CameraStatus{
		Mode:          CameraMode(st.Mode),
		ModeCode:      st.Mode,
		ModeName:      text.Name,
		ModeParams:    text.Params,
		State:         CameraState(st.State),
		RecordTime:    time.Duration(st.RecordSeconds) * time.Second,
		Battery:       int(st.Battery),
		StorageFreeMB: int(st.RemainingMB),
		PhotosLeft:    int(st.RemainingPhotos),
		TimeLeft:      time.Duration(st.RemainingSeconds) * time.Second,
		Asleep:        st.PowerMode == rsdk.PowerAsleep,
		Overheat:      int(st.Overheat),
	}
	cs.Recording = cs.Busy() && cs.Mode != ModePhoto
	return cs
}
