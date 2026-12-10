package announce

import (
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/misfit/bot/commands"
	"github.com/misfit/bot/embed"
)

// maxSayLength mirrors Discord's message content cap. /say rejects over-length
// input instead of chunking: splitting small talk into consecutive messages
// would spam the channel.
const maxSayLength = 2000

// sayChannelTypes are the channel types /say accepts. The slash option filters
// the picker to these AND the runtime check re-validates the cached channel
// (the picker filter is a UX nicety, not a security boundary).
var sayChannelTypes = []discord.ChannelType{
	discord.ChannelTypeGuildText,
	discord.ChannelTypeGuildNews,
	discord.ChannelTypeGuildNewsThread,
	discord.ChannelTypeGuildPublicThread,
	discord.ChannelTypeGuildPrivateThread,
}

func sayChannelTypeOK(t discord.ChannelType) bool {
	for _, ok := range sayChannelTypes {
		if t == ok {
			return true
		}
	}
	return false
}

// sayValidate is the pure preflight for /say: empty text and over-length are
// the only input-shaped failures. Returns the user-facing message, "" when ok.
func sayValidate(text string) string {
	if strings.TrimSpace(text) == "" {
		return "Nothing to say."
	}
	if len([]rune(text)) > maxSayLength {
		return "That message is too long for /say. Keep it under 2000 characters."
	}
	return ""
}

// sayAllowedMentions is /say's mention policy: roles and users parse, everyone
// never does, so a typed @everyone or @here stays inert text.
func sayAllowedMentions() *discord.AllowedMentions {
	return &discord.AllowedMentions{Parse: []discord.AllowedMentionType{
		discord.AllowedMentionTypeRoles,
		discord.AllowedMentionTypeUsers,
	}}
}

func sayError(msg string) discord.Embed {
	return discord.NewEmbed().
		WithTitle("Say").
		WithDescription(msg).
		WithColor(embed.ColorError)
}

// sayCommand posts a short message as the bot: verbatim markdown, role and
// user mentions parsed, @everyone never. Same-channel posts answer through the
// interaction itself (one message, no confirmation); cross-channel posts go
// through REST and confirm where the command was run.
func (m *AnnounceModule) sayCommand(ctx *commands.Context) error {
	if !m.isLoaded() {
		return nil
	}
	var text, target string
	if len(ctx.Args) > 0 {
		text = ctx.Args[0]
	}
	target = ctx.ChannelID
	if len(ctx.Args) > 1 && strings.TrimSpace(ctx.Args[1]) != "" {
		target = strings.TrimSpace(ctx.Args[1])
	}
	if msg := sayValidate(text); msg != "" {
		return ctx.Respond(sayError(msg))
	}
	chID, err := snowflake.Parse(target)
	if err != nil {
		return ctx.Respond(sayError("Pick a text channel or thread."))
	}
	if ch := ctx.Bot.GetCachedChannel(target); ch == nil || !sayChannelTypeOK(ch.Type()) {
		return ctx.Respond(sayError("Pick a text channel or thread."))
	}
	mc := discord.MessageCreate{Content: text, AllowedMentions: sayAllowedMentions()}

	if ctx.RespondMessage != nil && target == ctx.ChannelID {
		// The interaction response IS the message: no confirmation follows.
		_, err := ctx.RespondMessage(mc)
		return err
	}
	if m.ctx == nil || m.ctx.Rest == nil {
		return ctx.Respond(sayError("I can't post right now."))
	}
	if _, err := m.ctx.Rest.CreateMessage(chID, mc); err != nil {
		return ctx.Respond(sayError("I can't post that message."))
	}
	if target == ctx.ChannelID {
		return nil // web/virtual same-channel: the REST message is the response
	}
	return ctx.Respond(saySentEmbed(ctx, target))
}

func saySentEmbed(ctx *commands.Context, target string) discord.Embed {
	e := discord.NewEmbed().
		WithTitle("Say").
		WithDescription("Posted to <#" + target + ">.").
		WithColor(embed.ColorSuccess).
		WithTimestamp(time.Now().UTC())
	if g := ctx.Bot.GetCachedGuild(ctx.GuildID); g != nil {
		e = e.WithFooter(g.Name, "")
	}
	return e
}
