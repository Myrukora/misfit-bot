package announce

import (
	"testing"
	"time"

	"github.com/disgoorg/snowflake/v2"
)

func TestDraftKeyFormat(t *testing.T) {
	if got := draftKey("1", "2", "3"); got != "1|2|3" {
		t.Errorf("draftKey = %q, want %q", got, "1|2|3")
	}
}

func TestDraftStateTerminal(t *testing.T) {
	for _, s := range []draftState{draftArmed, draftCaptured} {
		if s.terminal() {
			t.Errorf("%v should not be terminal", s)
		}
	}
	for _, s := range []draftState{draftSent, draftCancelled, draftDiscarded, draftExpired} {
		if !s.terminal() {
			t.Errorf("%v should be terminal", s)
		}
	}
}

func TestTerminalTitle(t *testing.T) {
	cases := map[draftState]string{
		draftCancelled: "Announcement cancelled",
		draftDiscarded: "Announcement discarded",
		draftExpired:   "Announcement expired",
		draftSent:      "",
		draftArmed:     "",
		draftCaptured:  "",
	}
	for s, want := range cases {
		if got := terminalTitle(s); got != want {
			t.Errorf("terminalTitle(%v) = %q, want %q", s, got, want)
		}
	}
}

func TestDraftExpired(t *testing.T) {
	now := time.Now()
	d := &draft{state: draftArmed, expiresAt: now.Add(-time.Minute)}
	if !d.expired(now) {
		t.Error("armed draft past its window should read expired")
	}
	d.state = draftCaptured
	if !d.expired(now) {
		t.Error("captured draft past its window should read expired")
	}
	d.state = draftSent
	if d.expired(now) {
		t.Error("terminal drafts never expire")
	}
	d.state = draftArmed
	d.expiresAt = now.Add(time.Minute)
	if d.expired(now) {
		t.Error("unexpired draft reported expired")
	}
}

func TestDraftStoreLifecycle(t *testing.T) {
	m := &AnnounceModule{}
	now := time.Now().UTC()
	d := &draft{guildID: "1", channelID: "2", authorID: "3", targetID: "9", state: draftArmed, expiresAt: now.Add(time.Minute)}
	m.putDraft(d)

	// Re-arming replaces the prior draft (plan section 2.2).
	d2 := &draft{guildID: "1", channelID: "2", authorID: "3", targetID: "8", state: draftArmed, expiresAt: now.Add(time.Minute)}
	m.putDraft(d2)
	got, found := m.getDraft("1", "2", "3", now)
	if !found || got != d2 {
		t.Fatal("re-arm should replace the prior draft")
	}

	// setLifecycle records the embed message id.
	m.setLifecycle("1", "2", "3", snowflake.ID(777))
	if got.lifecycleID != 777 {
		t.Errorf("lifecycleID = %v, want 777", got.lifecycleID)
	}

	// The channel scan sees the live draft even under a DIFFERENT author's
	// key miss: that is the "only the author" refusal path.
	live, ok := m.findLiveDraftInChannel("1", "2")
	if !ok || live != d2 {
		t.Fatal("channel scan should find the live draft")
	}
	if _, ok := m.getDraft("1", "2", "4", now); ok {
		t.Error("another author must not find the draft under their own key")
	}

	// Expiry: getDraft flips to expired and removes from the store.
	later := now.Add(2 * time.Minute)
	flipped, found := m.getDraft("1", "2", "3", later)
	if !found {
		t.Fatal("getDraft should report the found draft when flipping it")
	}
	if flipped.state != draftExpired {
		t.Errorf("state = %v, want expired", flipped.state)
	}
	if _, again := m.getDraft("1", "2", "3", later); again {
		t.Error("expired draft should leave the store")
	}

	// sweepExpired catches the rest and leaves the unexpired alone.
	m.putDraft(&draft{guildID: "1", channelID: "5", authorID: "3", state: draftCaptured, expiresAt: later.Add(-time.Second)})
	m.putDraft(&draft{guildID: "1", channelID: "6", authorID: "3", state: draftArmed, expiresAt: later.Add(time.Hour)})
	flipped2 := m.sweepExpired(later)
	if len(flipped2) != 1 || flipped2[0].channelID != "5" {
		t.Fatalf("sweepExpired = %+v, want exactly channel 5", flipped2)
	}
	if _, ok := m.getDraft("1", "6", "3", later); !ok {
		t.Error("unexpired draft should survive the sweep")
	}

	// deleteDraft and clearDrafts.
	m.deleteDraft("1", "6", "3")
	if _, ok := m.getDraft("1", "6", "3", later); ok {
		t.Error("deleteDraft failed")
	}
	m.clearDrafts()
	if live, ok := m.findLiveDraftInChannel("1", "2"); ok || live != nil {
		t.Error("clearDrafts failed")
	}
}
