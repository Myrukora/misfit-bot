package recorder

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// guildSettings is the per-guild recorder configuration, persisted as JSON
// under <DataDir>/guilds/<guildID>.json. It mirrors how the other builtins keep
// per-guild state: a small file per guild, loaded on demand, never in config.yml
// (which is owner-level infrastructure).
type guildSettings struct {
	Enabled        *bool `json:"enabled,omitempty"`
	RetentionDays  *int  `json:"retention_days,omitempty"`
	AutostopSecond *int  `json:"autostop_grace_seconds,omitempty"`
}

var settingsMu sync.Mutex

func (m *RecorderModule) settingsPath(guildID string) (string, error) {
	if err := validateGuildID(guildID); err != nil {
		return "", err
	}
	return filepath.Join(m.ctx.DataDir, "guilds", guildID+".json"), nil
}

// validateGuildID keeps a request-supplied id from ever influencing a path.
func validateGuildID(guildID string) error {
	if len(guildID) < 15 || len(guildID) > 21 {
		return fmt.Errorf("invalid guild id")
	}
	for _, c := range guildID {
		if c < '0' || c > '9' {
			return fmt.Errorf("invalid guild id")
		}
	}
	return nil
}

// loadSettings reads the guild's settings file.
//
// A missing file is NOT an error: it means nothing has been configured yet and
// the defaults apply. A file that exists but cannot be parsed IS an error, and
// the caller must not treat it as "everything is default": doing so silently
// changed retention and, on the next save, overwrote whatever else the file
// held.
func (m *RecorderModule) loadSettings(guildID string) (guildSettings, error) {
	var s guildSettings
	path, err := m.settingsPath(guildID)
	if err != nil {
		return s, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s, nil
		}
		return s, fmt.Errorf("read settings: %w", err)
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return guildSettings{}, fmt.Errorf("parse settings %s: %w", path, err)
	}
	return s, nil
}

func (m *RecorderModule) guildSetting(guildID, key string) (string, bool) {
	if m.ctx == nil {
		return "", false
	}
	settingsMu.Lock()
	s, err := m.loadSettings(guildID)
	settingsMu.Unlock()

	if err != nil {
		// Report it once per read; the caller falls back to the defaults, but
		// at least the corruption is visible in the log instead of silently
		// becoming policy.
		if m.log != nil {
			m.log.Error("recorder: guild %s settings unusable, using defaults: %v", guildID, err)
		}
		return "", false
	}

	switch key {
	case cfgKeyEnabled:
		if s.Enabled != nil {
			if *s.Enabled {
				return "true", true
			}
			return "false", true
		}
	case cfgKeyRetention:
		if s.RetentionDays != nil {
			return fmt.Sprintf("%d", *s.RetentionDays), true
		}
	case cfgKeyAutostopNS:
		if s.AutostopSecond != nil {
			return fmt.Sprintf("%d", *s.AutostopSecond), true
		}
	}
	return "", false
}

func (m *RecorderModule) setGuildSetting(guildID, key, value string) error {
	settingsMu.Lock()
	defer settingsMu.Unlock()

	s, err := m.loadSettings(guildID)
	if err != nil {
		// Refuse to write over a file we could not read: saving would replace
		// every other stored setting with a default.
		return fmt.Errorf("refusing to overwrite unreadable settings: %w", err)
	}

	switch key {
	case cfgKeyEnabled:
		b := value == "true"
		s.Enabled = &b
	case cfgKeyRetention:
		var n int
		if _, err := fmt.Sscanf(value, "%d", &n); err != nil {
			return fmt.Errorf("invalid retention: %w", err)
		}
		s.RetentionDays = &n
	case cfgKeyAutostopNS:
		var n int
		if _, err := fmt.Sscanf(value, "%d", &n); err != nil {
			return fmt.Errorf("invalid grace: %w", err)
		}
		s.AutostopSecond = &n
	default:
		return fmt.Errorf("unknown setting %q", key)
	}

	path, err := m.settingsPath(guildID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
