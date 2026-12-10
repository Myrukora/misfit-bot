package announce

import (
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
)

// sampleEmbeds builds n captured embeds, the shape copyEmbeds produces.
func sampleEmbeds(n int) []discord.Embed {
	out := make([]discord.Embed, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, discord.NewEmbed().WithTitle("preview").WithDescription("link card"))
	}
	return out
}

// TestForwardEmbedsSuppressed is the regression test for the bug where the
// suppress_embeds setting appeared to do nothing: captured embeds are explicit
// payload, so posting them alongside MessageFlagSuppressEmbeds still shows
// them in full. The forward must drop them from the send.
func TestForwardEmbedsSuppressed(t *testing.T) {
	d := &draft{embeds: sampleEmbeds(2)}

	embeds, dropped := forwardEmbeds(d, true)
	if len(embeds) != 0 {
		t.Errorf("suppressed forward still posts %d embeds", len(embeds))
	}
	if dropped != 2 {
		t.Errorf("dropped = %d, want 2", dropped)
	}

	// The source snapshot is untouched, so a later re-read still knows what
	// was there.
	if len(d.embeds) != 2 {
		t.Errorf("draft lost its captured embeds: %d", len(d.embeds))
	}
}

func TestForwardEmbedsKeptWhenNotSuppressed(t *testing.T) {
	d := &draft{embeds: sampleEmbeds(2)}
	embeds, dropped := forwardEmbeds(d, false)
	if len(embeds) != 2 {
		t.Errorf("unsuppressed forward posts %d embeds, want 2", len(embeds))
	}
	if dropped != 0 {
		t.Errorf("dropped = %d, want 0", dropped)
	}
}

func TestForwardEmbedsSuppressedWithNoEmbeds(t *testing.T) {
	embeds, dropped := forwardEmbeds(&draft{}, true)
	if len(embeds) != 0 || dropped != 0 {
		t.Errorf("embed-less draft: embeds=%d dropped=%d, want 0/0", len(embeds), dropped)
	}
}

// TestCaptureEmbedReportsDrop covers the confirm state telling staff up front
// what will not be sent.
func TestCaptureEmbedReportsDrop(t *testing.T) {
	d := &draft{targetID: "123", embeds: sampleEmbeds(1), suppressEmbeds: true}
	e := capturedEmbed(d)
	if !fieldContains(e, "Embeds", "1 embed will not be sent") {
		t.Errorf("confirm embed does not report the dropped embed: %+v", e.Fields)
	}

	// Not suppressed: no such field.
	d2 := &draft{targetID: "123", embeds: sampleEmbeds(1)}
	if fieldNamed(capturedEmbed(d2), "Embeds") {
		t.Error("confirm embed warns about embeds when suppression is off")
	}
}

func TestSentEmbedReportsDropped(t *testing.T) {
	d := &draft{targetID: "123"}
	e := sentEmbed(d, "https://discord.com/x", false, 2)
	if !fieldContains(e, "Embeds", "2 embeds not sent") {
		t.Errorf("sent embed does not report the drop: %+v", e.Fields)
	}
	if fieldNamed(sentEmbed(d, "https://discord.com/x", false, 0), "Embeds") {
		t.Error("sent embed warns about embeds when nothing was dropped")
	}
}

func TestEmbedCount(t *testing.T) {
	if got := embedCount(1); got != "1 embed" {
		t.Errorf("embedCount(1) = %q", got)
	}
	if got := embedCount(3); got != "3 embeds" {
		t.Errorf("embedCount(3) = %q", got)
	}
}

func fieldNamed(e discord.Embed, name string) bool {
	for _, f := range e.Fields {
		if f.Name == name {
			return true
		}
	}
	return false
}

func fieldContains(e discord.Embed, name, want string) bool {
	for _, f := range e.Fields {
		if f.Name == name && strings.Contains(f.Value, want) {
			return true
		}
	}
	return false
}
