// Package announce implements the announcement forwarding feature as a
// compiled-in builtin: /announce arms a capture-and-confirm flow that
// forwards the author's next message in the command channel to a target
// channel, and /say posts a short message as the bot. Configuration lives in
// the core config.yml `announce:` section and is edited from the dashboard;
// the module registers no management commands.
package announce

import (
	"sync"

	"github.com/disgoorg/disgo/discord"

	corecfg "github.com/misfit/bot/config"

	"github.com/misfit/bot/commands"
	"github.com/misfit/bot/modules"
)

// AnnounceModule is the builtin entry struct. Mutable state is guarded by
// mu: gateway event goroutines and slash dispatch hit it concurrently.
type AnnounceModule struct {
	mu   sync.RWMutex
	ctx  *modules.Context
	core *corecfg.Config
	ok   bool // OnLoad completed
}

// New is the builtin entry symbol. It MUST return the modules.Module
// interface type — the loader asserts the exact signature func() Module.
func New() modules.Module {
	return &AnnounceModule{}
}

func (m *AnnounceModule) Name() string    { return "announce" }
func (m *AnnounceModule) Version() string { return "1.0.0" }
func (m *AnnounceModule) Description() string {
	return "Announcements: /announce forwards a composed message to a target channel; /say posts a short message"
}
func (m *AnnounceModule) Author() string         { return "misfit-bot" }
func (m *AnnounceModule) Dependencies() []string { return nil }

// SlashCommands exposes the module's user-facing commands. All configuration
// lives in the dashboard and the announce: config section; this module
// registers no management commands.
func (m *AnnounceModule) SlashCommands() []commands.SlashCommand {
	return []commands.SlashCommand{
		{
			Name:         "say",
			Description:  "Post a short message as the bot",
			Category:     "Announce",
			Usage:        "say <text> [channel]",
			RequiredPerm: discord.PermissionManageMessages,
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionString{
					Name: "text", Description: "Message to post", Required: true,
				},
				discord.ApplicationCommandOptionChannel{
					Name: "channel", Description: "Channel to post in (default: this one)",
					ChannelTypes: sayChannelTypes,
				},
			},
			Execute: m.sayCommand,
		},
	}
}

// OnLoad stores the module context and the core config handle. Settings are
// read live from the core config on every command (GetAnnounce), so a
// dashboard write takes effect without a restart. The capture hook and the
// button router register here once those tasks land.
func (m *AnnounceModule) OnLoad(ctx *modules.Context) error {
	core, _ := ctx.CoreConfig.(*corecfg.Config)

	m.mu.Lock()
	m.ctx = ctx
	m.core = core
	m.ok = true
	m.mu.Unlock()

	ctx.Logger.Info("Announce module loaded (default-on; per-guild settings in the announce: config section)")
	return nil
}

// OnUnload marks the module unloaded. Draft-store and ticker teardown arrive
// with the capture task.
func (m *AnnounceModule) OnUnload() error {
	m.mu.Lock()
	m.ok = false
	m.mu.Unlock()
	return nil
}

// isLoaded gates entry points after unload.
func (m *AnnounceModule) isLoaded() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.ok
}
