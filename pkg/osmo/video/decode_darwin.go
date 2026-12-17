//go:build darwin && cgo

package video

/*
#cgo LDFLAGS: -framework VideoToolbox -framework CoreMedia -framework CoreVideo -framework CoreFoundation
#include <stdlib.h>
#include <string.h>
#include <VideoToolbox/VideoToolbox.h>

typedef struct {
	VTDecompressionSessionRef session;
	CMVideoFormatDescriptionRef format;
	CVImageBufferRef image; // the last decoded picture, retained
	OSStatus status;        // of the last callback
} vtdec;

static void vt_callback(void *refcon, void *frameRefcon, OSStatus status, VTDecodeInfoFlags flags,
		CVImageBufferRef image, CMTime pts, CMTime dur) {
	vtdec *d = (vtdec *)refcon;
	d->status = status;
	if (d->image) {
		CFRelease(d->image);
		d->image = NULL;
	}
	if (status == noErr && image) {
		d->image = (CVImageBufferRef)CFRetain(image);
	}
}

static void vt_teardown(vtdec *d) {
	if (d->session) {
		VTDecompressionSessionInvalidate(d->session);
		CFRelease(d->session);
		d->session = NULL;
	}
	if (d->format) {
		CFRelease(d->format);
		d->format = NULL;
	}
	if (d->image) {
		CFRelease(d->image);
		d->image = NULL;
	}
}

static OSStatus vt_setup(vtdec *d, const uint8_t *sps, size_t spsLen, const uint8_t *pps, size_t ppsLen) {
	vt_teardown(d);
	const uint8_t *sets[2] = {sps, pps};
	const size_t sizes[2] = {spsLen, ppsLen};
	OSStatus st = CMVideoFormatDescriptionCreateFromH264ParameterSets(kCFAllocatorDefault, 2, sets, sizes, 4, &d->format);
	if (st != noErr) {
		return st;
	}
	int32_t pixfmt = kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange;
	CFNumberRef num = CFNumberCreate(NULL, kCFNumberSInt32Type, &pixfmt);
	const void *keys[] = {kCVPixelBufferPixelFormatTypeKey};
	const void *vals[] = {num};
	CFDictionaryRef attrs = CFDictionaryCreate(NULL, keys, vals, 1, &kCFTypeDictionaryKeyCallBacks,
		&kCFTypeDictionaryValueCallBacks);
	CFRelease(num);
	VTDecompressionOutputCallbackRecord cb = {vt_callback, d};
	st = VTDecompressionSessionCreate(NULL, d->format, NULL, attrs, &cb, &d->session);
	CFRelease(attrs);
	return st;
}

// vt_decode decodes one access unit in AVCC form (4-byte lengths); avcc is C memory.
static OSStatus vt_decode(vtdec *d, void *avcc, size_t len) {
	CMBlockBufferRef block = NULL;
	OSStatus st = CMBlockBufferCreateWithMemoryBlock(NULL, avcc, len, kCFAllocatorNull, NULL, 0, len, 0, &block);
	if (st != noErr) {
		return st;
	}
	CMSampleBufferRef sample = NULL;
	const size_t sizes[1] = {len};
	st = CMSampleBufferCreateReady(NULL, block, d->format, 1, 0, NULL, 1, sizes, &sample);
	if (st != noErr) {
		CFRelease(block);
		return st;
	}
	d->status = noErr;
	if (d->image) { // so that a frame the decoder drops never returns the previous picture
		CFRelease(d->image);
		d->image = NULL;
	}
	VTDecodeInfoFlags info = 0;
	st = VTDecompressionSessionDecodeFrame(d->session, sample, 0, NULL, &info);
	if (st == noErr) {
		VTDecompressionSessionWaitForAsynchronousFrames(d->session);
	}
	CFRelease(sample);
	CFRelease(block);
	if (st != noErr) {
		return st;
	}
	return d->status;
}

// vt_copy copies the last picture's two NV12 planes into y and uv (allocated by
// the caller with vt_size), tightly packed rows of the given strides.
static int vt_size(vtdec *d, int *w, int *h, size_t *ys, size_t *uvs) {
	if (!d->image || CVPixelBufferGetPlaneCount(d->image) != 2) {
		return 0;
	}
	*w = (int)CVPixelBufferGetWidth(d->image);
	*h = (int)CVPixelBufferGetHeight(d->image);
	*ys = CVPixelBufferGetBytesPerRowOfPlane(d->image, 0);
	*uvs = CVPixelBufferGetBytesPerRowOfPlane(d->image, 1);
	return 1;
}

static int vt_copy(vtdec *d, uint8_t *y, uint8_t *uv) {
	if (!d->image || CVPixelBufferLockBaseAddress(d->image, kCVPixelBufferLock_ReadOnly) != kCVReturnSuccess) {
		return 0;
	}
	size_t h0 = CVPixelBufferGetHeightOfPlane(d->image, 0), h1 = CVPixelBufferGetHeightOfPlane(d->image, 1);
	memcpy(y, CVPixelBufferGetBaseAddressOfPlane(d->image, 0), CVPixelBufferGetBytesPerRowOfPlane(d->image, 0) * h0);
	memcpy(uv, CVPixelBufferGetBaseAddressOfPlane(d->image, 1), CVPixelBufferGetBytesPerRowOfPlane(d->image, 1) * h1);
	CVPixelBufferUnlockBaseAddress(d->image, kCVPixelBufferLock_ReadOnly);
	return 1;
}
*/
import "C"

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"github.com/Padomart/osmo-sync/internal/h264"
	"github.com/Padomart/osmo-sync/pkg/osmo"
)

// vtDecoder decodes with a VideoToolbox decompression session, set up from the
// first keyframe's SPS and PPS and set up again when they change.
type vtDecoder struct {
	mu       sync.Mutex
	d        *C.vtdec // C memory
	sps, pps []byte
	avcc     []byte // reused for each frame
	ready    bool
	latest   Picture
	have     bool
	closed   bool
}

func newDecoder() (Decoder, error) {
	d := (*C.vtdec)(C.calloc(1, C.size_t(unsafe.Sizeof(C.vtdec{}))))
	if d == nil {
		return nil, errors.New("video: out of memory")
	}
	return &vtDecoder{d: d}, nil
}

func (v *vtDecoder) Decode(f osmo.Frame) (Picture, bool, error) {
	var pic Picture
	ok, err := v.DecodeInto(f, &pic)
	return pic, ok, err
}

func (v *vtDecoder) DecodeInto(f osmo.Frame, dst *Picture) (bool, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return false, errors.New("video: decoder closed")
	}
	var sps, pps []byte
	avcc := v.avcc[:0]
	for _, n := range h264.NALs(f.AU) {
		switch h264.Type(n) {
		case h264.TypeSPS:
			sps = n
		case h264.TypePPS:
			pps = n
		case h264.TypeSlice, h264.TypeIDR:
			avcc = binary.BigEndian.AppendUint32(avcc, uint32(len(n)))
			avcc = append(avcc, n...)
		}
	}
	v.avcc = avcc
	if sps != nil && pps != nil && (!v.ready || !bytes.Equal(sps, v.sps) || !bytes.Equal(pps, v.pps)) {
		if err := v.setup(sps, pps); err != nil {
			return false, err
		}
	}
	if !v.ready || len(avcc) == 0 {
		return false, nil // waiting for a keyframe
	}
	buf := C.CBytes(avcc)
	st := C.vt_decode(v.d, buf, C.size_t(len(avcc)))
	C.free(buf)
	if st != 0 {
		v.ready = false // set up again from the next keyframe
		return false, fmt.Errorf("video: VideoToolbox could not decode the frame (status %d)", int32(st))
	}
	var w, h C.int
	var ys, uvs C.size_t
	if C.vt_size(v.d, &w, &h, &ys, &uvs) == 0 {
		return false, nil // decoded nothing to show
	}
	y := plane(dst.Planes[0], int(ys)*int(h))
	uv := plane(dst.Planes[1], int(uvs)*((int(h)+1)/2))
	if C.vt_copy(v.d, (*C.uint8_t)(unsafe.Pointer(&y[0])), (*C.uint8_t)(unsafe.Pointer(&uv[0]))) == 0 {
		return false, errors.New("video: could not read the decoded picture")
	}
	*dst = Picture{Width: int(w), Height: int(h), Format: NV12, Planes: [3][]byte{y, uv}, Strides: [3]int{int(ys), int(uvs)},
		Seq: f.Seq, Timestamp: f.Timestamp, Arrived: f.Arrived}
	v.latest, v.have = *dst, true
	return true, nil
}

// plane is b resliced to n bytes if it can hold them, else a new one.
func plane(b []byte, n int) []byte {
	if cap(b) >= n {
		return b[:n]
	}
	return make([]byte, n)
}

func (v *vtDecoder) setup(sps, pps []byte) error {
	v.ready = false
	cs, cp := C.CBytes(sps), C.CBytes(pps)
	defer C.free(cs)
	defer C.free(cp)
	if st := C.vt_setup(v.d, (*C.uint8_t)(cs), C.size_t(len(sps)), (*C.uint8_t)(cp), C.size_t(len(pps))); st != 0 {
		return fmt.Errorf("video: VideoToolbox could not set up the decoder (status %d)", int32(st))
	}
	v.sps, v.pps, v.ready = append([]byte(nil), sps...), append([]byte(nil), pps...), true
	return nil
}

func (v *vtDecoder) Latest() (Picture, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.latest, v.have
}

func (v *vtDecoder) Close() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.closed {
		v.closed = true
		C.vt_teardown(v.d)
		C.free(unsafe.Pointer(v.d))
		v.d = nil
	}
	return nil
}
