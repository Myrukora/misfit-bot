package announce

import (
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

// draftState is one position in the announcement lifecycle (plan section 3):
//
//	armed -> captured -> sent | cancelled | discarded | expired
//
// Terminal states end the lifecycle: the buttons come off, the draft leaves
// the store, and no further transition is possible.
type draftState int

const (
	draftArmed draftState = iota
	draftCaptured
	draftSent
	draftCancelled
	draftDiscarded
	draftExpired
)

func (s draftState) String() string {
	switch s {
	case draftArmed:
		return "armed"
	case draftCaptured:
		return "captured"
	case draftSent:
		return "sent"
	case draftCancelled:
		return "cancelled"
	case draftDiscarded:
		return "discarded"
	case draftExpired:
		return "expired"
	}
	return "unknown"
}

// terminal reports whether the state ends the lifecycle.
func (s draftState) terminal() bool {
	return s == draftSent || s == draftCancelled || s == draftDiscarded || s == draftExpired
}

// terminalTitle maps a terminal state to its lifecycle-embed title (plan
// section 6 copy table).
func terminalTitle(s draftState) string {
	switch s {
	case draftCancelled:
		return "Announcement cancelled"
	case draftDiscarded:
		return "Announcement discarded"
	case draftExpired:
		return "Announcement expired"
	}
	return ""
}

// capturedFile is one attachment snapshotted at capture time. The bytes are
// fetched immediately (plan section 4) so a later deletion of the source
// message cannot break the confirm; memory is bounded by the size caps in
// capture.go and by the draft TTL.
type capturedFile struct {
	name string
	data []byte
}

// draft is one in-flight announcement. One live draft exists per
// (guildID, channelID, authorID); re-arming replaces the prior draft.
type draft struct {
	guildID    string
	guildName  string
	channelID  string // the command channel: where the lifecycle embed lives
	authorID   string
	authorName string
	targetID   string

	state draftState

	// lifecycleID is the lifecycle embed message, edited in place through
	// every state. A button press whose message ID no longer matches is a
	// stale embed (the draft was re-armed) and is refused.
	lifecycleID snowflake.ID

	// Snapshot, filled at capture time (plan section 4).
	content     string
	embeds      []discord.Embed
	files       []capturedFile
	stickerIDs  []snowflake.ID
	sourceMsgID snowflake.ID
	// suppressEmbeds mirrors the guild setting as of capture, so the confirm
	// embed can say up front what the send will drop.
	suppressEmbeds bool
	hasPing        bool // content carries an @everyone or @here token
	hasPoll        bool
	pingedRoles    []snowflake.ID // roles the source message mentioned
	note           string         // confirm-embed warning (everyone/poll)

	// armCanPing is the arm-time Mention-@everyone capability snapshot, used
	// for the confirm-embed warning. Send re-reads the capability fresh;
	// drift between the two is possible and acceptable (plan section 6).
	armCanPing bool

	createdAt time.Time
	expiresAt time.Time
	updatedAt time.Time
}

// expired reports whether the draft is past its window at now. Terminal
// drafts never expire; the check is only meaningful for armed/captured.
func (d *draft) expired(now time.Time) bool {
	return !d.state.terminal() && now.After(d.expiresAt)
}

// draftKey is the store key. The key IS the button token (plan section 3):
// custom_ids carry the action only, and the presser's own guild/channel/user
// identify the draft.
func draftKey(guildID, channelID, authorID string) string {
	return guildID + "|" + channelID + "|" + authorID
}

// putDraft stores d, replacing any prior draft with the same key (re-arm
// semantics, plan section 2.2). The prior draft object is dropped; its stale
// embed is refused later by the lifecycleID check.
func (m *AnnounceModule) putDraft(d *draft) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.drafts == nil {
		m.drafts = map[string]*draft{}
	}
	m.drafts[draftKey(d.guildID, d.channelID, d.authorID)] = d
}

// getDraft returns the draft for the key, flipping it to expired (and
// removing it from the store) when its window has passed. found=false means
// no draft exists. When found && d.state == draftExpired the caller owns the
// embed edit (the store no longer holds the draft).
func (m *AnnounceModule) getDraft(guildID, channelID, authorID string, now time.Time) (*draft, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := draftKey(guildID, channelID, authorID)
	d, ok := m.drafts[key]
	if !ok {
		return nil, false
	}
	if d.expired(now) {
		d.state = draftExpired
		d.updatedAt = now
		delete(m.drafts, key)
	}
	return d, true
}

// findLiveDraftInChannel returns any non-terminal draft in the channel, for
// the "only the author" refusal when someone other than the draft author
// presses a lifecycle button.
func (m *AnnounceModule) findLiveDraftInChannel(guildID, channelID string) (*draft, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, d := range m.drafts {
		if d.guildID == guildID && d.channelID == channelID && !d.state.terminal() {
			return d, true
		}
	}
	return nil, false
}

// deleteDraft removes the draft for the key (arm-time failure cleanup).
func (m *AnnounceModule) deleteDraft(guildID, channelID, authorID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.drafts, draftKey(guildID, channelID, authorID))
}

// sweepExpired flips every armed/captured draft past its window and returns
// them so the caller can edit their lifecycle embeds. Driven by the module
// ticker; capture and button paths flip lazily through getDraft instead.
func (m *AnnounceModule) sweepExpired(now time.Time) []*draft {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*draft
	for key, d := range m.drafts {
		if d.expired(now) {
			d.state = draftExpired
			d.updatedAt = now
			delete(m.drafts, key)
			out = append(out, d)
		}
	}
	return out
}

// setLifecycle records the lifecycle embed message ID after the arm post.
func (m *AnnounceModule) setLifecycle(guildID, channelID, authorID string, msgID snowflake.ID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d, ok := m.drafts[draftKey(guildID, channelID, authorID)]; ok {
		d.lifecycleID = msgID
	}
}

// clearDrafts empties the store (OnUnload teardown). Terminal embeds already
// in the channel are left alone; live drafts simply stop being reachable.
func (m *AnnounceModule) clearDrafts() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.drafts = nil
}
