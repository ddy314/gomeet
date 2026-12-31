package meeting

import (
	"errors"
	"net/url"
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

// InviteBaseURL is an optional HTTPS invitation page, set at build time. The
// meeting number stays in the URL fragment and is not sent to the web server.
// An empty or invalid value uses the registered gomeet protocol directly.
var InviteBaseURL = "https://ddy314.github.io/gomeet/join/"

func invitationBase() string {
	u, err := url.Parse(InviteBaseURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" || u.RawPath != "" || u.String() != InviteBaseURL || strings.TrimSpace(InviteBaseURL) != InviteBaseURL {
		return ""
	}
	return InviteBaseURL
}

// URL returns an invitation containing only the room number. It never embeds
// the server profile or lets the recipient override their configured server.
func (i Invite) URL() string {
	if !relay.ValidCode(i.Code) {
		return ""
	}
	if base := invitationBase(); base != "" {
		return base + "#" + i.Code
	}
	return "gomeet://join/" + i.Code
}

// ParseInviteURL accepts the registered application protocol and, when
// configured, the exact invitation page shipped with this build. Extra URL
// fields and escaped room numbers are rejected.
func ParseInviteURL(input string) (Invite, error) {
	input = strings.TrimSpace(input)
	var code string
	if strings.HasPrefix(input, "gomeet://join/") {
		code = strings.TrimPrefix(input, "gomeet://join/")
	} else if base := invitationBase(); base != "" && strings.HasPrefix(input, base+"#") {
		code = strings.TrimPrefix(input, base+"#")
	}
	if !relay.ValidCode(code) {
		return Invite{}, errors.New("邀请链接无效，请使用完整的 GoMeet 邀请链接")
	}
	return Invite{Code: code}, nil
}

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
	// Invitations only carry a room number. Pasted text cannot override the endpoint.
	if strings.Contains(c.Input, "://") {
		return ParseInviteURL(c.Input)
	}
	code := strings.NewReplacer(" ", "", "-", "", "\u00a0", "", "\u3000", "").Replace(strings.TrimSpace(c.Input))
	if !relay.ValidCode(code) {
		return Invite{}, errors.New("请输入 9 位数字会议号")
	}
	return Invite{Code: code}, nil
}
