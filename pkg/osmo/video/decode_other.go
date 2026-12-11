//go:build !darwin || !cgo

package video

func newDecoder() (Decoder, error) { return nil, ErrNoDecoder }
