package manifest

import (
	"encoding/binary"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// File is one media record.
type File struct {
	Path      string    // DCIM/DJI_001_OA5/DJI_20260724070214_0002_D_DOA5.MP4 (no extension if the record has none)
	Ext       string    // MP4, JPG, ... (upper case), "" if unknown
	ProxyExt  string    // LRF / LRV if the record lists a proxy
	Size      int64     // bytes, 0 = unknown
	Duration  int       // seconds, videos
	Handle    uint32    // camera handle; 0 = none. Only used as a page cursor, never to delete.
	CmdHandle uint32    // base + seq*step fitted over the list; the group-expand handle
	Candidate uint32    // handle at the fixed tag position, trusted only when the fit agrees
	MediaType int       // 0x00 still, 0x03 video, 0x04 panorama, -1 unknown
	Store     int       // 0 SD, 1 internal (from the query counter), -1 unknown
	MTime     time.Time // FAT/DOS time @ T−18, camera-local; zero if absent
	// Video format: the resolution code @ T−3 mapped to pixels ("" if unknown), and the
	// frame rate rounded to whole fps (0 if not found). Display only.
	Resolution string
	FPS        int
	// SizeHint is NOT used for decisions: a candidate u64 size for clips over 4 GiB,
	// whose u32 size is 0 (docs §5.5). pull logs it next to the HTTP size to verify it.
	SizeHint int64

	group int // list within one manifest (0, or 1 past the declared count)
}

// Name is the last path component.
func (f File) Name() string { return f.Path[strings.LastIndexByte(f.Path, '/')+1:] }

// Base is the media path without extension.
func (f File) Base() string { return strings.TrimSuffix(f.Path, "."+f.Ext) }

// ProxyPath is the proxy's path, "" if none.
func (f File) ProxyPath() string {
	if f.ProxyExt == "" {
		return ""
	}
	return f.Base() + "." + f.ProxyExt
}

// IsVideo by extension.
func (f File) IsVideo() bool { return videoExts[f.Ext] }

// GroupKey is the series base of `<base>_NNN.<ext>` (burst, interval, loop chapters),
// "" for a single file.
func (f File) GroupKey() string {
	if m := groupRe.FindStringSubmatch(f.Name()); m != nil {
		return m[1]
	}
	return ""
}

// SubIndex is the NNN of a series member, 0 otherwise.
func (f File) SubIndex() int {
	m := subRe.FindStringSubmatch(f.Name())
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

var (
	groupRe = regexp.MustCompile(`^(.+)_\d{3}\.\w+$`)
	subRe   = regexp.MustCompile(`_(\d{3})\.\w+$`)
	stampRe = regexp.MustCompile(`_(\d{14})_`)
	seqRe   = regexp.MustCompile(`_(\d{4})_D`)
)

// Taken is the capture time encoded in the name (`<prefix>_YYYYMMDDhhmmss_NNNN_…`), in
// the camera's local clock. ok is false when the name carries none.
func (f File) Taken() (time.Time, bool) {
	m := stampRe.FindStringSubmatch(f.Name())
	if m == nil {
		return time.Time{}, false
	}
	t, err := time.ParseInLocation("20060102150405", m[1], time.Local)
	return t, err == nil
}

// Seq is the 4-digit file number in the name, 0 if none.
func (f File) Seq() int {
	m := seqRe.FindStringSubmatch(f.Name())
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

var (
	videoExts = map[string]bool{"MP4": true, "MOV": true, "OSV": true, "INSV": true}
	photoExts = map[string]bool{"JPG": true, "JPEG": true, "DNG": true, "HEIC": true}
	proxyExts = map[string]bool{"LRF": true, "LRV": true, "XRF": true}
)

func u32(b []byte, i int) uint32 {
	if i < 0 || i+4 > len(b) {
		return 0
	}
	return binary.LittleEndian.Uint32(b[i:])
}

type field struct {
	pos, end int
	value    string
}

// pathField reads `1a <total> 00 00 00 <sub> <ascii total-6>` at i when the value is
// printable and starts with prefix.
func pathField(b []byte, i int, sub byte, prefix string) (field, bool) {
	if i+6 > len(b) || b[i] != 0x1A || b[i+2] != 0 || b[i+3] != 0 || b[i+4] != 0 || b[i+5] != sub {
		return field{}, false
	}
	n := int(b[i+1]) - 6
	if n < len(prefix) || i+6+n > len(b) {
		return field{}, false
	}
	s := string(b[i+6 : i+6+n])
	if !strings.HasPrefix(s, prefix) {
		return field{}, false
	}
	for j := 0; j < len(s); j++ {
		if s[j] < 0x20 || s[j] > 0x7E {
			return field{}, false
		}
	}
	return field{i, i + 6 + n, s}, true
}

// CountPaths counts distinct media paths.
func CountPaths(b []byte) int {
	seen := map[string]bool{}
	for i := 0; i < len(b); {
		if f, ok := pathField(b, i, 1, "DCIM/"); ok {
			seen[f.value] = true
			i = f.end
		} else {
			i++
		}
	}
	return len(seen)
}

// Decode reads every CompositePack record of a reassembled manifest, anchored on the
// media-path field; nothing depends on the filename prefix. Records are
// deduplicated by path, in manifest order; Store is set to store.
func Decode(b []byte, store int) []File {
	var medias []field
	for i := 0; i < len(b); {
		if f, ok := pathField(b, i, 1, "DCIM/"); ok {
			medias = append(medias, f)
			i = f.end
		} else {
			i++
		}
	}
	// Two lists back to back (SD then internal) when the leading count covers fewer records
	// than there are: the records past it are the second list.
	boundary := -1
	if d := Declared(b); d >= 1 && d < len(medias) {
		boundary = d
	}
	seen := map[string]bool{}
	var out []File
	for k, m := range medias {
		if seen[m.value] {
			continue
		}
		seen[m.value] = true
		lo, hi := 0, len(b)
		if k > 0 {
			lo = medias[k-1].end
		}
		if k+1 < len(medias) {
			hi = medias[k+1].pos
		}
		f := resolve(b, m.value, lo, hi, m.pos)
		f.Store = store
		if boundary > 0 && k >= boundary {
			f.group = 1
		}
		out = append(out, f)
	}
	return withFittedHandles(out)
}

// resolve builds one record from its media-path field at self, looking in [lo, hi).
func resolve(b []byte, mediaDir string, lo, hi, self int) File {
	base := mediaDir[strings.LastIndexByte(mediaDir, '/')+1:]

	// Extension: the `0d <len> <base>.<ext>` filename fields.
	ext, proxy := "", ""
	for n := lo; n < hi-2; n++ {
		if b[n] != 0x0D {
			continue
		}
		l := int(b[n+1])
		if l <= len(base) || n+2+l > len(b) {
			continue
		}
		v := string(b[n+2 : n+2+l])
		if len(v) > len(base)+1 && strings.HasPrefix(v, base) && v[len(base)] == '.' {
			e := strings.ToUpper(v[len(base)+1:])
			switch {
			case videoExts[e] || photoExts[e]:
				ext = e
			case proxyExts[e]:
				proxy = e
			}
		}
	}
	isVideo := videoExts[ext]

	// Handle marker `[03|00] [ff|fe] 19 06` at head+8, searched only up to this record's own
	// path so a photo cannot borrow the next record's marker.
	head := -1
	markerEnd := hi
	if self > lo && self <= hi {
		markerEnd = self
	}
	for m := lo; m < markerEnd-4; m++ {
		if (b[m] == 0x03 || b[m] == 0x00) && (b[m+1] == 0xFF || b[m+1] == 0xFE) &&
			b[m+2] == 0x19 && b[m+3] == 0x06 && m >= 8 {
			head = m - 8
			break
		}
	}
	tagAtFixed := self >= 9 && self <= len(b) && b[self-7] == 0x19 && b[self-6] == 0x06
	// Video with an unusual guard byte: the tag's fixed position.
	if head < 0 && isVideo && self >= 21 && tagAtFixed && b[self-9] == 0x03 {
		head = self - 17
	}

	// Photo size: u32 @ (19 06) − 14, at the fixed position first, else scanned.
	var photoSize int64
	if !isVideo {
		if self >= 21 && tagAtFixed {
			photoSize = int64(u32(b, self-7-14))
		}
		for q := lo; photoSize == 0 && q < markerEnd-3; q++ {
			if (b[q] == 0xFF || b[q] == 0xFE) && b[q+1] == 0x19 && b[q+2] == 0x06 {
				if mk := q + 1; mk >= 14 {
					photoSize = int64(u32(b, mk-14))
				}
				break
			}
		}
	}

	f := File{Path: mediaDir, Ext: ext, ProxyExt: proxy, MediaType: -1}
	if ext != "" {
		f.Path = mediaDir + "." + ext
	}
	if head >= 0 {
		f.Handle = u32(b, head)
	}
	// Video size u32 @ head−4 (= marker−12), photo from its own marker.
	if isVideo && head >= 4 {
		f.Size = int64(u32(b, head-4))
	} else if !isVideo {
		f.Size = photoSize
	}
	// Duration u16 @ head+4.
	if isVideo && head >= 0 && head+6 <= len(b) {
		f.Duration = int(binary.LittleEndian.Uint16(b[head+4:]))
	}
	if isVideo && head >= 0 && head+8 <= len(b) {
		f.Resolution = resolutions[b[head+7]]
		if f.FPS = frameRates[b[head+6]]; f.FPS == 0 {
			f.FPS = frameRate(b, head, hi)
		}
	}
	// T = offset of the `19 06` tag: at the fixed position, else head+10.
	tag := -1
	if tagAtFixed {
		tag = self - 7
	} else if head >= 0 && head+12 <= len(b) && b[head+10] == 0x19 && b[head+11] == 0x06 {
		tag = head + 10
	}
	if tag >= 18 {
		f.MTime = fatTime(u32(b, tag-18))
	}
	if isVideo && f.Size == 0 && head >= 0 {
		f.SizeHint = sizeHint(b, head, hi)
	}
	if tagAtFixed {
		f.MediaType = int(b[self-9])
		if self >= 17 {
			f.Candidate = u32(b, self-17)
		}
	}
	return f
}

// withFittedHandles fits handle = base + seq*step over the records that expose a handle
// and uses it to (a) promote a fixed-position candidate the fit agrees with and (b) drop
// a scanned handle the fit contradicts. Handles here are page cursors only.
func withFittedHandles(files []File) []File {
	out := append([]File(nil), files...)
	for g := 0; g <= 1; g++ {
		var idx []int
		for i, f := range out {
			if f.group == g {
				idx = append(idx, i)
			}
		}
		fitGroup(out, idx)
	}
	return out
}

func fitGroup(all []File, idx []int) {
	files := make([]File, len(idx))
	for k, i := range idx {
		files[k] = all[i]
	}
	type pt struct{ seq, h int64 }
	var pts []pt
	seen := map[int64]bool{}
	for _, f := range files {
		if s := int64(f.Seq()); f.Handle != 0 && s > 0 && !seen[s] {
			seen[s] = true
			pts = append(pts, pt{s, int64(f.Handle)})
		}
	}
	if len(pts) < 2 {
		return
	}
	sort.SliceStable(pts, func(a, b int) bool { return pts[a].seq < pts[b].seq })
	mode := func(vals []int64) (int64, bool) {
		cnt := map[int64]int{}
		best, bestN := int64(0), 0
		for _, v := range vals { // first value reaching the highest count wins, as maxByOrNull
			cnt[v]++
		}
		for _, v := range vals {
			if cnt[v] > bestN {
				best, bestN = v, cnt[v]
			}
		}
		return best, bestN > 0
	}
	var steps []int64
	for i := 1; i < len(pts); i++ {
		if d := (pts[i].h - pts[i-1].h) / (pts[i].seq - pts[i-1].seq); d > 0 {
			steps = append(steps, d)
		}
	}
	step, ok := mode(steps)
	if !ok {
		return
	}
	var bases []int64
	for _, p := range pts {
		bases = append(bases, p.h-p.seq*step)
	}
	base, _ := mode(bases)
	for k, f := range files {
		s := int64(f.Seq())
		if s <= 0 {
			continue
		}
		fitted := base + s*step
		all[idx[k]].CmdHandle = uint32(fitted)
		switch {
		case f.Handle == 0 && f.Candidate != 0 && int64(f.Candidate) == fitted:
			all[idx[k]].Handle = f.Candidate
		case f.Handle != 0 && int64(f.Handle) != fitted:
			all[idx[k]].Handle = 0
		}
	}
}

// fatTime decodes a FAT/DOS date-time (high 16 bits date, low 16 time, 2 s resolution).
func fatTime(v uint32) time.Time {
	d, t := v>>16, v&0xFFFF
	y, mo, day := int(d>>9)+1980, time.Month((d>>5)&15), int(d&31)
	h, mi, sec := int(t>>11), int((t>>5)&63), int(t&31)*2
	if mo < 1 || mo > 12 || day < 1 || day > 31 || h > 23 || mi > 59 || sec > 59 {
		return time.Time{}
	}
	return time.Date(y, mo, day, h, mi, sec, 0, time.Local)
}

// sizeHint looks for the `14 <u64-LE>` field seen only in the A5P's >4 GiB records
// (docs §5.5). Confirmed on the A5P, but only reported: sizes come from HTTP.
func sizeHint(b []byte, lo, hi int) int64 {
	for i := lo; i+9 <= hi && i+9 <= len(b); i++ {
		if b[i] != 0x14 {
			continue
		}
		if v := binary.LittleEndian.Uint64(b[i+1:]); v >= 1<<32 && v < 1<<42 {
			return int64(v)
		}
	}
	return 0
}

// resolutions maps the video resolution code (u8 @ T−3) to pixels.
var resolutions = map[byte]string{
	0x0A: "1920x1080", 0x0C: "1920x1440", 0x10: "3840x2160", 0x2D: "2688x1512",
	0x42: "1080x1920", 0x43: "1512x2688", 0x5F: "2688x2016", 0x67: "3840x2880",
	0x69: "1080x1080", 0x6A: "2160x2160", 0x6B: "3072x3072", 0x6C: "1728x3072",
	0x7D: "3840x3840",
}

// frameRates maps the frame-rate code (u8 @ T−4) to whole fps; 29.97 and 119.88 round
// to 30 and 120. 02, 03 and 06 agree with the rational in other models' records; 03, 05,
// 07 and 0a were checked on the Action 5 Pro against the downloaded files.
var frameRates = map[byte]int{0x02: 25, 0x03: 30, 0x05: 50, 0x06: 60, 0x07: 120, 0x0A: 100}

// standardRates are the frame rates frameRate accepts.
var standardRates = map[int]bool{24: true, 25: true, 30: true, 48: true, 50: true, 60: true,
	100: true, 120: true, 200: true, 240: true}

// frameRate is the fallback for an unknown code: a rational u32 num / u32 den with den
// 1000 or 1001 (25000/1000 = 25, 30000/1001 = 29.97) in b[lo:hi], the last one that
// rounds to a standard rate. Other models store one; in Action 5 Pro records the scan
// also hits unrelated bytes (138 "fps" for a 50 fps clip), hence the code first. 0 if
// there is none.
func frameRate(b []byte, lo, hi int) int {
	fps := 0
	for i := max(lo, 0); i+8 <= min(hi, len(b)); i++ {
		den := u32(b, i+4)
		if den != 1000 && den != 1001 {
			continue
		}
		if r := int(float64(u32(b, i))/float64(den) + 0.5); standardRates[r] {
			fps = r
		}
	}
	return fps
}
