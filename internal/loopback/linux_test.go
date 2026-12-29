//go:build linux

package loopback

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

func TestPlaybackFilter(t *testing.T) {
	graph := pwGraph{}
	add := func(id int, props pwProps) {
		graph[id] = pwObject{ID: id, Info: &struct{ Props pwProps }{props}}
	}
	add(80, pwProps{"application.process.id": 20})
	add(81, pwProps{"application.process.id": 10})
	add(82, pwProps{"application.process.id": 20, "pipewire.sec.pid": 10})
	for i, tc := range []struct {
		props pwProps
		allow bool
	}{
		{pwProps{"media.class": "Stream/Output/Audio", "application.process.id": 20}, true},
		{pwProps{"media.class": "Stream/Output/Audio", "client.id": 80}, true},
		{pwProps{"media.class": "Audio/Source", "application.process.id": 20}, false},
		{pwProps{"media.class": "Audio/Sink", "application.process.id": 20}, false},
		{pwProps{"media.class": "Stream/Input/Audio", "application.process.id": 20}, false},
		{pwProps{"media.class": "Stream/Output/Audio", "application.process.id": 10}, false},
		{pwProps{"media.class": "Stream/Output/Audio", "client.id": 81}, false},
		{pwProps{"media.class": "Stream/Output/Audio", "client.id": 82}, false},
		{pwProps{"media.class": "Stream/Output/Audio"}, false},
		{pwProps{"media.class": "Stream/Output/Audio", "client.id": 80, "node.virtual": true}, false},
	} {
		if got := graph.playback(tc.props, "10"); got != tc.allow {
			t.Errorf("case %d: allowed = %v, props = %v", i, got, tc.props)
		}
	}
}

const graphJSON = `[
 {"id":1,"type":"PipeWire:Interface:Node","info":{"props":{"node.name":"share","media.class":"Stream/Input/Audio"}}},
 {"id":2,"type":"PipeWire:Interface:Port","info":{"props":{"node.id":1,"port.direction":"in","port.name":"left","audio.channel":"FL"}}},
 {"id":3,"type":"PipeWire:Interface:Port","info":{"props":{"node.id":1,"port.direction":"in","port.name":"right","audio.channel":"FR"}}},
 {"id":4,"type":"PipeWire:Interface:Node","info":{"props":{"application.process.id":40,"media.class":"Stream/Output/Audio"}}},
 {"id":5,"type":"PipeWire:Interface:Port","info":{"props":{"node.id":"4","port.direction":"out","audio.channel":"MONO"}}},
 {"id":6,"type":"PipeWire:Interface:Port","info":{"props":{"node.id":"4","port.direction":"out","audio.channel":"FL","port.monitor":true}}},
 {"id":7,"type":"PipeWire:Interface:Port","info":{"props":{"node.id":"4","port.direction":"out","audio.channel":"FR","port.physical":true}}}
]`

func TestPlaybackPortLifecycle(t *testing.T) {
	updates := graphJSON + `
[{"id":8,"type":"PipeWire:Interface:Link","info":{"props":{"link.output.node":4,"link.output.port":5,"link.input.node":1,"link.input.port":2}}}]
[{"id":8,"info":null}]
[{"id":5,"info":null}]
[{"id":5,"type":"PipeWire:Interface:Port","info":{"props":{"node.id":4,"port.direction":"out","audio.channel":"FR"}}}]`
	var links []string
	var active []bool
	err := watchGraph(strings.NewReader(updates), "share", "10", func(ready, on bool) {
		if !ready {
			t.Error("missing capture inputs")
		}
		active = append(active, on)
	}, func(out int, target string) error {
		if out != 5 {
			t.Fatalf("unexpected output %d", out)
		}
		links = append(links, target)
		return nil
	})
	slices.Sort(links)
	if err != io.EOF || !slices.Equal(links, []string{"share:left", "share:right", "share:right"}) || !slices.Equal(active, []bool{false, true, false, false, false}) {
		t.Fatalf("links = %v, active = %v, error = %v", links, active, err)
	}
}

func TestRejectUnexpectedLink(t *testing.T) {
	events := graphJSON + `[{"id":8,"type":"PipeWire:Interface:Link","info":{"props":{"link.output.node":4,"link.output.port":6,"link.input.node":1,"link.input.port":2}}}]`
	err := watchGraph(strings.NewReader(events), "share", "10", func(_, active bool) {
		if active {
			t.Fatal("monitor enabled")
		}
	}, func(int, string) error { return nil })
	if err == nil || err == io.EOF {
		t.Fatal("expected monitor link rejection")
	}
}

func TestReconfiguredRecorderPorts(t *testing.T) {
	// WirePlumber replaced the original left input with port 31 while
	// pw-link was resolving the same name. A second link attempt fails.
	data := strings.TrimSuffix(graphJSON, "]") + `,
 {"id":31,"type":"PipeWire:Interface:Port","info":{"props":{"node.id":1,"port.direction":"in","port.name":"left","audio.channel":"FL"}}},
 {"id":32,"type":"PipeWire:Interface:Link","info":{"props":{"link.output.node":4,"link.output.port":5,"link.input.node":1,"link.input.port":31}}},
 {"id":33,"type":"PipeWire:Interface:Link","info":{"props":{"link.output.node":4,"link.output.port":6,"link.input.node":1,"link.input.port":31}}}
]`
	var snapshot []pwObject
	if err := json.Unmarshal([]byte(data), &snapshot); err != nil {
		t.Fatal(err)
	}
	snapshot = slices.DeleteFunc(snapshot, func(o pwObject) bool { return o.ID == 2 })
	for _, tc := range []struct {
		self   string
		out    int
		target string
		ok     bool
	}{
		{"10", 5, "share:left", true},
		{"10", 5, "share:right", false},
		{"10", 5, "other:left", false},
		{"40", 5, "share:left", false},
		{"10", 6, "share:left", false},
		{"10", 99, "share:left", true}, // short-lived stream already gone
	} {
		if got := linkResolved(snapshot, "share", tc.self, tc.out, tc.target); got != tc.ok {
			t.Errorf("linkResolved(%+v) = %v", tc, got)
		}
	}
	if linkResolved(nil, "share", "10", 5, "share:left") {
		t.Fatal("missing snapshot treated as success")
	}
}

func TestMonoPCM(t *testing.T) {
	buf := make([]byte, 480*8)
	for i, v := range []float32{.25, .75, 1, -1, 3, 3, -4, -4, float32(math.NaN()), 0} {
		binary.NativeEndian.PutUint32(buf[i*4:], math.Float32bits(v))
	}
	var got []float32
	err := readPCM(iotest.OneByteReader(bytes.NewReader(buf)), func(p []float32) { got = append(got, p...) })
	if err != io.EOF || len(got) != 480 || !slices.Equal(got[:5], []float32{.5, 0, 1, -1, 0}) {
		t.Fatalf("samples = %v, error = %v", got, err)
	}
}

func TestCanceledBeforeAudioStart(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := Stream(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
