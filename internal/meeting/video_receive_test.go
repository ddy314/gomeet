package meeting

import (
	"bytes"
	"testing"

	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
)

func fragmentedKey(size int) ([]byte, []*rtp.Packet) {
	unit := []byte{0, 0, 0, 1, 0x67, 1, 0, 0, 0, 1, 0x68, 2, 0, 0, 0, 1, 0x65}
	unit = append(unit, bytes.Repeat([]byte{0x77}, size)...)
	p := rtp.NewPacketizer(videoMTU, videoPT, 1, &codecs.H264Payloader{}, rtp.NewFixedSequencer(65534), 90000)
	return unit, p.Packetize(unit, 1500)
}

func TestFragmentedKey(t *testing.T) {
	want, packets := fragmentedKey(16 << 10)
	var a accessUnit
	var got []byte
	for _, p := range packets {
		var bad bool
		got, bad = a.add(p)
		if bad {
			t.Fatal("valid FU-A rejected across sequence wrap")
		}
	}
	if !bytes.Equal(got, want) || !keyUnit(got) {
		t.Fatal("lost SPS, PPS or IDR")
	}
	for i, packet := range packets {
		if i == len(packets)-1 {
			break
		}
		// Start a fresh assembly immediately after the gap, as readVideo
		// does. Even a surviving IDR tail must not re-open the decoder.
		a = accessUnit{}
		for _, p := range packets[i+1:] {
			if data, _ := a.add(p); keyUnit(data) {
				t.Fatalf("accepted corrupt IDR after losing sequence %d", packet.SequenceNumber)
			}
		}
	}
	a = accessUnit{}
	first := *packets[1]
	first.Marker = true
	if data, bad := a.add(&first); !bad || len(data) != 0 {
		t.Fatal("accepted incomplete FU-A at marker")
	}
}

func BenchmarkVideoAssembly(b *testing.B) {
	unit, packets := fragmentedKey(128 << 10)
	b.ReportAllocs()
	b.SetBytes(int64(len(unit)))
	var a accessUnit
	for b.Loop() {
		for _, p := range packets {
			data, bad := a.add(p)
			if bad || p.Marker && len(data) != len(unit) {
				b.Fatal("invalid access unit")
			}
		}
	}
}
