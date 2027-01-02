package meeting

import (
	"testing"
	"time"

	"github.com/ddy314/gomeet/internal/relay"
	"github.com/ddy314/gomeet/internal/vcodec"
	"golang.org/x/time/rate"
)

func TestLinkReport(t *testing.T) {
	a, pa := repairRoom()
	b, pb := repairRoom()
	a.peers = map[string]*peer{"viewer": pa}
	b.peers = map[string]*peer{"presenter": pb}
	a.sources[screen] = &publisher{kind: screen, stats: ScreenStats{FPS: 60, Kbps: 5000, BlockMS: 28}}
	b.sources[screen] = nil
	pa.video[screen].Store(nil)
	pic := pb.video[screen].Load()
	start := videoEpoch.Add((1<<32 - 540) * time.Millisecond)
	// A legacy peer must not receive the extra message.
	a.sampleLinks(start)
	if len(a.media) != 0 {
		t.Fatal("sent an unnegotiated measurement")
	}
	pa.diagnostics.enabled = true
	pb.diagnostics.enabled = true
	b.sampleLinks(start)
	<-b.media
	const stamp = 0xfedc1234
	a.video[screen].sent[30].Store(mark(stamp, start.Add(500*time.Millisecond)))
	pic.meter.marker.Store(mark(stamp, start.Add(563*time.Millisecond)))
	pic.meter.frames.Add(57)
	pic.meter.peak.Store(112)
	b.sampleLinks(start.Add(time.Second))
	report := (<-b.media).Packet
	if len(report) != 26 {
		t.Fatalf("legacy report length %d", len(report))
	}
	for n := range len(report) {
		a.receiveStats(pa, report[:n], start)
	}
	if pa.diagnostics.stats.Remote {
		t.Fatal("short report accepted")
	}
	a.receiveStats(pa, report, start.Add(1025*time.Millisecond))
	st := pa.diagnostics.stats
	if st.FrameRTT != 88 || st.ReceiveFPS != 57 || st.GapMS != 112 {
		t.Fatal(st)
	}
	a.sources[screen].frames.Add(66)
	a.sources[screen].blocked.Store(28)
	pa.net.screenPace.Store(int64(284 * time.Millisecond))
	pa.net.screenWrite.Store(int64(5 * time.Millisecond))
	pa.diagnostics.expired = 2
	a.sampleLinks(start.Add(1100 * time.Millisecond))
	if s := pa.diagnostics.stats; s.PaceMS != 284 || s.WriteMS != 5 || s.Expired != 2 {
		t.Fatal(s)
	}
	a.receiveStats(pa, report, start.Add(2*time.Second))
	if pa.diagnostics.stats.FrameRTT != 0 {
		t.Fatal("repeated marker reported as fresh")
	}
	b.receiveStats(pb, (<-a.media).Packet, start.Add(1120*time.Millisecond))
	if st := pb.diagnostics.stats; st.FrameRTT != 88 || st.SendFPS != 60 || st.BlockMS != 28 {
		t.Fatal(st)
	}
	a.sampleLinks(start.Add(7 * time.Second))
	if st := pa.diagnostics.stats; st.Remote || st.ReceiveFPS != 0 || st.FrameRTT != 0 {
		t.Fatal("stale report", st)
	}
	a.sources[screen] = nil
	a.sampleLinks(start.Add(8 * time.Second))
	if pa.diagnostics.stats != (LinkStats{}) {
		t.Fatal("stats survived stop")
	}
}

func TestDesktopBurstBounds(t *testing.T) {
	r, _ := repairRoom()
	r.sources[screen] = &publisher{kind: screen, quality: HighDetail, adjust: make(chan vcodec.Options, 1)}
	r.rebalance()
	if r.vq.pace.Burst() != 40 || r.vq.bytes.Burst() != 144000 || r.vq.pace.Limit() != 295 || r.vq.bytes.Limit() != rate.Limit(6200000*13/80) {
		t.Fatal("unexpected healthy budget")
	}
	r.control.level = 1
	r.rebalance()
	r.vq.protect(time.Now())
	if r.vq.pace.Burst() != 40 || r.vq.bytes.Burst() != 144000 || r.vq.backlog(time.Now()) != 8 {
		t.Fatal("camera feedback or speech retry throttled screen")
	}
	r.peers = map[string]*peer{"a": {}, "b": {}}
	r.rebalance()
	if r.vq.pace.Burst() != 18 || r.vq.bytes.Burst() != 32000 {
		t.Fatal("did not return to constrained burst limits")
	}
}

func TestScreenDetails(t *testing.T) {
	a, pa := repairRoom()
	b, pb := repairRoom()
	a.peers = map[string]*peer{"viewer": pa}
	b.peers = map[string]*peer{"presenter": pb}
	a.sources[screen] = &publisher{kind: screen, opts: screenOptions(HighDetail), stats: ScreenStats{
		Capture: vcodec.CaptureRates{Mode: "cuda", Input: 165}, FPS: 4, BlockMS: 577,
	}}
	b.sources[screen] = nil
	pa.video[screen].Store(nil)
	pa.diagnostics = linkMeter{enabled: true, details: true}
	pb.diagnostics = linkMeter{enabled: true, details: true}
	a.control.level = 3
	now := time.Now()
	a.sampleLinks(now)
	<-a.media
	b.sampleLinks(now)
	<-b.media
	a.sources[screen].blocked.Store(577)
	a.sources[screen].frames.Add(4)
	pa.net.screenPace.Store(int64(571 * time.Millisecond))
	pa.net.screenWrite.Store(int64(6 * time.Millisecond))
	pa.diagnostics.late, pa.diagnostics.expired, pa.diagnostics.refresh = 9, 2, 1
	a.sampleLinks(now.Add(time.Second))
	packet := (<-a.media).Packet
	if len(packet) != 40 {
		t.Fatalf("wrong extended length %d", len(packet))
	}
	for n := range len(packet) {
		b.receiveStats(pb, packet[:n], now.Add(time.Second))
	}
	if pb.diagnostics.stats.Remote {
		t.Fatal("truncated extension accepted")
	}
	b.receiveStats(pb, packet, now.Add(time.Second))
	s := pb.diagnostics.stats
	if !s.Remote || s.TargetFPS != 60 || s.Level != 0 || s.PaceMS != 571 || s.WriteMS != 6 || s.Late != 9 || s.Expired != 2 || s.Refresh != 1 || s.BlockMS != 577 || s.Capture != (vcodec.CaptureRates{}) {
		t.Fatal(s)
	}
	b.sampleLinks(now.Add(2 * time.Second))
	for _, v := range (<-b.media).Packet[statsLength:] {
		if v != 0 {
			t.Fatal("viewer echoed sender counters")
		}
	}
	b.sampleLinks(now.Add(6 * time.Second))
	if got := pb.diagnostics.stats; got.Remote || got.TargetFPS != 0 || got.PaceMS != 0 {
		t.Fatal("stale sender details", got)
	}
}

func TestLocalPathCounters(t *testing.T) {
	var m linkMeter
	p := relay.PathStats{Protocol: "QUIC", RTTMillis: 45, Window: 40000, Sent: 1000, Lost: 30}
	m.samplePath(p)
	if m.stats.HasInterval || m.stats.SentPackets != 0 || m.stats.RelayMS != 45 {
		t.Fatal(m.stats)
	}
	p.Sent, p.Lost, p.Window = 1088, 47, 4538
	m.stats = LinkStats{} // stale peer, still sampling local connection
	m.samplePath(p)
	if !m.stats.HasInterval || m.stats.SentPackets != 88 || m.stats.LostPackets != 17 || m.stats.WindowBytes != 4538 {
		t.Fatal(m.stats)
	}
	p.Lost = 46
	m.samplePath(p)
	if m.stats.LostPackets != 0 {
		t.Fatal(m.stats)
	}
	p.Lost++
	m.samplePath(p)
	if m.stats.LostPackets != 1 {
		t.Fatal(m.stats)
	}
	m.samplePath(relay.PathStats{Protocol: "TCP"})
	if m.stats != (LinkStats{Protocol: "TCP"}) {
		t.Fatal(m.stats)
	}
}
