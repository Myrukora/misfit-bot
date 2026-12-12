package imagefilter

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// blockingOnceEmbedder blocks the FIRST Embed call — so a test can pin the
// worker mid-job — and delegates every later call to deterministic vectors.
type blockingOnceEmbedder struct {
	fakeEmbedder
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingOnceEmbedder) Embed(tensor []float32) ([]float32, error) {
	b.once.Do(func() {
		close(b.started)
		<-b.release
	})
	return b.fakeEmbedder.Embed(tensor)
}

// recordingLogger captures log lines (unformatted) so tests can pin what got
// reported. The format string alone is enough for substring assertions.
type recordingLogger struct {
	mu    sync.Mutex
	lines []string
}

func (l *recordingLogger) add(level, msg string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, level+": "+msg)
}

func (l *recordingLogger) Debug(msg string, _ ...any) { l.add("debug", msg) }
func (l *recordingLogger) Info(msg string, _ ...any)  { l.add("info", msg) }
func (l *recordingLogger) Warn(msg string, _ ...any)  { l.add("warn", msg) }
func (l *recordingLogger) Error(msg string, _ ...any) { l.add("error", msg) }

var _ interface {
	Debug(string, ...any)
	Info(string, ...any)
	Warn(string, ...any)
	Error(string, ...any)
} = (*recordingLogger)(nil)

// has reports whether any captured line contains substr.
func (l *recordingLogger) has(substr string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range l.lines {
		if strings.Contains(line, substr) {
			return true
		}
	}
	return false
}

// waitUntil polls cond until it holds, failing the test after 2s.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestGrabFetchesAtEventTime pins the fetch-before-delete fix: a job grabbed
// while the worker is busy with an EARLIER job must still have its bytes
// downloaded at event time. Pre-fix the worker fetched everything itself, so
// job 2's bytes could only arrive after job 1 finished — the window a fast
// deletion exploits (staff triage beats any async fetch, every time).
func TestGrabFetchesAtEventTime(t *testing.T) {
	m, cfg, imgs, _ := newTestManager(t)
	blk := &blockingOnceEmbedder{
		fakeEmbedder: fakeEmbedder{inputSize: 224, dim: 8},
		started:      make(chan struct{}),
		release:      make(chan struct{}),
	}
	m.loadFn = func(dataDir, variant string) (embedder, error) { return blk, nil }
	m.startWorker()
	defer m.stopWorker()

	if err := m.SetGuildEnabled("g1", true); err != nil {
		t.Fatal(err)
	}
	ref := smallPNG(t, 64, 64, rgbaOf(200, 30, 30))
	if _, _, err := imgs.Add("g1", ref, "ref.png"); err != nil {
		t.Fatal(err)
	}
	set := defaultGuildConfig()
	set.Enabled = true
	set.Threshold = 0.95
	set.Punishment = PunishMute
	if err := cfg.SetGuildConfig("g1", set); err != nil {
		t.Fatal(err)
	}
	var punished atomic.Int32
	m.punishFn = func(j job, score float64, gc GuildConfig) { punished.Add(1) }

	var fetched atomic.Int32
	m.fetchFn = func(url string) ([]byte, error) {
		fetched.Add(1)
		return ref, nil
	}

	m.grab(job{guildID: "g1", channelID: "c", messageID: "m1", authorID: "u1", imageURL: "https://cdn.discordapp.com/one.png"})
	<-blk.started // the worker is now stuck inside job 1's embed

	// Job 2 arrives while the worker is busy. Its bytes must be downloaded
	// NOW — not after job 1 finishes (that wait is the deletion window).
	m.grab(job{guildID: "g1", channelID: "c", messageID: "m2", authorID: "u1", imageURL: "https://cdn.discordapp.com/two.png"})
	waitUntil(t, "job 2 fetched at event time", func() bool { return fetched.Load() == 2 })
	if n := punished.Load(); n != 0 {
		t.Fatalf("punished = %d while the worker is blocked on job 1", n)
	}
	// Both jobs are queued carrying their bytes: the budget must show both.
	if got, want := m.queuedImageBytes.Load(), 2*int64(len(ref)); got != want {
		t.Errorf("queued image bytes = %d, want %d (both jobs carry their bytes)", got, want)
	}

	close(blk.release)
	m.drainForTest(t, 2)
	if n := punished.Load(); n != 2 {
		t.Errorf("punished = %d, want 2", n)
	}
	if got := m.queuedImageBytes.Load(); got != 0 {
		t.Errorf("queued image bytes = %d after drain, want 0", got)
	}
}

// TestGrabFallsBackWhenPrefetchPoolSaturated pins the safety valve: when all
// prefetch slots are busy, a new grab degrades to the old path (the worker
// fetches by URL) instead of dropping the detection.
func TestGrabFallsBackWhenPrefetchPoolSaturated(t *testing.T) {
	m, cfg, _, _ := newTestManager(t)
	m.startWorker()
	defer m.stopWorker()

	if err := m.SetGuildEnabled("g1", true); err != nil {
		t.Fatal(err)
	}
	set := defaultGuildConfig()
	set.Enabled = true
	set.Threshold = 0.1
	if err := cfg.SetGuildConfig("g1", set); err != nil {
		t.Fatal(err)
	}

	png := smallPNG(t, 8, 8, rgbaOf(1, 2, 3))
	release := make(chan struct{})
	var inFetch atomic.Int32
	m.fetchFn = func(url string) ([]byte, error) {
		if strings.HasPrefix(url, "https://cdn.discordapp.com/slow") {
			inFetch.Add(1)
			<-release
		}
		return png, nil
	}

	// Saturate the pool: every slot's downloader is blocked inside fetchFn.
	for i := 0; i < prefetchConcurrency; i++ {
		m.grab(job{guildID: "g1", imageURL: fmt.Sprintf("https://cdn.discordapp.com/slow%d.png", i)})
	}
	waitUntil(t, "the prefetch pool to saturate", func() bool {
		return inFetch.Load() == int32(prefetchConcurrency)
	})

	// The fast job must still flow while the pool is saturated: fallback
	// path, the worker fetches by URL, the detection survives.
	m.grab(job{guildID: "g1", imageURL: "https://cdn.discordapp.com/fast.png"})
	m.drainForTest(t, 1)

	// Release the slow downloaders; they hand off and drain too.
	close(release)
	m.drainForTest(t, 1+prefetchConcurrency)
}

// TestGrabQueuedBytesBudget pins the RAM bound: prefetched jobs carry bytes,
// so the queue needs a byte budget. A job whose bytes would push the queue
// over the cap is dropped (and uncharged) instead of queued.
func TestGrabQueuedBytesBudget(t *testing.T) {
	m, cfg, _, _ := newTestManager(t)
	blk := &blockingOnceEmbedder{
		fakeEmbedder: fakeEmbedder{inputSize: 224, dim: 8},
		started:      make(chan struct{}),
		release:      make(chan struct{}),
	}
	m.loadFn = func(dataDir, variant string) (embedder, error) { return blk, nil }
	m.startWorker()
	defer m.stopWorker()

	if err := m.SetGuildEnabled("g1", true); err != nil {
		t.Fatal(err)
	}
	set := defaultGuildConfig()
	set.Enabled = true
	if err := cfg.SetGuildConfig("g1", set); err != nil {
		t.Fatal(err)
	}

	png := smallPNG(t, 2, 2, rgbaOf(5, 5, 5))
	overflow := make([]byte, 64) // garbage: the budget check runs before the worker

	// Per-instance budget: job 1 fits, job 2's bytes do not. No package-level
	// variable to race a lingering prefetch goroutine over.
	m.maxQueuedBytes = int64(len(png)) + 10

	var fetched atomic.Int32
	m.fetchFn = func(url string) ([]byte, error) {
		if fetched.Add(1) == 1 {
			return png, nil
		}
		return overflow, nil
	}

	m.grab(job{guildID: "g1", imageURL: "https://cdn.discordapp.com/one.png"})
	<-blk.started // job 1 queued, worker blocked inside its embed, holding len(png)

	m.grab(job{guildID: "g1", imageURL: "https://cdn.discordapp.com/two.png"})
	waitUntil(t, "job 2 prefetch to run", func() bool { return fetched.Load() == 2 })
	time.Sleep(50 * time.Millisecond) // let a (buggy) hand-off land

	if got, want := m.queuedImageBytes.Load(), int64(len(png)); got != want {
		t.Errorf("queued bytes = %d, want %d: the over-budget job must be dropped and uncharged", got, want)
	}

	close(blk.release)
	m.drainForTest(t, 1)
	if got := m.queuedImageBytes.Load(); got != 0 {
		t.Errorf("queued bytes after drain = %d, want 0", got)
	}
}

// TestGrabPanicRecovered pins the prefetch goroutine's recover: a panicking
// fetcher must not take the bot down, and the worker must stay usable. The
// panicked job is dropped (the worker would hit the same panic); the error
// is logged once.
func TestGrabPanicRecovered(t *testing.T) {
	m, cfg, _, _ := newTestManager(t)
	m.startWorker()
	defer m.stopWorker()

	if err := m.SetGuildEnabled("g1", true); err != nil {
		t.Fatal(err)
	}
	set := defaultGuildConfig()
	set.Enabled = true
	if err := cfg.SetGuildConfig("g1", set); err != nil {
		t.Fatal(err)
	}

	logs := &recordingLogger{}
	m.log = logs
	m.fetchFn = func(string) ([]byte, error) {
		panic("boom — a hostile image must not kill the bot")
	}
	m.grab(job{guildID: "g1", imageURL: "https://cdn.discordapp.com/x.png"})
	waitUntil(t, "the prefetch panic to be logged", func() bool { return logs.has("panic prefetching") })

	// The worker is untouched: a normal job still processes end to end.
	m.fetchFn = func(string) ([]byte, error) { return smallPNG(t, 8, 8, rgbaOf(9, 9, 9)), nil }
	m.grab(job{guildID: "g1", imageURL: "https://cdn.discordapp.com/y.png"})
	m.drainForTest(t, 1)
}

// TestGrabDuringWorkerRestart extends the C3 race coverage to the new path:
// grab's prefetch goroutines hand off through submit, which must never send
// on a channel stopWorker just closed.
func TestGrabDuringWorkerRestart(t *testing.T) {
	m, _, _, _ := newTestManager(t)
	png := smallPNG(t, 2, 2, rgbaOf(1, 2, 3)) // precomputed: no *testing.T in goroutines
	m.fetchFn = func(string) ([]byte, error) { return png, nil }
	m.startWorker()

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				m.grab(job{guildID: "g-race", imageURL: "https://cdn.discordapp.com/x.png"})
			}
		}()
	}
	for i := 0; i < 50; i++ {
		m.stopWorker()
		m.startWorker()
	}
	close(stop)
	wg.Wait()
	m.stopWorker()
}
