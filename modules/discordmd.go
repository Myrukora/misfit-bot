package modules

import (
	"regexp"
	"strings"
)

// MentionLookup resolves the three Discord mention targets to display names.
// A false return means "unknown": callers leave the raw token in place rather
// than inventing a name.
type MentionLookup interface {
	UserName(userID string) (string, bool)
	RoleName(guildID, roleID string) (string, bool)
	ChannelName(channelID string) (string, bool)
}

// BodySegmentKind classifies a parsed chunk of a message body. Kinds are
// strings so the dashboard can switch on them without a decode table.
type BodySegmentKind string

const (
	SegText           BodySegmentKind = "text"
	SegCode           BodySegmentKind = "code"
	SegCodeBlock      BodySegmentKind = "codeblock"
	SegBold           BodySegmentKind = "bold"
	SegItalic         BodySegmentKind = "italic"
	SegUnderline      BodySegmentKind = "underline"
	SegStrike         BodySegmentKind = "strike"
	SegSpoiler        BodySegmentKind = "spoiler"
	SegQuote          BodySegmentKind = "quote"
	SegList           BodySegmentKind = "list"
	SegHeading        BodySegmentKind = "heading"
	SegLink           BodySegmentKind = "link"
	SegMentionUser    BodySegmentKind = "mention_user"
	SegMentionRole    BodySegmentKind = "mention_role"
	SegMentionChannel BodySegmentKind = "mention_channel"
	SegEveryone       BodySegmentKind = "everyone"
)

// BodySegment is one piece of a rendered message body. Text holds the raw
// chunk (for mentions, the original token so an unresolved chip can still
// show what was typed); ID and Link carry the mention snowflake and the
// sanitized URL; Name holds a display name resolved at send time or at view
// time, and stays empty when nothing could resolve it.
type BodySegment struct {
	Kind BodySegmentKind `json:"kind"`
	Text string          `json:"text"`
	ID   string          `json:"id,omitempty"`
	Link string          `json:"link,omitempty"`
	Name string          `json:"name,omitempty"`
}

// inlineRe matches the Discord markdown subset the history view renders, in
// priority order: code span, bold, underline, italic, strike, spoiler, link
// (http/https only, anything else stays plain text), the four mention token
// forms, and the @everyone / @here words.
var inlineRe = regexp.MustCompile(
	"`([^`\\n]+)`" + // 1 code
		"|\\*\\*([^*]+)\\*\\*" + // 2 bold
		"|__([^_]+)__" + // 3 underline
		"|\\*([^*\\n]+)\\*" + // 4 italic
		"|_([^_\\n]+)_" + // 5 italic
		"|~~([^~]+)~~" + // 6 strike
		"|\\|\\|([^|]+)\\|\\|" + // 7 spoiler
		"|\\[([^\\]]*)\\]\\((https?://[^\\s)]+)\\)" + // 8 link text, 9 url
		"|<(?:@!?([0-9]+)|@&([0-9]+)|#([0-9]+))>" + // 10 user, 11 role, 12 channel
		"|\\B@(everyone|here)\\b", // 13
)

var (
	listRe    = regexp.MustCompile(`^(?:[-*+]|\d+[.)])\s+(.*)$`)
	headingRe = regexp.MustCompile(`^#{1,6}\s+(.*)$`)
)

// ParseBody splits a message body into segments: fenced code blocks, quote
// lines, list items and headings as block segments, and everything else run
// through the inline parser. Quote, list and heading lines are plain text
// inside: a nested format mark there is rare and not worth the complexity.
func ParseBody(body string) []BodySegment {
	var segs []BodySegment
	if body == "" {
		return segs
	}
	var para []string
	flush := func() {
		if len(para) == 0 {
			return
		}
		joined := strings.Join(para, "\n")
		para = para[:0]
		segs = append(segs, parseInline(joined)...)
	}
	var fence []string
	inFence := false
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimRight(line, " \t")
		if inFence {
			if strings.HasPrefix(trimmed, "```") {
				segs = append(segs, BodySegment{Kind: SegCodeBlock, Text: strings.Join(fence, "\n")})
				fence, inFence = nil, false
			} else {
				fence = append(fence, line)
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") {
			flush()
			inFence = true
			continue
		}
		if strings.HasPrefix(trimmed, ">") {
			flush()
			segs = append(segs, BodySegment{Kind: SegQuote, Text: strings.TrimSpace(strings.TrimPrefix(trimmed, ">"))})
			continue
		}
		if m := listRe.FindStringSubmatch(trimmed); m != nil {
			flush()
			segs = append(segs, BodySegment{Kind: SegList, Text: m[1]})
			continue
		}
		if m := headingRe.FindStringSubmatch(trimmed); m != nil {
			flush()
			segs = append(segs, BodySegment{Kind: SegHeading, Text: m[1]})
			continue
		}
		para = append(para, line)
	}
	if inFence && len(fence) > 0 {
		segs = append(segs, BodySegment{Kind: SegCodeBlock, Text: strings.Join(fence, "\n")})
	}
	flush()
	return segs
}

// parseInline walks the markdown subset inside a paragraph. A match that
// turns out not to be a real format (an underscore glued inside a word) is
// folded back into the surrounding text so nothing is silently eaten and no
// phantom segment boundary appears.
func parseInline(s string) []BodySegment {
	var segs []BodySegment
	pos := 0
	pending := ""
	flushPending := func() {
		if pending != "" {
			segs = append(segs, BodySegment{Kind: SegText, Text: pending})
			pending = ""
		}
	}
	for _, m := range inlineRe.FindAllStringSubmatchIndex(s, -1) {
		pending += s[pos:m[0]]
		seg, ok := inlineSegment(s, m)
		if !ok {
			pending += s[m[0]:m[1]]
			pos = m[1]
			continue
		}
		flushPending()
		segs = append(segs, seg)
		pos = m[1]
	}
	if pos < len(s) {
		pending += s[pos:]
	}
	flushPending()
	return segs
}

func inlineSegment(s string, m []int) (BodySegment, bool) {
	g := func(i int) string {
		if m[2*i] < 0 {
			return ""
		}
		return s[m[2*i]:m[2*i+1]]
	}
	switch {
	case g(1) != "":
		return BodySegment{Kind: SegCode, Text: g(1)}, true
	case g(2) != "":
		return BodySegment{Kind: SegBold, Text: g(2)}, true
	case g(3) != "":
		return BodySegment{Kind: SegUnderline, Text: g(3)}, true
	case g(4) != "":
		return BodySegment{Kind: SegItalic, Text: g(4)}, true
	case g(5) != "":
		// _italic_ counts only when the underscore stands alone; snake_case
		// words must survive untouched.
		if m[0] > 0 && isWordByte(s[m[0]-1]) {
			return BodySegment{}, false
		}
		return BodySegment{Kind: SegItalic, Text: g(5)}, true
	case g(6) != "":
		return BodySegment{Kind: SegStrike, Text: g(6)}, true
	case g(7) != "":
		return BodySegment{Kind: SegSpoiler, Text: g(7)}, true
	case g(8) != "" || g(9) != "":
		return BodySegment{Kind: SegLink, Text: g(8), Link: g(9)}, true
	case g(10) != "":
		return BodySegment{Kind: SegMentionUser, ID: g(10), Text: s[m[0]:m[1]]}, true
	case g(11) != "":
		return BodySegment{Kind: SegMentionRole, ID: g(11), Text: s[m[0]:m[1]]}, true
	case g(12) != "":
		return BodySegment{Kind: SegMentionChannel, ID: g(12), Text: s[m[0]:m[1]]}, true
	case g(13) != "":
		return BodySegment{Kind: SegEveryone, Text: "@" + g(13)}, true
	}
	return BodySegment{}, false
}

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b >= 0x80
}

// ResolveSegments fills mention segments with display names. keepExisting
// preserves names already frozen at send time and only fills the gaps.
func ResolveSegments(segs []BodySegment, guildID string, lookup MentionLookup, keepExisting bool) {
	if lookup == nil {
		return
	}
	for i := range segs {
		var name string
		var ok bool
		switch segs[i].Kind {
		case SegMentionUser:
			name, ok = lookup.UserName(segs[i].ID)
		case SegMentionRole:
			name, ok = lookup.RoleName(guildID, segs[i].ID)
		case SegMentionChannel:
			name, ok = lookup.ChannelName(segs[i].ID)
		default:
			continue
		}
		if !ok || name == "" {
			continue
		}
		if keepExisting && segs[i].Name != "" {
			continue
		}
		segs[i].Name = name
	}
}
