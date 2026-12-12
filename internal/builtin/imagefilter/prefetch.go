package imagefilter

// prefetch.go — fetch-before-delete ordering.
//
// The detection pipeline used to download the attachment on the worker, after
// the job had queued behind every image posted before it. A message deleted
// while it waited in that queue (staff triage, another bot, the author
// themselves) left a CDN URL that 404s: the detection was lost even though
// the bytes were right there when the event arrived — and a human clicking
// delete beats any async worker, every time.
//
// grab() closes that window. The gateway goroutine still never blocks, but
// each image is handed to a bounded prefetch pool that downloads the bytes
// IMMEDIATELY, at event time. The worker then scores bytes already in hand,
// so a deletion one second later can no longer cost the detection.
//
// Two safety valves keep the old guarantees:
//   - Pool saturated → the job degrades to the old path (the worker fetches
//     by URL) instead of being dropped.
//   - Queued jobs now carry bytes, so the old "256 jobs" bound no longer
//     bounds RAM; a per-manager byte budget (maxQueuedBytes) does.
//     Over-budget detections are dropped with a warning, like a full queue.

const prefetchConcurrency = 8 // concurrent event-time downloads (network-bound)

// defaultMaxQueuedImageBytes caps the image bytes sitting in the worker queue
// (prefetched jobs carry their data). 128 MiB is generous for legitimate
// bursts — a spam flood hits the cap long before real usage approaches it.
// newManager copies it into the manager, so tests can shrink the per-instance
// budget without racing a package-level variable.
const defaultMaxQueuedImageBytes = int64(128 << 20)

// grab starts the event-time fetch for one image. It never blocks the
// gateway goroutine: a free prefetch slot spawns a downloader, a saturated
// pool falls back to the old worker-fetch path, and a missing fetcher (test
// wiring) submits directly. Either way the job reaches the worker — the
// difference is whether the bytes were already in hand when the message
// could still be deleted.
func (m *manager) grab(j job) {
	if m.fetchFn == nil {
		m.submit(j)
		return
	}
	select {
	case m.fetchSlots <- struct{}{}:
	default:
		// Pool saturated: degrade to the old path instead of dropping.
		m.submit(j)
		return
	}
	go func() {
		defer func() { <-m.fetchSlots }()
		defer func() {
			if r := recover(); r != nil {
				// The worker would hit the same panic on the same URL, so
				// the job is dropped here instead of resubmitted; the error
				// is logged once.
				m.log.Error("imagefilter: panic prefetching %s: %v", j.imageURL, r)
			}
		}()
		if data, err := m.fetchFn(j.imageURL); err == nil {
			j.data = data
		}
		// A fetch error is NOT logged here: the job goes over URL-only and
		// the worker's fetch is the retry, whose failure is logged there
		// (one line, same as before the prefetch existed).
		m.handOff(j)
	}()
}

// handOff submits a job that may already carry fetched bytes, charging the
// queued-bytes budget first. Returns false when the budget or the queue
// rejected it (the charge is rolled back; the bytes then become garbage).
func (m *manager) handOff(j job) bool {
	n := int64(len(j.data))
	if m.queuedImageBytes.Add(n) > m.maxQueuedBytes {
		m.queuedImageBytes.Add(-n)
		m.log.Warn("imagefilter: queued image budget exhausted (%d MiB), dropping detection for guild %s",
			m.maxQueuedBytes>>20, j.guildID)
		return false
	}
	if !m.submit(j) {
		m.queuedImageBytes.Add(-n)
		return false
	}
	return true
}
