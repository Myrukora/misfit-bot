package commands

import (
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/misfit/bot/permissions"
)

// SlashCommand is one registered slash command. The bot exposes only slash
// commands: Discord's message-content policy forbids prefix commands, and the
// Message Content intent is no longer requested for them.
type SlashCommand struct {
	Name           string
	Description    string
	Category       string
	Usage          string // human-readable usage for /help, e.g. "help [command]"
	Options        []discord.ApplicationCommandOption
	RequiredPerm   discord.Permissions
	OwnerOnly      bool
	SuperOwnerOnly bool
	Execute        func(ctx *Context) error
	// RawModal is offered the interaction BEFORE the automatic deferral and
	// only after the permission gates pass. Returning true means it answered
	// with a modal via ctx.Modal and Execute must be skipped — a modal is only
	// valid as the INTERACTION'S INITIAL response, which is why this cannot be
	// done from Execute (the dispatcher has already deferred by then).
	//
	// Implementations must return false when they do not want to prompt, and
	// must treat ctx.Modal errors as a failed prompt (never as "already
	// answered"). Nil for every command that never needs a modal.
	RawModal func(ctx *Context) bool
}

type Context struct {
	Bot       Interface
	ChannelID string
	GuildID   string
	Author    discord.User
	Args      []string
	Web       bool // true: invoked outside Discord (MCP virtual context; historically the web dashboard)
	Respond   func(embeds ...discord.Embed) error
	ReplyText func(text string) error
	// RespondWithFiles sends a follow-up with attachments (and optional
	// embeds). Nil for MCP-executed commands, which cannot attach files;
	// callers must fall back to Respond.
	RespondWithFiles func(files []*discord.File, embeds ...discord.Embed) error
	// RespondMessage answers with an arbitrary message (content, embeds,
	// components) and returns the created message so the caller can edit it
	// in place later. Only valid for Discord-dispatched invocations; Nil for
	// MCP-executed commands, which callers must detect and fall back from.
	RespondMessage func(mc discord.MessageCreate) (*discord.Message, error)
	// Modal sends a modal as the interaction's INITIAL response. It is only
	// valid inside RawModal (the dispatcher has not deferred yet); it is nil
	// everywhere else, including Execute and MCP execution. Callers that want
	// to prompt must check for nil rather than assuming it exists.
	Modal func(modal discord.ModalCreate) error
}

// Auto-delete rule (enforced by the dispatcher in cmd/bot/main.go):
// the bot auto-deletes ONLY error-colored embeds (red, embed.ColorError) after
// 7 seconds. Every other response — success, info, warning, usage listings,
// status reports, plain text — stays on screen permanently. There is no
// per-command "preserve" opt-in because non-errors never auto-delete anyway.

// ModuleSlashCommands groups a loaded module's slash commands under the
// module's name. /help uses it to list each module's commands in a category
// named after the module (e.g. cleanup's commands appear under "Cleanup").
type ModuleSlashCommands struct {
	Name     string
	Commands []SlashCommand
}

// CommandResult is the captured outcome of a web-executed command. Respond()
// output lands in Title/Description (Color is the first embed's color), and
// ReplyText() output in Text. Everything else (Discord-only side effects) is
// the command's own business.
type CommandResult struct {
	Title       string
	Description string
	Color       int
	Text        string
}

type Interface interface {
	IsOwner(userID string) bool
	IsElevated(userID string) bool
	CanUse(userID string, perms discord.Permissions, requiredPerm discord.Permissions, ownerOnly bool, guildOwnerID string) bool
	GetUserPermissions(userID string, guildID string) discord.Permissions
	GetGuildOwnerID(guildID string) string
	GetSelfUserID() string
	GetName() string
	GetVersion() string
	GetOwnerID() string
	GetToS() string
	GetPrivacy() string
	SetConfig(key, value string) error
	GetConfigDir() string
	GetLoadedModuleNames() []string
	LoadModule(name string) error
	UnloadModule(name string) error
	ReloadModule(name string) error
	UnloadAllModules() error
	GetModuleManager() interface{}
	GetUpdater() interface{}
	// CommandOverrides returns the per-command override store (nil when the
	// feature is disabled). Enabling it is a one-liner in main(); dispatchers
	// and the dashboard read through this accessor.
	CommandOverrides() *CommandOverrides
	GetAllModuleSlashCommandsByModule() []ModuleSlashCommands // module name → its slash commands, in load order
	GetAvailableModuleNames() []string
	// IsBuiltinModule reports whether a module is a compiled-in feature
	// (cleanup/tickets) rather than a dynamic Lua/Python module.
	IsBuiltinModule(name string) bool
	// SetEnabledModule persists the enabled_modules config for a builtin.
	// Applying takes effect on the next restart.
	SetEnabledModule(name string, enabled bool) error
	GetPermissionManager() *permissions.Manager
	SetPresence(activityType string, status, text string) error
	GetLatency() string
	Shutdown()
	Restart()
	GetCachedMember(guildID, userID string) *discord.Member
	GetCachedGuild(guildID string) *discord.Guild
	GetCachedRole(guildID, roleID string) *discord.Role
	GetCachedChannel(channelID string) discord.GuildChannel
	GetMemberRoles(guildID, userID string) []discord.Role
	// MemberIntentEnabled reports whether the active gateway connection has
	// the Server Members intent. Without it member/role caches and per-guild
	// permission lookups are unavailable; the dashboard runs owner/elevated
	// only (gated mode) and permission-checked commands deny non-elevated
	// users. Reflects the ACTUAL connected intents, including an automatic
	// drop when Discord rejects a privileged intent (close code 4014).
	MemberIntentEnabled() bool
	// MessageContentEnabled reports whether the Message Content intent is
	// active. Without it guild message text/attachments are empty: content
	// features (the image filter, ticket transcripts) are unavailable; slash
	// commands are unaffected.
	MessageContentEnabled() bool
	GetClient() interface{}
	GetStartTime() time.Time
	StatusRateLimit(userID string) (allowed bool, wait time.Duration) // dashboard rate-limit panel (non-mutating)
	ResetRateLimit(userID string)                                     // dashboard rate-limit panel
	// ExecuteCommand runs a registered slash command (core or any loaded
	// module) with a virtual context whose responses are captured instead of
	// posted to Discord. Permission checks mirror the Discord dispatcher:
	// SuperOwnerOnly commands are ALWAYS denied remotely; OwnerOnly requires
	// the requesting user to be owner or elevated.
	// channelID is optional ("" = no channel context); when set it must be a
	// cached channel of guildID.
	ExecuteCommand(name string, args []string, guildID, channelID, asUserID string) (CommandResult, error)
}

var CoreSlashCommands []SlashCommand

func RegisterCoreSlash(cmd SlashCommand) {
	CoreSlashCommands = append(CoreSlashCommands, cmd)
}

// VoiceConnector is the optional voice surface a command needs to move the bot
// between channels. It is a separate interface rather than more methods on
// Interface so that fakes and MCP virtual contexts do not have to grow a voice
// implementation they will never use: callers type-assert and degrade with a
// clear message when the capability is absent.
type VoiceConnector interface {
	// VoiceJoin moves the bot into channelID, leaving any other channel first.
	VoiceJoin(guildID, channelID string) error
	// VoiceLeave disconnects the bot from the guild's voice channel.
	VoiceLeave(guildID string) error
	// VoiceConnected reports whether the bot is currently connected.
	VoiceConnected(guildID string) bool
	// VoiceChannelOf returns the channel a user is currently in, or "" when the
	// voice-state cache does not know. This is what lets "/voice join" with no
	// argument mean "bring it to me".
	VoiceChannelOf(guildID, userID string) string
}

// VoiceOf returns the bot's voice capability, or false when the running
// implementation has none (tests, MCP virtual contexts).
func VoiceOf(bot Interface) (VoiceConnector, bool) {
	vc, ok := bot.(VoiceConnector)
	return vc, ok && vc != nil
}
