package modules

import (
	"context"
	"iter"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
	"github.com/misfit/bot/logger"
)

// fakeConn records the calls JoinVoice makes on it.
type fakeConn struct {
	voice.Conn // embedded nil: anything unexercised panics loudly

	opened bool
	closed bool
}

func (f *fakeConn) Open(context.Context, snowflake.ID, bool, bool) error {
	f.opened = true
	return nil
}

func (f *fakeConn) Close(context.Context) { f.closed = true }

// fakeManager hands out fakeConns and records their order.
type fakeManager struct {
	voice.Manager // embedded nil

	mu    sync.Mutex
	conns []*fakeConn
}

func (f *fakeManager) CreateConn(snowflake.ID) voice.Conn {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := &fakeConn{}
	f.conns = append(f.conns, c)
	return c
}

func (f *fakeManager) snapshot() []*fakeConn {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*fakeConn(nil), f.conns...)
}

func testVoiceManager(t *testing.T) (*VoiceManager, *fakeManager) {
	t.Helper()
	fm := &fakeManager{}
	l, err := logger.New(t.TempDir(), "", "debug", false)
	if err != nil {
		t.Fatalf("logger.New: %v", err)
	}
	t.Cleanup(l.Close)
	return NewVoiceManager(fm, l), fm
}

// A join must release any voice state Discord still holds BEFORE creating the
// conn that will occupy the channel.
//
// Discord only sends VOICE_STATE_UPDATE/VOICE_SERVER_UPDATE when something
// changes. If a previous connect died mid-handshake the bot is left moved into
// the channel with no local conn, so an identical join changes nothing, no
// events arrive, and Open blocks until its deadline — which made the first
// failed join break every later one.
func TestJoinClearsStaleVoiceStateFirst(t *testing.T) {
	defer func(d time.Duration) { voiceStateSettle = d }(voiceStateSettle)
	voiceStateSettle = time.Millisecond

	vm, fm := testVoiceManager(t)

	if err := vm.JoinVoice("123456789012345678", "222222222222222222"); err != nil {
		t.Fatalf("JoinVoice: %v", err)
	}

	conns := fm.snapshot()
	if len(conns) != 2 {
		t.Fatalf("got %d conns, want 2 (one throwaway leave, one real join)", len(conns))
	}

	// The first conn is the bare leave: closed and never opened.
	if !conns[0].closed {
		t.Error("the throwaway conn was never closed, so no leave was sent")
	}
	if conns[0].opened {
		t.Error("the throwaway conn was opened; it must only send a leave")
	}

	// The second conn is the real join: opened and not closed.
	if !conns[1].opened {
		t.Fatal("the real conn was never opened")
	}
	if conns[1].closed {
		t.Error("the real conn was closed during the join")
	}
}

// The stale-state trip must not run when the guild is already in the target
// channel, or every repeated join would bounce the bot out and back.
func TestJoinSameChannelSkipsTeardown(t *testing.T) {
	defer func(d time.Duration) { voiceStateSettle = d }(voiceStateSettle)
	voiceStateSettle = time.Millisecond

	vm, fm := testVoiceManager(t)
	const guild, channel = "123456789012345678", "222222222222222222"

	if err := vm.JoinVoice(guild, channel); err != nil {
		t.Fatalf("first JoinVoice: %v", err)
	}
	before := len(fm.snapshot())

	if err := vm.JoinVoice(guild, channel); err != nil {
		t.Fatalf("second JoinVoice: %v", err)
	}
	if got := len(fm.snapshot()); got != before {
		t.Fatalf("a repeated join created %d more conns; it should be a no-op", got-before)
	}
}

// Switching channels must tear the old conn down before the stale-state clear
// and the fresh join, so the leave cannot land on the joining conn (disgo
// v0.19.6 has no guard for that; fixed upstream in PR #698).
func TestJoinChannelSwitchOrder(t *testing.T) {
	defer func(d time.Duration) { voiceStateSettle = d }(voiceStateSettle)
	voiceStateSettle = time.Millisecond

	vm, fm := testVoiceManager(t)
	const guild = "123456789012345678"

	if err := vm.JoinVoice(guild, "111111111111111111"); err != nil {
		t.Fatalf("first JoinVoice: %v", err)
	}
	first := fm.snapshot()

	if err := vm.JoinVoice(guild, "222222222222222222"); err != nil {
		t.Fatalf("switch JoinVoice: %v", err)
	}
	all := fm.snapshot()
	// The first join spent two conns (throwaway leave + real), so the switch
	// adds a second pair: 4 in total.
	if len(all) != 4 {
		t.Fatalf("got %d conns, want 4 (first join's pair + switch's pair)", len(all))
	}
	if !first[1].closed {
		t.Error("the original conn was not closed when switching channels")
	}
	if !all[2].closed || all[2].opened {
		t.Error("the throwaway leave conn was not used correctly")
	}
	if !all[3].opened {
		t.Error("the new channel's conn was never opened")
	}
}

// Compile-time proof the fakes still satisfy disgo's interfaces.
var (
	_ voice.Manager = (*fakeManager)(nil)
	_ voice.Conn    = (*fakeConn)(nil)
)

// keep gateway imported for the embedded-interface contract above
var _ = gateway.IntentGuildVoiceStates
var _ iter.Seq[int]
