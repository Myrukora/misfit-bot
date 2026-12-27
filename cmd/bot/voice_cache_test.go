package main

import (
	"testing"

	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/gateway"
)

// The voice-state cache is what makes "/voice join" with no channel argument
// work: it resolves the caller's current channel from the cache. It also backs
// the recorder's auto-stop, which counts the humans still in the room.
//
// Dropping the flag is silent at compile time — the bot still starts and every
// other command works — and the only symptom is that join always answers "give
// a channel, or join one first" no matter where the caller is standing. That
// regression shipped once, so it is pinned here.
func TestVoiceStateCacheIsEnabled(t *testing.T) {
	var mask cache.Flags
	for _, f := range requiredCacheFlags() {
		mask |= f
	}
	if mask&cache.FlagVoiceStates == 0 {
		t.Fatal("FlagVoiceStates is missing: /voice join cannot resolve the caller's channel and auto-stop sees an empty guild")
	}
}

// The dashboard enumerates channels and emojis; losing either empties a picker.
func TestDashboardCacheFlagsAreEnabled(t *testing.T) {
	var mask cache.Flags
	for _, f := range requiredCacheFlags() {
		mask |= f
	}
	required := map[string]cache.Flags{
		"FlagChannels": cache.FlagChannels,
		"FlagEmojis":   cache.FlagEmojis,
		"FlagMembers":  cache.FlagMembers,
		"FlagRoles":    cache.FlagRoles,
		"FlagGuilds":   cache.FlagGuilds,
	}
	for name, flag := range required {
		if mask&flag == 0 {
			t.Errorf("%s is missing: the feature that reads it will silently see no data", name)
		}
	}
}

// The voice-state intent must also be requested, or the gateway never sends the
// events that populate the cache and fire the recorder's departure handling.
func TestVoiceStateIntentIsRequested(t *testing.T) {
	mask := gatewayIntents(nil)
	if mask&gateway.IntentGuildVoiceStates == 0 {
		t.Fatal("IntentGuildVoiceStates is not requested: voice states never arrive")
	}
}
