package meeting

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ddy314/gomeet/internal/relay"
)

type Member = relay.Member
type message = relay.Message

func dial(ctx context.Context, invite Invite, c Config) (*relay.Conn, message, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if c.Server.Address == "" {
		return nil, message{}, errors.New("此版本未配置会议服务，请使用已配置的客户端")
	}
	conn, err := relay.Dial(ctx, c.Server)
	if err != nil {
		return nil, message{}, dialError(0)
	}
	stop := context.AfterFunc(ctx, conn.Close)
	defer stop()
	request := message{Type: "join", Code: invite.Code, Access: c.Server.Access, Member: Member{Name: strings.TrimSpace(c.Name)}}
	if c.Create {
		request.Type = "create"
	}
	if err = conn.Send(request); err != nil {
		conn.Close()
		return nil, message{}, dialError(0)
	}
	welcome, err := conn.Receive(6 * time.Second)
	if err != nil || welcome.Type != "welcome" || !relay.ValidCode(welcome.Code) || (!c.Create && welcome.Code != invite.Code) || welcome.Member.ID == "" || len(welcome.Peers) >= MaxMembers {
		conn.Close()
		return nil, message{}, dialError(welcome.Status)
	}
	return conn, welcome, nil
}

func dialError(status int) error {
	switch status {
	case 404:
		return errors.New("会议不存在或已结束，请核对会议号")
	case 429:
		return fmt.Errorf("会议已满（最多 %d 人）或请求过于频繁", MaxMembers)
	default:
		return errors.New("无法连接会议服务，请检查网络或更新客户端")
	}
}
