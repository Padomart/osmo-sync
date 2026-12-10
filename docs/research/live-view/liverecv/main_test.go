package main

import (
	"encoding/binary"
	"os"
	"path/filepath"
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
