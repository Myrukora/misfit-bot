package cleanup

import (
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	"github.com/misfit/bot/commands"
	"github.com/misfit/bot/modules"
)

type deferredCleanupLogger struct{}

func (deferredCleanupLogger) Debug(string, ...any) {}
func (deferredCleanupLogger) Info(string, ...any)  {}
func (deferredCleanupLogger) Warn(string, ...any)  {}
func (deferredCleanupLogger) Error(string, ...any) {}

type deferredCleanupBot struct{ commands.Interface }

func (deferredCleanupBot) GetSelfUserID() string { return "999" }

type deferredCleanupRest struct {
	rest.Rest
	messages []discord.Message
	deleted  []snowflake.ID
}

func (r *deferredCleanupRest) GetMessages(_ snowflake.ID, _ snowflake.ID, before snowflake.ID, _ snowflake.ID, limit int, _ ...rest.RequestOpt) ([]discord.Message, error) {
	start := 0
	if before != 0 {
		for start < len(r.messages) && r.messages[start].ID >= before {
			start++
		}
	}
	if start >= len(r.messages) {
		return nil, nil
	}
	if limit <= 0 || limit > len(r.messages)-start {
		limit = len(r.messages) - start
	}
	return append([]discord.Message(nil), r.messages[start:start+limit]...), nil
}

func (r *deferredCleanupRest) DeleteMessage(_ snowflake.ID, id snowflake.ID, _ ...rest.RequestOpt) error {
	r.deleted = append(r.deleted, id)
	return nil
}

func (r *deferredCleanupRest) BulkDeleteMessages(_ snowflake.ID, ids []snowflake.ID, _ ...rest.RequestOpt) error {
	r.deleted = append(r.deleted, ids...)
	return nil
}

func (r *deferredCleanupRest) CreateFollowupMessage(_ snowflake.ID, _ string, _ discord.MessageCreate, _ ...rest.RequestOpt) (*discord.Message, error) {
	for _, id := range r.deleted {
		if id == 105 {
			return nil, &rest.Error{Code: 10008, Message: "Unknown Message"}
		}
	}
	return &discord.Message{ID: 106}, nil
}

func TestCleanupSkipsDeferredResponse(t *testing.T) {
	now := time.Now()
	messages := []discord.Message{
		{ID: 105, ChannelID: 200, Author: discord.User{ID: 999, Bot: true}, Content: "Misfit is thinking...", CreatedAt: now, Flags: discord.MessageFlagLoading},
		{ID: 104, ChannelID: 200, Author: discord.User{ID: 999, Bot: true}, Content: "hello", CreatedAt: now.Add(-time.Minute)},
	}

	for _, subcommand := range []string{"messages", "bot", "self"} {
		t.Run(subcommand, func(t *testing.T) {
			r := &deferredCleanupRest{messages: messages}
			m := &CleanupModule{ctx: &modules.Context{
				Rest:   r,
				Logger: deferredCleanupLogger{},
				Bot:    deferredCleanupBot{},
			}}
			var respondErr error
			ctx := &commands.Context{
				ChannelID: "200",
				Args:      []string{subcommand, "1"},
				Respond: func(embeds ...discord.Embed) error {
					_, respondErr = r.CreateFollowupMessage(1, "token", discord.MessageCreate{Embeds: embeds})
					return respondErr
				},
			}

			if err := m.SlashCommands()[0].Execute(ctx); err != nil {
				t.Fatalf("cleanup execute: %v", err)
			}
			if len(r.deleted) != 1 || r.deleted[0] != 104 {
				t.Fatalf("deleted IDs = %v, want only normal message 104", r.deleted)
			}
			if respondErr != nil {
				t.Fatalf("response failed: %v", respondErr)
			}
		})
	}
}
