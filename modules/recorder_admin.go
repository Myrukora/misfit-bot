package modules

// RecorderAdmin is the dashboard-facing surface of the recorder builtin.
//
// It lives in the core modules package because the dashboard cannot import a
// builtin: the dashboard resolves the module by name from the manager and type
// asserts to this interface. Nothing here exposes raw filesystem paths — the
// dashboard asks for bytes through the reader so a validated recording id is
// the only thing that can reach the store.
type RecorderAdmin interface {
	// RecorderList returns every archived recording for a guild, newest first.
	RecorderList(guildID string) []RecordingInfo

	// RecorderOpen returns a reader over the finished zip plus its size.
	// The caller must Close it. An error means the recording does not exist or
	// the id failed validation.
	RecorderOpen(guildID, id string) (ReadSeekCloser, int64, error)

	// RecorderDelete removes a recording. The id is validated by the module.
	RecorderDelete(guildID, id string) error
}

// RecordingInfo is one archived recording as the dashboard renders it.
type RecordingInfo struct {
	ID        string            `json:"id"`
	Title     string            `json:"title"`
	ChannelID string            `json:"channel_id"`
	StartedAt string            `json:"started_at"`
	EndedAt   string            `json:"ended_at"`
	StartedBy string            `json:"started_by"`
	Speakers  []RecordingPerson `json:"speakers"`
	// Reason is why the recording stopped: command, empty_channel or shutdown.
	Reason string `json:"reason"`
	// SizeBytes is the zip size. Zero when the artifact cannot be stat'd.
	SizeBytes int64    `json:"size_bytes"`
	Notes     []string `json:"notes,omitempty"`
}

// RecordingPerson is one captured speaker.
type RecordingPerson struct {
	UserID   string  `json:"user_id"`
	Tag      string  `json:"tag"`
	Duration float64 `json:"duration_s"`
}

// ReadSeekCloser is what the dashboard needs to stream an archive with
// http.ServeContent.
type ReadSeekCloser interface {
	Read(p []byte) (int, error)
	Seek(offset int64, whence int) (int64, error)
	Close() error
}
