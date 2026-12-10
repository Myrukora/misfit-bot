// Package announce implements the announcement forwarding feature as a
// compiled-in builtin: /announce arms a capture-and-confirm flow that
// forwards the author's next message in the command channel to a target
// channel, and /say posts a short message as the bot. Configuration lives in
// the core config.yml `announce:` section and is edited from the dashboard;
// the module registers no management commands.
package announce

import (
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"

	corecfg "github.com/misfit/bot/config"

	"github.com/misfit/bot/commands"
	"github.com/misfit/bot/modules"
)

// AnnounceModule is the builtin entry struct. Mutable state is guarded by
// mu: gateway event goroutines, slash dispatch, the expiry sweep ticker, and
// the dashboard config reader hit it concurrently.
type AnnounceModule struct {
	mu   sync.RWMutex
	ctx  *modules.Context
	core *corecfg.Config
	ok   bool // OnLoad completed

	// drafts holds live announcement drafts keyed by draftKey
	// (guild|channel|author); one active draft per key.
	drafts map[string]*draft

	// ticker drives the expiry sweep (plan section 3); closing done stops
	// the sweep goroutine on OnUnload.
	ticker *time.Ticker
	done   chan struct{}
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
			Name:         "announce",
			Description:  "Forward a composed message to another channel",
			Category:     "Announce",
			Usage:        "announce <channel>",
			RequiredPerm: discord.PermissionManageMessages,
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionChannel{
					Name:         "channel",
					Description:  "Channel to send the announcement to",
					Required:     true,
					ChannelTypes: sayChannelTypes,
				},
			},
			Execute: m.announceCommand,
		},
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
	// (Re)start the expiry sweep; OnLoad can run again after OnUnload.
	if m.ticker != nil {
		m.ticker.Stop()
	}
	m.ticker = time.NewTicker(sweepInterval)
	m.done = make(chan struct{})
	done := m.done
	m.mu.Unlock()

	go m.sweepLoop(done)

	// Gateway hooks: capture (the staff's next message) and the lifecycle
	// button router. Both are panic-guarded inside their registration.
	m.registerCapture()
	m.registerButtons()

	ctx.Logger.Info("Announce module loaded (default-on; per-guild settings in the announce: config section)")
	return nil
}

// sweepInterval is the expiry sweep period. Capture and button paths also
// check expiry lazily on every access; the ticker only keeps the lifecycle
// embeds honest while nobody interacts (plan section 3).
const sweepInterval = 30 * time.Second

// sweepLoop flips expired drafts and edits their lifecycle embeds until done
// is closed. It runs on its own goroutine for the module lifetime.
func (m *AnnounceModule) sweepLoop(done <-chan struct{}) {
	for {
		select {
		case <-done:
			return
		case now := <-m.ticker.C:
			for _, d := range m.sweepExpired(now.UTC()) {
				m.editLifecycleEmbed(d, terminalEmbed(terminalTitle(draftExpired), d.guildName), nil)
				m.journal("expired", d, "", false)
			}
		}
	}
}

// OnUnload marks the module unloaded, stops the expiry sweep, and drops the
// draft store. Live lifecycle embeds keep their buttons but the router is
// gone, so presses resolve to "no longer active" through the store miss.
func (m *AnnounceModule) OnUnload() error {
	m.mu.Lock()
	m.ok = false
	if m.ticker != nil {
		m.ticker.Stop()
		m.ticker = nil
	}
	if m.done != nil {
		close(m.done)
		m.done = nil
	}
	m.drafts = nil
	m.mu.Unlock()
	return nil
}

// isLoaded gates entry points after unload.
func (m *AnnounceModule) isLoaded() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.ok
}
