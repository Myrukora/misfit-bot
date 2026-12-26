package recorder

import (
	"encoding/json"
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

func (m *RecorderModule) loadSettings(guildID string) guildSettings {
	var s guildSettings
	path, err := m.settingsPath(guildID)
	if err != nil {
		return s
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return s
	}
	_ = json.Unmarshal(data, &s)
	return s
}

func (m *RecorderModule) guildSetting(guildID, key string) (string, bool) {
	if m.ctx == nil {
		return "", false
	}
	settingsMu.Lock()
	s := m.loadSettings(guildID)
	settingsMu.Unlock()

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

	s := m.loadSettings(guildID)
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
