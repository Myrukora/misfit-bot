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

func kinds(segs []BodySegment) []BodySegmentKind {
	out := make([]BodySegmentKind, 0, len(segs))
	for _, s := range segs {
		out = append(out, s.Kind)
	}
	return out
}

func TestParseBodyInline(t *testing.T) {
	cases := []struct {
		name, in string
		want     []BodySegmentKind
	}{
		{"formats", "**b** *i* __u__ ~~s~~ ||sp|| `c`", []BodySegmentKind{SegBold, SegText, SegItalic, SegText, SegUnderline, SegText, SegStrike, SegText, SegSpoiler, SegText, SegCode}},
		{"underscore italic", "_i_", []BodySegmentKind{SegItalic}},
		{"snake case survives", "snake_case_word", []BodySegmentKind{SegText}},
		{"link", "[docs](https://example.com/x)", []BodySegmentKind{SegLink}},
		{"unsafe scheme stays text", "[x](javascript:alert(1))", []BodySegmentKind{SegText}},
		{"mentions", "<@111> <@&222> <#333> <@!444>", []BodySegmentKind{SegMentionUser, SegText, SegMentionRole, SegText, SegMentionChannel, SegText, SegMentionUser}},
		{"everyone", "ping @everyone and @here now", []BodySegmentKind{SegText, SegEveryone, SegText, SegEveryone, SegText}},
		{"plain", "just text", []BodySegmentKind{SegText}},
	}
	for _, c := range cases {
		got := kinds(ParseBody(c.in))
		if len(got) != len(c.want) {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s: segment %d got %q want %q", c.name, i, got[i], c.want[i])
			}
		}
	}
}

func TestParseBodyBlocks(t *testing.T) {
	body := "before\n```go\nfmt.Println(1)\n```\n> quoted line\n- item one\n# Heading"
	segs := ParseBody(body)
	want := []BodySegmentKind{SegText, SegCodeBlock, SegQuote, SegList, SegHeading}
	got := kinds(segs)
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("segment %d: got %q want %q", i, got[i], want[i])
		}
	}
	if segs[1].Text != "fmt.Println(1)" {
		t.Errorf("code block text = %q", segs[1].Text)
	}
}

func TestResolveSegments(t *testing.T) {
	l := fakeLookup{
		users: map[string]string{"111": "Kae"},
		roles: map[string]string{"222": "Announce Team"},
		chans: map[string]string{"333": "announcements"},
	}
	segs := ParseBody("<@111> <@&222> <#333> <@999>")
	ResolveSegments(segs, "777", l, false)
	names := map[BodySegmentKind]string{}
	for _, s := range segs {
		if s.Name != "" {
			names[s.Kind] = s.Name
		}
	}
	if names[SegMentionUser] != "Kae" || names[SegMentionRole] != "Announce Team" || names[SegMentionChannel] != "announcements" {
		t.Errorf("names not resolved: %v", names)
	}
	for _, s := range segs {
		if s.ID == "999" && s.Name != "" {
			t.Errorf("unresolvable mention got a name: %+v", s)
		}
	}
	// keepExisting preserves frozen names and ignores fresh lookups
	segs[0].Name = "Frozen"
	ResolveSegments(segs, "777", fakeLookup{users: map[string]string{"111": "New"}}, true)
	if segs[0].Name != "Frozen" {
		t.Errorf("keepExisting overwrote frozen name: %q", segs[0].Name)
	}
}

func TestResolveSegmentsNilLookup(t *testing.T) {
	segs := ParseBody("<@111>")
	ResolveSegments(segs, "777", nil, false)
	if segs[0].Name != "" {
		t.Errorf("nil lookup invented a name: %q", segs[0].Name)
	}
}
