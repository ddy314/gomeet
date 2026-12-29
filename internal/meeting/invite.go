package meeting

import (
	"errors"
	"strings"

	"github.com/ddy314/gomeet/internal/relay"
)

const MaxMembers = relay.MaxMembers

type Config struct {
	Name, Input   string
	Server        relay.Endpoint
	Create, MicOn bool
	Audio         Audio
}

type Invite struct{ Code string }

func (i Invite) DisplayCode() string {
	if !relay.ValidCode(i.Code) {
		return ""
	}
	return i.Code[:3] + " " + i.Code[3:6] + " " + i.Code[6:]
}

func (c Config) Resolve() (Invite, error) {
	if !relay.ValidName(strings.TrimSpace(c.Name)) {
		return Invite{}, errors.New("请输入 1 至 24 个字符的昵称")
	}
	if c.Create {
		return Invite{}, nil
	}
	// Only a number can be shared. Pasted text cannot override the endpoint.
	code := strings.NewReplacer(" ", "", "-", "", "\u00a0", "", "\u3000", "").Replace(strings.TrimSpace(c.Input))
	if !relay.ValidCode(code) {
		return Invite{}, errors.New("请输入 9 位数字会议号")
	}
	return Invite{Code: code}, nil
}
