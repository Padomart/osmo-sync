// Package h264 reads the parts of an H.264 Annex B stream the live view needs: NAL
// units, keyframes, the picture size, and the cleanup that makes the camera's preview
// a standard stream (docs/PROTOCOL.md §4.10).
package h264

// NAL unit types used here.
const (
	TypeSlice = 1 // non-IDR slice
	TypeIDR   = 5 // IDR slice
	TypeSEI   = 6
	TypeSPS   = 7
	TypePPS   = 8
	TypeAUD   = 9 // access-unit delimiter
)

// NALs splits an Annex B access unit into its NAL units, each from its header byte
// to the byte before the next start code (trailing zeros dropped). Bytes before the
// first start code are ignored.
func NALs(au []byte) [][]byte {
	var starts []int // index of the first byte after each 00 00 01
	for i := 0; i+2 < len(au); i++ {
		if au[i] == 0 && au[i+1] == 0 && au[i+2] == 1 {
			starts = append(starts, i+3)
			i += 2
		}
	}
	out := make([][]byte, 0, len(starts))
	for k, s := range starts {
		e := len(au)
		if k+1 < len(starts) {
			e = starts[k+1] - 3
		}
		for e > s && au[e-1] == 0 { // trailing zeros belong to the next start code
			e--
		}
		if s < e {
			out = append(out, au[s:e])
		}
	}
	return out
}

// Type is a NAL unit's type, or -1 if its forbidden bit is set (the camera's own
// metadata units have header byte 0xff) or it is empty.
func Type(nal []byte) int {
	if len(nal) == 0 || nal[0]&0x80 != 0 {
		return -1
	}
	return int(nal[0] & 0x1f)
}

// Keyframe reports whether au contains an IDR slice.
func Keyframe(au []byte) bool {
	for _, n := range NALs(au) {
		if Type(n) == TypeIDR {
			return true
		}
	}
	return false
}

// Decodable returns the NAL units of au a decoder needs, in order: parameter sets and
// slices, plus any other standard unit except SEI and access-unit delimiters. The
// camera's SEI names a parameter set it never sends and its delimiter comes after
// the slice, so decoders reject or warn about both; units with the forbidden bit set
// are not H.264 at all.
func Decodable(au []byte) [][]byte {
	nals := NALs(au)
	out := nals[:0:0]
	for _, n := range nals {
		switch t := Type(n); {
		case t < 0, t == TypeSEI, t == TypeAUD:
		default:
			out = append(out, n)
		}
	}
	return out
}

// Clean is Decodable as one Annex B access unit with 4-byte start codes, the form a
// player such as ffplay reads from a pipe.
func Clean(au []byte) []byte {
	out := make([]byte, 0, len(au)+16)
	for _, n := range Decodable(au) {
		out = append(out, 0, 0, 0, 1)
		out = append(out, n...)
	}
	return out
}

// Find returns the first NAL unit of type t in au, nil if none.
func Find(au []byte, t int) []byte {
	for _, n := range NALs(au) {
		if Type(n) == t {
			return n
		}
	}
	return nil
}

// PictureSize reads the picture size from an SPS NAL unit (header byte included). It
// handles what the camera sends (no scaling matrices, picture order count type 0 to
// 2) and reports !ok otherwise.
func PictureSize(sps []byte) (w, h int, ok bool) {
	if Type(sps) != TypeSPS {
		return 0, 0, false
	}
	r := &bits{b: unescape(sps[1:])}
	profile := r.n(8)
	r.n(16) // constraint flags, level
	r.ue()  // seq_parameter_set_id
	if profile == 100 || profile == 110 || profile == 122 || profile == 244 || profile == 44 ||
		profile == 83 || profile == 86 || profile == 118 || profile == 128 || profile == 138 ||
		profile == 139 || profile == 134 || profile == 135 {
		chroma := r.ue()
		if chroma == 3 {
			r.n(1)
		}
		r.ue() // bit depth luma
		r.ue() // bit depth chroma
		r.n(1)
		if r.n(1) == 1 { // scaling matrices: not sent by the camera
			return 0, 0, false
		}
	}
	r.ue() // log2_max_frame_num
	switch r.ue() {
	case 0:
		r.ue()
	case 1:
		r.n(1)
		r.se()
		r.se()
		for range r.ue() {
			r.se()
		}
	}
	r.ue() // max_num_ref_frames
	r.n(1) // gaps allowed
	mbW := r.ue() + 1
	mapH := r.ue() + 1
	frameMbsOnly := r.n(1)
	if frameMbsOnly == 0 {
		r.n(1)
	}
	r.n(1) // direct_8x8_inference
	w, h = mbW*16, mapH*16*(2-frameMbsOnly)
	if r.n(1) == 1 { // cropping, in 4:2:0 units of 2 pixels
		l, rt, t, b := r.ue(), r.ue(), r.ue(), r.ue()
		w -= 2 * (l + rt)
		h -= 2 * (2 - frameMbsOnly) * (t + b)
	}
	if r.bad || w <= 0 || h <= 0 || w > 8192 || h > 8192 {
		return 0, 0, false
	}
	return w, h, true
}

func unescape(b []byte) []byte {
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); i++ {
		if i >= 2 && b[i] == 3 && b[i-1] == 0 && b[i-2] == 0 {
			continue
		}
		out = append(out, b[i])
	}
	return out
}

type bits struct {
	b   []byte
	pos int
	bad bool
}

func (r *bits) n(k int) int {
	v := 0
	for range k {
		if r.pos >= len(r.b)*8 {
			r.bad = true
			return 0
		}
		v = v<<1 | int(r.b[r.pos/8]>>(7-r.pos%8))&1
		r.pos++
	}
	return v
}

func (r *bits) ue() int {
	z := 0
	for r.n(1) == 0 {
		if r.bad || z > 31 {
			r.bad = true
			return 0
		}
		z++
	}
	return 1<<z - 1 + r.n(z)
}

func (r *bits) se() int {
	v := r.ue()
	if v&1 == 1 {
		return (v + 1) / 2
	}
	return -v / 2
}
