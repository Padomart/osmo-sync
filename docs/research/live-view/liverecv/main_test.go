package main

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/internal/datalink"
)

// TestRecorder feeds synthetic datagrams through the recorder and checks the files.
// LIVERECV_KEEP=<dir> keeps them there (to try stream_probe.py on capture.pcap).
func TestRecorder(t *testing.T) {
	dir := t.TempDir()
	if d := os.Getenv("LIVERECV_KEEP"); d != "" {
		dir = d
	}
	r, err := newRecorder(dir, datalink.HeaderLen, false)
	if err != nil {
		t.Fatal(err)
	}
	r.local, r.port = []byte{192, 168, 2, 20}, 9004
	t0 := time.Now()
	es := []byte{0, 0, 0, 1, 0x67, 0x64, 0, 0x28, 0, 0, 0, 1, 0x68, 0xee, 0, 0, 0, 1, 0x65}
	for i := 0; i < 300; i++ {
		raw := datalink.UDPHeader(typeStream, 1464, 0x4242, uint16(i))
		body := make([]byte, 1464)
		if i%100 == 0 {
			copy(body, es)
		}
		r.datagram(datalink.Datagram{At: t0.Add(time.Duration(i) * 10 * time.Millisecond), Raw: append(raw, body...)})
	}
	status := datalink.UDPHeader(datalink.TypeData, 26, 0x4242, 0)
	r.datagram(datalink.Datagram{At: t0, Raw: append(status, make([]byte, 26)...)})
	r.summary(dir)
	r.close()

	if r.n != 300 || r.types[typeStream] != 300 || r.types[datalink.TypeData] != 1 {
		t.Fatalf("counted %d stream, types %v", r.n, r.types)
	}
	if len(r.perSec) != 3 || r.perSec[0] != 100*1472 {
		t.Fatalf("per second: %v", r.perSec)
	}
	if got := r.seqs[1]; got != 299 {
		t.Fatalf("seq steps: %v", r.seqs)
	}
	bin, _ := os.ReadFile(filepath.Join(dir, "stream.bin"))
	if len(bin) != 300*1464 || bin[4] != 0x67 {
		t.Fatalf("stream.bin: %d bytes, %x", len(bin), bin[:8])
	}
	pc, _ := os.ReadFile(filepath.Join(dir, "capture.pcap"))
	if binary.LittleEndian.Uint32(pc) != 0xa1b2c3d4 || len(pc) != 24+301*16+300*(42+1472)+(42+34) {
		t.Fatalf("capture.pcap: %d bytes", len(pc))
	}
}

// frag builds a 0x02 datagram carrying fragment index/count of frame id.
func frag(seq uint16, id uint8, index, count int, data []byte) []byte {
	fh := make([]byte, 12)
	binary.LittleEndian.PutUint16(fh[2:], seq)
	fh[8] = id
	binary.LittleEndian.PutUint16(fh[9:], uint16(count)|uint16(index)<<7|3<<13)
	raw := datalink.UDPHeader(typeStream, len(fh)+len(data), 0x4242, seq)
	return append(append(raw, fh...), data...)
}

// media puts the 16-byte media header (docs/PROTOCOL.md §4.10) before an access unit.
func media(ts uint32, au ...byte) []byte {
	h := []byte{0, 0, 1, 0xff, 0, 0, 0, 0, 0x90, 0x11, 0xa6, 0, 0, 0, 0, 0}
	binary.LittleEndian.PutUint32(h[4:], uint32(len(au)))
	binary.LittleEndian.PutUint32(h[12:], ts)
	return append(h, au...)
}

// TestReassembly: a complete frame, one missing a fragment (dropped when the next
// frame starts), and one whose fragments arrive out of order (not decodable: the
// frame before it was lost).
func TestReassembly(t *testing.T) {
	dir := t.TempDir()
	r, err := newRecorder(dir, datalink.HeaderLen, false)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	idr := []byte{0, 0, 0, 1, 0x67, 0x64, 0, 0, 0, 1, 0x65, 0x88, 1, 2, 3}
	p := []byte{0, 0, 0, 1, 0x41, 0x9a, 9}
	f5, f7 := media(0, idr...), media(67, p...)
	for i, raw := range [][]byte{
		frag(0, 5, 0, 3, f5[:10]), frag(8, 5, 1, 3, f5[10:20]), frag(16, 5, 2, 3, f5[20:]),
		frag(24, 6, 0, 2, media(33, p...)[:10]), // index 1 lost
		frag(40, 7, 1, 2, f7[10:]), frag(32, 7, 0, 2, f7[:10]),
	} {
		r.datagram(datalink.Datagram{At: t0.Add(time.Duration(i) * time.Millisecond), Raw: raw})
	}
	r.summary(dir)
	r.close()
	if r.nFrames != 2 || r.asm.Lost != 1 || r.nIDR != 1 {
		t.Fatalf("frames %d, lost %d, idr %d", r.nFrames, r.asm.Lost, r.nIDR)
	}
	es, _ := os.ReadFile(filepath.Join(dir, "stream.h264"))
	want := append(append([]byte{}, idr...), p...)
	if string(es) != string(want) {
		t.Fatalf("stream.h264 % x, want % x", es, want)
	}
	csv, _ := os.ReadFile(filepath.Join(dir, "frames.csv"))
	if n := len(strings.Split(strings.TrimSpace(string(csv)), "\n")); n != 3 || !strings.Contains(string(csv), ",5,3,31,") ||
		!strings.Contains(string(csv), ",0,true\n") || !strings.Contains(string(csv), ",67,false\n") {
		t.Fatalf("frames.csv:\n%s", csv)
	}
}

// TestPhases: frames and datagrams are counted in the phase they arrive in.
func TestPhases(t *testing.T) {
	dir := t.TempDir()
	r, err := newRecorder(dir, datalink.HeaderLen, false)
	if err != nil {
		t.Fatal(err)
	}
	p := media(0, 0, 0, 0, 1, 0x41, 0x9a)
	r.mark("a")
	r.datagram(datalink.Datagram{At: time.Now(), Raw: frag(0, 1, 0, 1, p)})
	r.datagram(datalink.Datagram{At: time.Now(), Raw: frag(8, 2, 0, 1, p)})
	r.mark("b")
	r.datagram(datalink.Datagram{At: time.Now(), Raw: frag(16, 3, 0, 1, p)})
	r.datagram(datalink.Datagram{At: time.Now(), Raw: append(datalink.UDPHeader(datalink.TypeData, 26, 1, 0), make([]byte, 26)...)})
	r.summary(dir)
	r.close()
	if len(r.phases) != 2 || r.phases[0].frames != 2 || r.phases[1].frames != 1 || r.phases[1].status != 1 {
		t.Fatalf("%+v %+v", r.phases[0], r.phases[1])
	}
}
