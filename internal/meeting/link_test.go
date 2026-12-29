package meeting

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"testing"
	"time"
)

// At Pion's virtual socket, keep both tracks in sequence across a burst.
// ICE still precedes the voice packets and identical repeats are skipped.
func TestLinkBacklog(t *testing.T) {
	l := newRoomLink(true, nil)
	defer l.Close()
	_ = l.SetReadDeadline(time.Now().Add(time.Second))
	video := make([][]byte, 128)
	for i := range video {
		video[i] = sampleSpeech(i)
		video[i][1] = videoPT
		l.writeIncoming(video[i])
	}
	ice := []byte{0, 1, 0, 0}
	l.writeIncoming(ice)
	for i := range 3 {
		l.writeIncoming(sampleSpeech(i))
		l.writeIncoming(sampleSpeech(i))
	}
	var buf [1500]byte
	next := func(want []byte) {
		t.Helper()
		n, addr, err := l.ReadFrom(buf[:])
		if err != nil || addr != l.remote || !bytes.Equal(buf[:n], want) {
			t.Fatalf("got %x, %v, want %x", buf[:min(4, n)], err, want[:4])
		}
	}
	next(ice)
	for i := range 3 {
		next(sampleSpeech(i))
	}
	for _, p := range video {
		next(p)
	}
	if l.incoming.Count() != 0 {
		t.Fatal("duplicate or unconsumed packet")
	}
}

func TestLinkReader(t *testing.T) {
	l := newRoomLink(true, nil)
	read := func(want error) {
		t.Helper()
		var buf [4]byte
		_, _, err := l.ReadFrom(buf[:])
		if !errors.Is(err, want) {
			t.Fatalf("got %v, want %v", err, want)
		}
	}
	l.writeIncoming(sampleSpeech(0))
	_ = l.SetReadDeadline(time.Now().Add(-time.Millisecond))
	read(os.ErrDeadlineExceeded)
	_ = l.SetReadDeadline(time.Time{})
	read(io.ErrShortBuffer)
	done := make(chan error, 1)
	go func() { _, _, err := l.ReadFrom(nil); done <- err }()
	_ = l.Close()
	_ = l.Close()
	select {
	case err := <-done:
		if !errors.Is(err, io.EOF) {
			t.Fatalf("close returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("blocked after close")
	}
}

func BenchmarkLinkBurst(b *testing.B) {
	l := newRoomLink(true, nil)
	defer l.Close()
	video := make([][]byte, 128)
	for i := range video {
		p := make([]byte, 1240)
		p[0], p[1] = 0x80, videoPT
		binary.BigEndian.PutUint16(p[2:], uint16(i))
		video[i] = p
	}
	voice := [2][]byte{sampleSpeech(0), sampleSpeech(1)}
	var buf [1500]byte
	var ahead, iterations int
	b.ReportAllocs()
	for b.Loop() {
		for _, p := range video {
			l.writeIncoming(p)
		}
		l.writeIncoming(voice[iterations%2])
		for i := range len(video) + 1 {
			n, _, err := l.ReadFrom(buf[:])
			if err != nil {
				b.Fatal(err)
			}
			if audioRTP(buf[:n]) {
				ahead += i
			}
		}
		iterations++
	}
	b.ReportMetric(float64(ahead)/float64(iterations), "video-before-speech")
}
