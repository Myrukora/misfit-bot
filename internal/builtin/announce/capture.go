package announce

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
)

// Attachment caps for the capture-time snapshot (plan section 4: "size-cap
// large attachments at capture with a clear error"). Discord's per-file cap
// at the lowest boost tier is 25 MiB; larger files only exist on boosted
// servers and would fail CreateMessage anyway. The total cap keeps the
// in-memory snapshot, which lives for the TTL window, bounded.
const (
	maxAttachmentBytes   = 25 << 20 // 25 MiB per file
	maxCaptureTotalBytes = 50 << 20 // 50 MiB per draft
)

// errAttachmentTooLarge names the oversized-attachment failure (plan Task
// 12: a named error, never a silent drop).
var errAttachmentTooLarge = fmt.Errorf("attachment too large to forward")

// captureHTTP fetches attachment bytes at capture time. Bounded timeout:
// the hook must not stall the gateway on a dead CDN connection.
var captureHTTP = &http.Client{Timeout: 30 * time.Second}

// everyoneTokenIn reports whether the content carries an @everyone or @here
// token. Both live in the "Mention @everyone, @here, and All Roles"
// permission bucket, so one detection covers the whole gate (plan section
// 2.1). Detection is a plain substring match: inside code blocks or quotes
// the token still counts, which errs toward warning rather than silent
// pings.
func everyoneTokenIn(content string) bool {
	return strings.Contains(content, "@everyone") || strings.Contains(content, "@here")
}

// copyEmbeds copies embeds field-by-field per plan section 4: the settable
// fields only (title, description, url, color, timestamp, footer, image,
// thumbnail, author, fields). Type, provider, video and flags are skipped:
// they are not settable on a re-post. Pointer fields are shared, never
// mutated, so the shallow copy is safe.
func copyEmbeds(src []discord.Embed) []discord.Embed {
	if len(src) == 0 {
		return nil
	}
	out := make([]discord.Embed, 0, len(src))
	for _, s := range src {
		out = append(out, discord.Embed{
			Title:       s.Title,
			Description: s.Description,
			URL:         s.URL,
			Timestamp:   s.Timestamp,
			Color:       s.Color,
			Footer:      s.Footer,
			Image:       s.Image,
			Thumbnail:   s.Thumbnail,
			Author:      s.Author,
			Fields:      append([]discord.EmbedField(nil), s.Fields...),
		})
	}
	return out
}

// fetchAttachment downloads one attachment's bytes, capped at
// maxAttachmentBytes+1 so an oversized file is detected instead of buffered
// whole.
func fetchAttachment(url string) ([]byte, error) {
	resp, err := captureHTTP.Get(url)
	if err != nil {
		return nil, fmt.Errorf("fetch attachment: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch attachment: status %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAttachmentBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read attachment: %w", err)
	}
	if len(data) > maxAttachmentBytes {
		return nil, fmt.Errorf("%w: over %d MiB", errAttachmentTooLarge, maxAttachmentBytes>>20)
	}
	return data, nil
}

// registerCapture wires the gateway capture hook (plan section 3).
func (m *AnnounceModule) registerCapture() {
	m.ctx.Events.AddGuildMessageCreate(func(e *events.GuildMessageCreate) {
		defer func() {
			if r := recover(); r != nil {
				m.ctx.Logger.Error("Announce: panic in capture handler: %v", r)
			}
		}()
		m.onGuildMessage(e)
	})
}

// onGuildMessage is the capture hook body: a message from the draft author in
// the command channel of an ARMED draft becomes the announcement draft. Bot
// messages, other authors, non-armed drafts and expired drafts are ignored
// (plan section 3).
func (m *AnnounceModule) onGuildMessage(e *events.GuildMessageCreate) {
	if !m.isLoaded() || e == nil || e.Message.Author.Bot {
		return
	}
	now := time.Now().UTC()
	d, found := m.getDraft(e.GuildID.String(), e.ChannelID.String(), e.Message.Author.ID.String(), now)
	if !found {
		return
	}
	if d.state == draftExpired {
		// Lazy expiry: the window passed between store insert and now.
		m.editLifecycleEmbed(d, terminalEmbed(terminalTitle(draftExpired), d.guildName), nil)
		m.journal("expired", d, "", false)
		return
	}
	if d.state != draftArmed {
		return // captured or terminal: one draft, one capture
	}
	m.capture(d, e.Message)
}

// capture snapshots the message into the draft and flips it to captured (plan
// section 4). Attachment bytes are fetched NOW so a later deletion of the
// source message cannot break the confirm. An oversized or unfetchable
// attachment aborts the capture: the draft stays armed, the lifecycle embed
// gains a named warning field, and the staff can fix and re-post.
func (m *AnnounceModule) capture(d *draft, msg discord.Message) {
	settings := announceGuildFor(m.core, d.guildID)

	var files []capturedFile
	total := 0
	var problems []string
	for _, a := range msg.Attachments {
		if a.Size > maxAttachmentBytes || total+a.Size > maxCaptureTotalBytes {
			problems = append(problems, a.Filename+" exceeds the forwarding size limit")
			continue
		}
		data, err := fetchAttachment(a.URL)
		if err != nil {
			problems = append(problems, a.Filename+": "+err.Error())
			continue
		}
		total += len(data)
		files = append(files, capturedFile{name: a.Filename, data: data})
	}
	if len(problems) > 0 {
		m.journal("capture-refused", d, "", false)
		m.ctx.Logger.Warn("announce: capture refused (draft %s): %s",
			draftKey(d.guildID, d.channelID, d.authorID), strings.Join(problems, "; "))
		warn := armedEmbed(d, discord.EmbedField{
			Name:  "Not captured",
			Value: truncateRunes(strings.Join(problems, "\n"), 1000),
		})
		m.editLifecycleEmbed(d, warn, cancelRow())
		return
	}

	d.content = msg.Content
	d.embeds = copyEmbeds(msg.Embeds)
	d.suppressEmbeds = settings.SuppressEmbeds
	d.files = files
	d.stickerIDs = nil
	for _, s := range msg.StickerItems {
		d.stickerIDs = append(d.stickerIDs, s.ID)
	}
	d.sourceMsgID = msg.ID
	d.hasPing = everyoneTokenIn(msg.Content)
	d.hasPoll = msg.Poll != nil
	d.pingedRoles = append([]snowflake.ID(nil), msg.MentionRoles...)
	d.note = everyoneWarning(d.hasPing, settings.AllowEveryone, d.armCanPing)

	now := time.Now().UTC()
	m.mu.Lock()
	d.state = draftCaptured
	d.expiresAt = now.Add(settings.TTL)
	d.updatedAt = now
	m.mu.Unlock()

	m.editLifecycleEmbed(d, capturedEmbed(d), confirmRow())
	m.journal("captured", d, msg.ID.String(), false)
}
