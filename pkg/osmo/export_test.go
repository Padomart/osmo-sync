package osmo

import (
	"context"
	"time"

	"github.com/Padomart/osmo-sync/internal/datalink"
)

// OpenWired opens a real datalink session with its hold loop against a fake camera on
// 127.0.0.1:port (internal/datalink/dltest).
func OpenWired(ctx context.Context, port int, warn func(string)) (Session, *datalink.Session, error) {
	s, err := datalink.Open(ctx, datalink.Options{IP: "127.0.0.1", Port: port})
	if err != nil {
		return nil, nil, err
	}
	if _, err := s.Register(); err != nil {
		s.Close()
		return nil, nil, err
	}
	held, err := s.EnterPlayback(ctx)
	if err != nil {
		s.Close()
		return nil, nil, err
	}
	return startSession(dlHolder{s}, nil, held, warn), s, nil
}

// OpenWiredLive opens a real live-view datalink session against a fake camera on
// 127.0.0.1:port (internal/datalink/dltest).
func OpenWiredLive(ctx context.Context, port int, req LiveViewRequest) (LiveSession, error) {
	s, err := datalink.Open(ctx, datalink.Options{IP: "127.0.0.1", Port: port})
	if err != nil {
		return nil, err
	}
	if _, err := s.Register(); err != nil {
		s.Close()
		return nil, err
	}
	return startLive(s, nil, req), nil
}

// ShortenLiveAnswer makes live-view commands wait d for an answer and resend after
// resend.
func ShortenLiveAnswer(d, resend time.Duration) (restore func()) {
	a, r := liveAnswerWait, liveResendWait
	liveAnswerWait, liveResendWait = d, resend
	return func() { liveAnswerWait, liveResendWait = a, r }
}

// OpenSession is the session of a connected client.
func (c *Client) OpenSession() Session {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn.sess
}

// ShortenStatusWait makes Status and OpenControl give up on the first status after d.
func ShortenStatusWait(d time.Duration) (restore func()) {
	w := statusWait
	statusWait = d
	return func() { statusWait = w }
}

// ShortenControlWaits makes the control commands give up on a confirmation after d.
func ShortenControlWaits(d time.Duration) (restore func()) {
	r, p, m := recordConfirm, photoConfirm, modeConfirm
	recordConfirm, photoConfirm, modeConfirm = d, d, d
	return func() { recordConfirm, photoConfirm, modeConfirm = r, p, m }
}

// ShortenResumeWaits shortens how long a reopened control link waits for the camera
// to leave playback mode, and the pause between attempts to reopen it.
func ShortenResumeWaits(playback, pause time.Duration) (restore func()) {
	p, r := playbackWait, reopenPause
	playbackWait, reopenPause = playback, pause
	return func() { playbackWait, reopenPause = p, r }
}

// ShortenCacheStat makes State look at the status cache files at once.
func ShortenCacheStat() (restore func()) {
	s := cacheStat
	cacheStat = 0
	return func() { cacheStat = s }
}
