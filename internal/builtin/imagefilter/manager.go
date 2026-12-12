package imagefilter

import (
	"sync"
	"sync/atomic"

	"github.com/misfit/bot/modules"
)

// embedder is the session surface the manager needs (satisfied by clipSession;
// faked in tests so lifecycle logic is verifiable without the real model).
type embedder interface {
	Embed(tensor []float32) ([]float32, error)
	InputSize() int
	Close() error
}

// refEmbed is one cached reference-image embedding.
type refEmbed struct {
	name string
	vec  []float32
}

// job is one pending detection task (single image URL). data, when non-empty,
// holds the image bytes already fetched at event time (prefetch.go): the
// worker then never touches the URL, so a deletion cannot 404 it.
type job struct {
	guildID   string
	channelID string
	messageID string
	authorID  string
	imageURL  string
	data      []byte
}

// manager owns the model lifecycle (warm/cold refcount), per-guild reference
// embeddings, and the serialized detection worker. All transitions come from
// dashboard actions (enable/disable, image add/remove, variant switch) and
// gateway events (message create), so everything is mutex-guarded.
type manager struct {
	mu      sync.Mutex
	cfg     *config
	imgs    *images
	dataDir string
	log     modules.Logger

	// lifecycleMu serializes model load/close transitions. It is never taken by
	// submit/warm or the gateway gate, and it is released around the slow ONNX
	// load, so a dashboard enable cannot stall event dispatch.
	lifecycleMu sync.Mutex

	// Injection seams (production defaults set in newManager; tests swap them).
	initFn   func() error                                    // set in newManager
	loadFn   func(dataDir, variant string) (embedder, error) // set in newManager
	fetchFn  func(url string) ([]byte, error)                // set in A8 (SSRF rules)
	punishFn func(j job, score float64, cfg GuildConfig)     // set in A8 (REST actions)

	// Model lifecycle. sess != nil ⇒ warm.
	sess        embedder
	sessVariant string
	refcount    int // guilds with enabled=true

	// Per-guild reference embeddings (variant-scoped: a variant switch wipes all).
	// refsGen bumps on every invalidation/variant switch; a build that started
	// under an older generation is never cached (it may reflect removed images
	// or the previous model's vector space).
	refsMu     sync.RWMutex
	refs       map[string][]refEmbed
	refsVector string
	refsGen    uint64

	// Serialized worker: one goroutine consumes jobs; all heavy work (embed,
	// compare, punish — and the fetch when the event-time prefetch did not
	// land) happens there, never on gateway/dashboard goroutines.
	jobs       chan job
	fetchSlots chan struct{} // prefetch pool semaphore (prefetch.go)
	workerWg   sync.WaitGroup
	workerRun  bool
	processed  atomic.Int64 // completed jobs (monotonic; test-drain + status)

	// queuedImageBytes tracks the image bytes carried by QUEUED jobs. Once
	// jobs carry data the queue-size bound no longer bounds RAM, so this is
	// the real cap: handOff charges it, workerLoop releases it per job.
	// maxQueuedBytes is that cap (default in prefetch.go; tests shrink it).
	queuedImageBytes atomic.Int64
	maxQueuedBytes   int64
}

// workerQueueSize bounds pending detections; over that, drop + warn. The RAM
// bound itself is maxQueuedBytes (prefetch.go): queued jobs may carry image
// bytes, so the queue count alone no longer caps memory.
const workerQueueSize = 256

func newManager(cfg *config, imgs *images, dataDir string, log modules.Logger) *manager {
	m := &manager{
		cfg:            cfg,
		imgs:           imgs,
		dataDir:        dataDir,
		log:            log,
		refs:           map[string][]refEmbed{},
		jobs:           make(chan job, workerQueueSize),
		fetchSlots:     make(chan struct{}, prefetchConcurrency),
		maxQueuedBytes: defaultMaxQueuedImageBytes,
	}
	m.initFn = initRuntime
	// loadClip returns *clipSession which satisfies embedder; wrap for the seam.
	m.loadFn = func(dataDir, variant string) (embedder, error) {
		return loadClip(dataDir, variant)
	}
	return m
}

// startWorker launches the single consumer goroutine (idempotent).
func (m *manager) startWorker() {
	m.mu.Lock()
	if m.workerRun {
		m.mu.Unlock()
		return
	}
	m.workerRun = true
	m.mu.Unlock()
	m.workerWg.Add(1)
	go m.workerLoop()
}

// stopWorker halts the consumer and waits for the in-flight job to finish.
func (m *manager) stopWorker() {
	m.mu.Lock()
	if !m.workerRun {
		m.mu.Unlock()
		return
	}
	m.workerRun = false
	close(m.jobs)
	m.mu.Unlock()
	m.workerWg.Wait()
	// Recreate the channel so a subsequent startWorker works on a fresh queue.
	m.mu.Lock()
	m.jobs = make(chan job, workerQueueSize)
	m.mu.Unlock()
}

// workerLoop serializes every detection. Panics are recovered per job — the
// dashboard shares this process, a panic here must never take the bot down.
func (m *manager) workerLoop() {
	defer m.workerWg.Done()
	for j := range m.jobs {
		func() {
			defer func() {
				// Release the queued-bytes charge (runs on panic too).
				m.queuedImageBytes.Add(-int64(len(j.data)))
				m.processed.Add(1)
				if r := recover(); r != nil {
					m.log.Error("imagefilter: panic processing job (guild %s): %v", j.guildID, r)
				}
			}()
			m.handleJob(j)
		}()
	}
}

// submit enqueues a detection without ever blocking the gateway goroutine.
// The send happens UNDER m.mu, the same mutex stopWorker holds while it closes
// the channel: reading m.jobs outside the lock could hand us a channel that
// gets closed between the read and the send, and a send on a closed channel
// panics (workerLoop's per-job recover would then swallow the drop silently).
// Returns false when the worker is stopped or the queue is full.
func (m *manager) submit(j job) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.workerRun {
		return false
	}
	select {
	case m.jobs <- j:
		return true
	default:
		m.log.Warn("imagefilter: queue full, dropping detection for guild %s", j.guildID)
		return false
	}
}

// SyncEnabled loads state at startup: count enabled guilds, warm the model if
// any, and start the worker. Never fails the module load — a missing lib or
// model file just leaves the filter cold and dashboard-visible.
func (m *manager) SyncEnabled() {
	m.startWorker()
	enabled := m.cfg.EnabledGuilds()
	variant := m.cfg.ClipVariant()

	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	m.mu.Lock()
	m.refcount = len(enabled)
	m.sessVariant = variant
	need := m.refcount > 0 && m.sess == nil
	m.mu.Unlock()
	if !need {
		return
	}
	if err := m.initFn(); err != nil {
		m.log.Error("imagefilter: onnxruntime unavailable (%v) — filter stays cold", err)
		return
	}
	sess, err := m.loadFn(m.dataDir, variant)
	if err != nil {
		m.log.Error("imagefilter: model load failed (%v) — filter stays cold", err)
		return
	}
	m.mu.Lock()
	m.sess = sess
	n := m.refcount
	m.mu.Unlock()
	m.log.Info("imagefilter: model warm (variant %s, %d enabled server(s))", variant, n)
}

// SetGuildEnabled applies an enable/disable from the dashboard and drives the
// warm/cold refcount. Returns after the model state transition completes.
func (m *manager) SetGuildEnabled(guildID string, enabled bool) error {
	changed, err := m.cfg.SetGuildEnabled(guildID, enabled)
	if err != nil || !changed {
		return err
	}
	return m.adjust(enabled)
}

// adjust moves the refcount and loads/unloads the model at the boundaries.
// The refcount always mirrors the config's enabled-guild count; a failed load
// is reported to the caller (the dashboard surfaces it) while the persisted
// enable flag stays as the user set it — the guild simply stays cold.
func (m *manager) adjust(up bool) error {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	m.mu.Lock()
	if up {
		m.refcount++
	} else if m.refcount > 0 {
		m.refcount--
	}
	need := m.refcount > 0
	sess := m.sess
	variant := m.sessVariant
	m.mu.Unlock()

	switch {
	case need && sess == nil:
		// Load OUTSIDE m.mu: the dashboard request still waits for the result,
		// but the gateway's warm()/submit() never block on an ONNX load.
		if err := m.initFn(); err != nil {
			m.log.Error("imagefilter: onnxruntime unavailable (%v)", err)
			return err
		}
		sess, err := m.loadFn(m.dataDir, variant)
		if err != nil {
			m.log.Error("imagefilter: model load failed: %v", err)
			return err
		}
		m.mu.Lock()
		m.sess = sess
		m.mu.Unlock()
		m.log.Info("imagefilter: model loaded (variant %s)", variant)
	case !need && sess != nil:
		m.mu.Lock()
		m.sess = nil
		m.mu.Unlock()
		if err := sess.Close(); err != nil {
			m.log.Error("imagefilter: model close failed: %v", err)
		}
		// Free the per-guild ref embeddings too — the vector space dies with
		// the session.
		m.wipeRefs()
		m.log.Info("imagefilter: model unloaded (no enabled servers) — RAM freed")
	}
	return nil
}

// RetryWarm loads the model after out-of-band provisioning completed. It is a
// no-op when nothing is enabled or the model is already warm. The load happens
// outside m.mu (same rule as adjust), so a slow ONNX load never stalls the
// gateway's warm()/submit().
func (m *manager) RetryWarm() error {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	m.mu.Lock()
	need := m.refcount > 0 && m.sess == nil
	variant := m.sessVariant
	m.mu.Unlock()
	if !need {
		return nil
	}
	if err := m.initFn(); err != nil {
		return err
	}
	sess, err := m.loadFn(m.dataDir, variant)
	if err != nil {
		return err
	}
	m.mu.Lock()
	if m.refcount == 0 {
		// Every guild was disabled while the model was loading: drop it.
		m.mu.Unlock()
		_ = sess.Close()
		return nil
	}
	m.sess = sess
	m.mu.Unlock()
	m.log.Info("imagefilter: model warm after provisioning (variant %s)", variant)
	return nil
}

// wipeRefs drops every cached reference embedding and bumps the generation so
// an in-flight build cannot repopulate the cache afterwards.
func (m *manager) wipeRefs() {
	m.refsMu.Lock()
	m.refs = map[string][]refEmbed{}
	m.refsGen++
	m.refsMu.Unlock()
}

// SetClipVariant switches the bot-wide model: close the warm session, wipe
// cached embeddings (different vector space), reload if any guild is enabled.
func (m *manager) SetClipVariant(variant string) error {
	invalidated, err := m.cfg.SetClipVariant(variant)
	if err != nil || !invalidated {
		return err
	}

	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	m.mu.Lock()
	old := m.sess
	m.sess = nil
	m.sessVariant = variant // sessions built from now on use the new variant
	need := m.refcount > 0
	m.mu.Unlock()

	if old != nil {
		if err := old.Close(); err != nil {
			m.log.Error("imagefilter: old session close failed: %v", err)
		}
	}
	m.wipeRefs()

	if !need {
		return nil
	}
	if err := m.initFn(); err != nil {
		return err
	}
	sess, err := m.loadFn(m.dataDir, variant)
	if err != nil {
		// Stay cold with refcount untouched: the refcount mirrors the config's
		// enabled guilds, so zeroing it here would only desync the two.
		return err
	}
	m.mu.Lock()
	m.sess = sess
	m.mu.Unlock()
	m.log.Info("imagefilter: switched model to variant %s", variant)
	return nil
}

// Variant returns the currently configured variant (config value, even when cold).
func (m *manager) Variant() string {
	return m.cfg.ClipVariant()
}

// InvalidateRefs drops a guild's cached embeddings (after image add/remove).
func (m *manager) InvalidateRefs(guildID string) {
	m.refsMu.Lock()
	delete(m.refs, guildID)
	m.refsGen++
	m.refsMu.Unlock()
}

// warm reports whether the model is currently loaded.
func (m *manager) warm() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sess != nil
}

// unloadModel force-closes the session (shutdown path). Refcount resets so a
// later SyncEnabled/re-enable reloads cleanly.
func (m *manager) unloadModel() {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()
	m.mu.Lock()
	sess := m.sess
	m.sess = nil
	m.refcount = 0
	m.mu.Unlock()
	if sess != nil {
		if err := sess.Close(); err != nil {
			m.log.Error("imagefilter: model close failed: %v", err)
		}
	}
	m.wipeRefs()
}

// guildRefsFor returns the guild's cached reference embeddings, building them
// with the caller's captured session on first need (worker-only, serialized).
// A build is cached only when no invalidation/variant switch landed while it
// ran (refsGen unchanged); otherwise the job is skipped instead of comparing
// vectors from two different sets or model spaces.
func (m *manager) guildRefsFor(sess embedder, variant, guildID string) []refEmbed {
	m.refsMu.RLock()
	refs, ok := m.refs[guildID]
	cachedVariant := m.refsVector
	gen := m.refsGen
	m.refsMu.RUnlock()
	if ok && cachedVariant == variant {
		return refs
	}
	if sess == nil {
		return nil
	}

	names, err := m.imgs.List(guildID)
	if err != nil {
		m.log.Error("imagefilter: list refs for guild %s: %v", guildID, err)
		return nil
	}
	built := make([]refEmbed, 0, len(names))
	size := sess.InputSize()
	for _, name := range names {
		data, err := m.imgs.Read(guildID, name)
		if err != nil {
			m.log.Error("imagefilter: read ref %s/%s: %v", guildID, name, err)
			continue
		}
		tensor, err := Preprocess(data, size)
		if err != nil {
			m.log.Error("imagefilter: preprocess ref %s/%s: %v", guildID, name, err)
			continue
		}
		vec, err := sess.Embed(tensor)
		if err != nil {
			m.log.Error("imagefilter: embed ref %s/%s: %v", guildID, name, err)
			continue
		}
		built = append(built, refEmbed{name: name, vec: vec})
	}
	if len(names) > 0 && len(built) == 0 {
		// Every reference failed to load/embed. Never cache an empty set here:
		// that would silently disable matching until the next invalidation.
		m.log.Error("imagefilter: no reference image of guild %s could be embedded (%d configured)", guildID, len(names))
		return nil
	}

	m.refsMu.Lock()
	if m.refsGen != gen {
		m.refsMu.Unlock()
		return nil
	}
	m.refs[guildID] = built
	m.refsVector = variant
	m.refsMu.Unlock()
	return built
}

// handleJob: fetch → preprocess → embed → max-cosine vs guild refs → punish.
// Runs on the worker goroutine.
func (m *manager) handleJob(j job) {
	settings := m.cfg.GuildSettings(j.guildID)
	if !settings.Enabled {
		return
	}
	m.mu.Lock()
	sess := m.sess
	variant := m.sessVariant
	m.mu.Unlock()
	if sess == nil {
		return
	}
	// Prefetched at event time whenever the pool had a slot (grab): a
	// deletion after MESSAGE_CREATE can no longer 404 the CDN URL. The fetch
	// here is the fallback — saturated pool, prefetch error, direct submit.
	data := j.data
	if len(data) == 0 {
		if m.fetchFn == nil {
			return
		}
		var err error
		data, err = m.fetchFn(j.imageURL)
		if err != nil {
			m.log.Error("imagefilter: fetch %s: %v", j.imageURL, err)
			return
		}
	}
	tensor, err := Preprocess(data, sess.InputSize())
	if err != nil {
		m.log.Error("imagefilter: preprocess incoming: %v", err)
		return
	}
	vec, err := sess.Embed(tensor)
	if err != nil {
		m.log.Error("imagefilter: embed incoming: %v", err)
		return
	}
	refs := m.guildRefsFor(sess, variant, j.guildID)
	if len(refs) == 0 {
		return // no blacklist configured → nothing can match
	}
	best := float32(0)
	for _, r := range refs {
		if c := Cosine(vec, r.vec); c > best {
			best = c
		}
	}
	if float64(best) <= settings.Threshold {
		return
	}
	m.log.Info("imagefilter: hit in guild %s (score %.4f > %.2f, author %s)",
		j.guildID, best, settings.Threshold, j.authorID)
	if m.punishFn != nil {
		m.punishFn(j, float64(best), settings)
	}
}
