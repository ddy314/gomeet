package meeting

import "testing"

func TestInviteURL(t *testing.T) {
	old := InviteBaseURL
	t.Cleanup(func() { InviteBaseURL = old })
	for _, base := range []string{"", "https://ddy314.github.io/gomeet/join/", "https://meet.example.org/join/"} {
		InviteBaseURL = base
		want := "gomeet://join/123456789"
		if base != "" {
			want = base + "#123456789"
		}
		invite := Invite{Code: "123456789"}
		if got := invite.URL(); got != want {
			t.Fatalf("base %q produced %q, want %q", base, got, want)
		}
		for _, input := range []string{want, "gomeet://join/123456789", " \n" + want + "\t"} {
			got, err := ParseInviteURL(input)
			if err != nil || got != invite {
				t.Fatalf("parse %q: %+v, %v", input, got, err)
			}
			got, err = (Config{Name: "访客", Input: input}).Resolve()
			if err != nil || got != invite {
				t.Fatalf("resolve %q: %+v, %v", input, got, err)
			}
		}
	}
}

func TestInviteURLRejectsExtraData(t *testing.T) {
	old := InviteBaseURL
	InviteBaseURL = "https://meet.example.org/join/"
	t.Cleanup(func() { InviteBaseURL = old })
	for _, input := range []string{
		"123456789", "gomeet://join/000000000", "gomeet://join/12345678", "gomeet://join/1234567890",
		"gomeet://join/123456789?server=evil", "gomeet://join/123456789#extra", "gomeet://join/123456789/",
		"gomeet://join/%31%32%33%34%35%36%37%38%39", "gomeet://join/123 456 789", "gomeet://join/１２３４５６７８９",
		"gomeet://user@join/123456789", "gomeet://join:80/123456789", "gomeet://join\\123456789",
		"gomeet://join/123456789\n--flag", "gomeet://join/123456789\x00", "GOMEET://join/123456789",
		"https://evil.example.org/join/#123456789", "http://meet.example.org/join/#123456789",
		"https://meet.example.org/join/#123456789?key=x", "https://meet.example.org/join/#123456789#extra",
		"https://meet.example.org/join/?server=x#123456789", "https://meet.example.org/join/#%31%32%33%34%35%36%37%38%39",
		"https://meet.example.org/join/#123456789/", "https://meet.example.org/join/#123456789\n--flag",
	} {
		if got, err := ParseInviteURL(input); err == nil || got.Code != "" {
			t.Errorf("accepted %q as %+v", input, got)
		}
	}
	InviteBaseURL = ""
	if _, err := ParseInviteURL("https://meet.example.org/join/#123456789"); err == nil {
		t.Fatal("accepted an HTTPS invitation with no configured page")
	}
}

func TestInviteURLInvalidConfiguration(t *testing.T) {
	old := InviteBaseURL
	t.Cleanup(func() { InviteBaseURL = old })
	for _, base := range []string{"http://meet.example.org/join/", "https://user@meet.example.org/join/", "https://meet.example.org/join/?key=secret", "https://meet.example.org/join/#123456789", " https://meet.example.org/join/", "https:///join/", "https://meet.example.org/join/%2f"} {
		InviteBaseURL = base
		if got := (Invite{Code: "123456789"}).URL(); got != "gomeet://join/123456789" {
			t.Errorf("unsafe base %q produced %q", base, got)
		}
	}
	if got := (Invite{}).URL(); got != "" {
		t.Errorf("invalid code produced %q", got)
	}
}
