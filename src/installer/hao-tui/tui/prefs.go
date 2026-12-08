package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// Prefs are what the app keeps between runs: what Configure sets.
type Prefs struct {
	Theme  string `json:"theme"`
	Motion *bool  `json:"motion,omitempty"`
	Mouse  *bool  `json:"mouse,omitempty"`
	Mac    string `json:"mac,omitempty"` // the Mac hao is set up for, by its Model Identifier
	Glyphs string `json:"glyphs,omitempty"`
}

// PrefsPath is ~/Library/Application Support/hao/tui.json, or "".
func PrefsPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "hao", "tui.json")
}

// LoadPrefs reads PATH; a missing or damaged file is no preferences.
func LoadPrefs(path string) Prefs {
	var p Prefs
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &p)
	}
	return p
}

// SavePrefs writes PATH.
func SavePrefs(path string, p Prefs) error {
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}
