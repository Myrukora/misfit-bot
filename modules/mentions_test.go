package modules

import "testing"

type fakeLookup struct {
	users map[string]string
	roles map[string]string
	chans map[string]string
}

func (f fakeLookup) UserName(id string) (string, bool)    { n, ok := f.users[id]; return n, ok }
func (f fakeLookup) RoleName(_, id string) (string, bool) { n, ok := f.roles[id]; return n, ok }
func (f fakeLookup) ChannelName(id string) (string, bool) { n, ok := f.chans[id]; return n, ok }

func TestResolveMentions(t *testing.T) {
	l := fakeLookup{
		users: map[string]string{"111": "Kae"},
		roles: map[string]string{"222": "Announce Team"},
		chans: map[string]string{"333": "announcements"},
	}
	cases := []struct{ name, in, want string }{
		{"plain user", "<@111> hi", "@Kae hi"},
		{"reply form", "<@!111> hi", "@Kae hi"},
		{"role", "<@&222> assemble", "@Announce Team assemble"},
		{"channel", "see <#333> please", "see #announcements please"},
		{"miss leaves raw", "<@999> hi", "<@999> hi"},
		{"everyone untouched", "@everyone and @here", "@everyone and @here"},
		{"no tokens", "just text", "just text"},
		{"mixed", "<@111> <@&222> <#333> <@404>", "@Kae @Announce Team #announcements <@404>"},
		{"empty", "", ""},
	}
	for _, c := range cases {
		if got := ResolveMentions(c.in, "777", l); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
	if got := ResolveMentions("<@111>", "777", nil); got != "<@111>" {
		t.Errorf("nil lookup should leave the body alone, got %q", got)
	}
}
