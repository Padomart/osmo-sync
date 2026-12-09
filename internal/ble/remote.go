package ble

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Padomart/osmo-sync/internal/duml"
	"github.com/Padomart/osmo-sync/internal/rsdk"
	"github.com/Padomart/osmo-sync/internal/safety"
)

// RemoteOptions configure a RemoteLink.
type RemoteOptions struct {
	Options
	Profile  safety.Profile // what the link may send (safety.CheckRSDK)
	Identity rsdk.Identity  // this install's remote identity
}

// RemoteLink is a Bluetooth link that speaks R-SDK (docs/PROTOCOL.md §10): the
// camera's remote-control protocol, used for its status and, in the control
// profile, for recording and mode changes. It is a link of its own: the DUML
// channel is not armed (no 01 00 write to fff4), no DUML request is answered, and
// sync and pull never open one. It implements rsdk.Conn.
type RemoteLink struct {
	opt    RemoteOptions
	g      *gattConn
	frames chan rsdk.Frame
	raw    chan rawNote
	gone   chan struct{}
	goneMu sync.Once
	err    error

	wmu       sync.Mutex
	lastWrite time.Time
}

// longestRemoteFrame: the connection request, 33 bytes of payload.
const longestRemoteFrame = rsdk.Overhead + rsdk.ConnectionRequestLen

// ConnectRemote connects to the camera for R-SDK frames.
func ConnectRemote(cam Found, opt RemoteOptions) (*RemoteLink, error) {
	l := &RemoteLink{
		opt:    opt,
		frames: make(chan rsdk.Frame, 64),
		raw:    make(chan rawNote, 256),
		gone:   make(chan struct{}),
	}
	g, err := openGATT(cam, opt.Options, longestRemoteFrame, l.markGone, func(name string, b []byte) {
		select {
		case l.raw <- rawNote{time.Now(), name, b}:
		default:
			opt.Log.Eventf("BLE< %s: receive queue full, dropped %d bytes", name, len(b))
		}
	})
	if err != nil {
		return nil, err
	}
	l.g = g
	go l.pump()
	return l, nil
}

// pump logs every notification and forwards the R-SDK frames in it. A frame may
// arrive in pieces; the camera's DUML pushes (it sends some regardless) are logged
// and dropped.
func (l *RemoteLink) pump() {
	asm := map[string]*rsdk.Assembler{}
	for {
		select {
		case n := <-l.raw:
			a := asm[n.char]
			if a == nil {
				a = &rsdk.Assembler{}
				asm[n.char] = a
			}
			frames := a.Add(n.b)
			dumls := duml.Scan(n.b)
			isDUML := len(dumls) > 0
			for _, d := range dumls {
				// Only the DUML frames themselves (the camera's pushes, not used here): a
				// buffer may also hold R-SDK bytes, which are logged masked, below.
				l.opt.Log.Bytes("BLE<", n.char, d.Raw)
			}
			if len(frames) == 0 && !isDUML {
				l.opt.Log.Eventf("BLE< %s: %d bytes without a complete R-SDK frame", n.char, len(n.b))
			}
			for _, f := range frames {
				l.opt.Log.RSDK("BLE<", n.char, f.Raw) // logged whole, once assembled, so the masking applies
				select {
				case l.frames <- f.Frame:
				default:
					l.opt.Log.Eventf("BLE< R-SDK frame queue full, dropped %s", f.Cmd())
				}
			}
		case <-l.gone:
			return
		}
	}
}

// Send writes one R-SDK frame to fff5 (write without response), after the safety
// check under the link's profile.
func (l *RemoteLink) Send(f rsdk.Frame) error {
	raw, err := f.Encode()
	if err != nil {
		return err
	}
	if err := safety.CheckRSDK(l.opt.Profile, l.opt.Identity, raw); err != nil {
		l.opt.Log.Eventf("BLOCKED %v", err)
		return err
	}
	if l.g.maxLen > 0 && len(raw) > l.g.maxLen {
		return fmt.Errorf("frame of %d bytes exceeds max write length %d", len(raw), l.g.maxLen)
	}
	select {
	case <-l.gone:
		return errors.New("BLE link is down")
	default:
	}
	l.wmu.Lock()
	defer l.wmu.Unlock()
	if gap := time.Since(l.lastWrite); gap < minWriteGap {
		time.Sleep(minWriteGap - gap)
	}
	l.opt.Log.RSDK("BLE>", "fff5", raw)
	_, err = l.g.fff5.WriteWithoutResponse(raw)
	l.lastWrite = time.Now()
	return err
}

// Frames delivers the R-SDK frames received.
func (l *RemoteLink) Frames() <-chan rsdk.Frame { return l.frames }

// Gone is closed when the camera disconnects.
func (l *RemoteLink) Gone() <-chan struct{} { return l.gone }

// GoneErr is the disconnect reason, if the OS gave one.
func (l *RemoteLink) GoneErr() error { return l.err }

func (l *RemoteLink) markGone(err error) {
	l.goneMu.Do(func() {
		l.err = err
		l.opt.Log.Eventf("BLE disconnected (err=%v)", err)
		close(l.gone)
	})
}

// Close disconnects.
func (l *RemoteLink) Close() error {
	l.opt.Log.Eventf("BLE: disconnecting the remote link")
	err := l.g.dev.Disconnect()
	l.markGone(nil)
	return err
}
