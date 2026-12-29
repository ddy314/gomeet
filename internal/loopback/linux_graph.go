//go:build linux

package loopback

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
)

type pwObject struct {
	ID   int
	Type string
	Info *struct{ Props pwProps }
}

type pwProps map[string]any

func (p pwProps) value(key string) string {
	if p[key] == nil {
		return ""
	}
	return fmt.Sprint(p[key])
}

func (p pwProps) id(key string) int {
	id, _ := strconv.Atoi(p.value(key))
	return id
}

type pwGraph map[int]pwObject
type route struct{ from, to int }

func (g pwGraph) props(id int) pwProps {
	if o := g[id]; o.Info != nil {
		return o.Info.Props
	}
	return nil
}

// Only positively identified application playback is eligible. Native clients
// can publish their PID on the Client, PulseAudio clients on the Node.
func (g pwGraph) playback(node pwProps, self string) bool {
	if node["media.class"] != "Stream/Output/Audio" || node.value("node.virtual") == "true" {
		return false
	}
	client := g.props(node.id("client.id"))
	pid, owner := node.value("application.process.id"), client.value("application.process.id")
	if pid == self || owner == self || client.value("pipewire.sec.pid") == self {
		return false
	}
	return node.id("application.process.id") > 0 || client.id("application.process.id") > 0
}

// Connect mono/center to both sides, and each directional channel to its
// corresponding side. Exclude subwoofer and non-audio ports.
func sides(channel string) []string {
	switch channel {
	case "MONO", "FC", "RC", "TC":
		return []string{"FL", "FR"}
	case "FL", "SL", "RL", "FLC", "TFL", "TRL":
		return []string{"FL"}
	case "FR", "SR", "RR", "FRC", "TFR", "TRR":
		return []string{"FR"}
	}
	return nil
}

func (g pwGraph) routes(name, self string) (map[route]string, bool) {
	inputs := map[string]int{}
	outputs := map[int]string{}
	for id, obj := range g {
		if obj.Type != "PipeWire:Interface:Port" {
			continue
		}
		p := obj.Info.Props
		if p.value("port.monitor") == "true" || p.value("port.physical") == "true" {
			continue
		}
		node := g.props(p.id("node.id"))
		ch := p.value("audio.channel")
		switch p["port.direction"] {
		case "in":
			if node["node.name"] == name && node["media.class"] == "Stream/Input/Audio" && p.value("port.name") != "" {
				inputs[ch] = id
			}
		case "out":
			if g.playback(node, self) {
				outputs[id] = ch
			}
		}
	}
	want := make(map[route]string)
	for out, channel := range outputs {
		for _, side := range sides(channel) {
			if in := inputs[side]; in != 0 {
				want[route{out, in}] = name + ":" + g.props(in).value("port.name")
			}
		}
	}
	return want, inputs["FL"] != 0 && inputs["FR"] != 0
}

// A failed link request is harmless if its source has vanished or the
// requested application output is already connected to that exact input.
// The monitor still has to validate the link before PCM can be forwarded.
func linkResolved(snapshot []pwObject, name, self string, out int, target string) bool {
	graph := make(pwGraph)
	for _, o := range snapshot {
		if o.Info != nil {
			graph[o.ID] = o
		}
	}
	if len(graph) == 0 {
		return false
	}
	if graph[out].Type != "PipeWire:Interface:Port" {
		return true
	}
	want, _ := graph.routes(name, self)
	for _, o := range graph {
		if o.Type != "PipeWire:Interface:Link" {
			continue
		}
		p := o.Info.Props
		if p.id("link.output.port") == out && want[route{out, p.id("link.input.port")}] == target {
			return true
		}
	}
	return false
}

// pw-dump -m emits an initial snapshot followed by arrays of changed objects.
// A removed object has null info. Session-manager links to other devices are
// left alone. Only forward PCM after the graph confirms the private links.
func watchGraph(src io.Reader, name, self string, state func(ready, active bool), link func(int, string) error) error {
	dec := json.NewDecoder(src)
	dec.UseNumber()
	graph := make(pwGraph)
	connected := make(map[route]bool)
	for {
		var batch []pwObject
		if err := dec.Decode(&batch); err != nil {
			return err
		}
		for _, o := range batch {
			if o.Info == nil {
				delete(graph, o.ID)
				for r := range connected {
					if r.from == o.ID || r.to == o.ID {
						delete(connected, r)
					}
				}
			} else if o.Info.Props != nil {
				switch o.Type {
				case "PipeWire:Interface:Node", "PipeWire:Interface:Client", "PipeWire:Interface:Port", "PipeWire:Interface:Link":
					graph[o.ID] = o
				}
			}
		}
		want, ready := graph.routes(name, self)
		active := false
		for _, o := range graph {
			if o.Type != "PipeWire:Interface:Link" {
				continue
			}
			p := o.Info.Props
			if graph.props(p.id("link.input.node"))["node.name"] != name {
				continue
			}
			r := route{p.id("link.output.port"), p.id("link.input.port")}
			if graph.props(r.from) == nil || graph.props(r.to) == nil || graph.props(p.id("link.output.node")) == nil {
				continue // Endpoint removed before its link.
			}
			if want[r] == "" {
				state(ready, false)
				return hint("检测到非应用播放源，已停止声音共享")
			}
			connected[r] = true
			active = true
		}
		state(ready, active)
		// PipeWire may report a link removal before the corresponding port
		// disappears. Don't reconnect a stream in the middle of teardown.
		for r, target := range want {
			if connected[r] || !ready {
				continue
			}
			if err := link(r.from, target); err != nil {
				return hint("无法连接应用播放流，请重新开启共享声音")
			}
			connected[r] = true
		}
	}
}
