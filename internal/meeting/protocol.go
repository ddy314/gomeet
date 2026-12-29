package meeting

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

type Member struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Muted bool   `json:"muted"`
}

type message struct {
	Type   string          `json:"type"`
	Member Member          `json:"member,omitzero"`
	Peers  []Member        `json:"peers,omitempty"`
	From   string          `json:"from,omitempty"`
	To     string          `json:"to,omitempty"`
	Packet []byte          `json:"packet,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
	Muted  bool            `json:"muted"`
	Status int             `json:"status,omitempty"`
}

func dial(ctx context.Context, invite Invite, c Config) (*websocket.Conn, message, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	headers := http.Header{}
	headers.Set("X-GoMeet-Name", url.QueryEscape(strings.TrimSpace(c.Name)))
	mode := "join"
	if c.Create {
		mode = "create"
	}
	headers.Set("X-GoMeet-Mode", mode)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	target := invite.URL()
	if invite.Tailnet() {
		dest, transport, err := tailTransport(invite, c)
		if err != nil {
			return nil, message{}, err
		}
		target, client.Transport = dest, transport
	} else if invite.Local() {
		client.Transport = &http.Transport{}
	}
	conn, resp, err := websocket.Dial(ctx, target, &websocket.DialOptions{HTTPHeader: headers, HTTPClient: client})
	if err != nil {
		if resp != nil {
			return nil, message{}, dialError(resp.StatusCode)
		}
		if invite.Tailnet() {
			if !c.Create && !c.Tail.System {
				return nil, message{}, errors.New("无法接入 Tailscale，请检查设备共享、FlClash 混合端口和发起方 TCP 47891 入站")
			}
			return nil, message{}, errors.New("无法接入 Tailscale，请检查设备连接和邀请是否有效")
		}
		return nil, message{}, dialError(0)
	}
	conn.SetReadLimit(65536)
	var welcome message
	if err = wsjson.Read(ctx, conn, &welcome); err != nil || welcome.Type != "welcome" || welcome.Member.ID == "" || len(welcome.Peers) >= MaxMembers {
		conn.CloseNow()
		if welcome.Status != 0 {
			return nil, message{}, dialError(welcome.Status)
		}
		return nil, message{}, errors.New("信令服务没有返回有效的会议信息")
	}
	return conn, welcome, nil
}

func write(ctx context.Context, conn *websocket.Conn, msg message) error {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	return wsjson.Write(ctx, conn, msg)
}
