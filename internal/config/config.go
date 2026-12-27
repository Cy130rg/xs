package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"xs/internal/core"
)

// DefaultPackAfterDays is the default number of quiet days before a raw
// session copy may be compressed.
const DefaultPackAfterDays = 7

// Paths holds the three separated directories used by xs.
type Paths struct {
	Program  string `json:"program"`
	Settings string `json:"settings"`
	Data     string `json:"data"`
}

// Source describes a configured session source.
// Trust comes exclusively from Worker in settings, never from file contents.
type Source struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Path   string `json:"path"`
	Worker bool   `json:"worker"`
}

// RoomRule defines a root directory whose subfolders containing Marker are
// treated as distinct rooms.
type RoomRule struct {
	Root   string `json:"root"`
	Marker string `json:"marker"`
}

// Config holds all settings loaded from settings.json.
type Config struct {
	DataDir         string     `json:"data_dir"`
	SecretFiles     []string   `json:"secret_files"`
	PackAfterDays   int        `json:"pack_after_days"`
	Sources         []Source   `json:"sources"`
	Rooms           []RoomRule `json:"folder_markers"`
	Moved           []Move     `json:"moved"`
	LeaveOutMarkers []string   `json:"leave_out_markers"`
	legacyRoomsKey  bool
}

type optRoomRules struct {
	set   bool
	rules []RoomRule
}

type fileConfig struct {
	DataDir         *string         `json:"data_dir"`
	SecretFiles     *[]string       `json:"secret_files"`
	PackAfterDays   *int            `json:"pack_after_days"`
	Sources         *[]Source       `json:"sources"`
	FolderMarkers   json.RawMessage `json:"folder_markers"`
	Rooms           json.RawMessage `json:"rooms"`
	Moved           *[]Move         `json:"moved"`
	LeaveOutMarkers *[]string       `json:"leave_out_markers"`
}

func decodeSettingsJSON(data []byte) (fileConfig, optRoomRules, optRoomRules, error) {
	var raw fileConfig
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return fileConfig{}, optRoomRules{}, optRoomRules{}, err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return fileConfig{}, optRoomRules{}, optRoomRules{}, errors.New("unexpected trailing data")
	}
	decodeOpt := func(o *optRoomRules, b []byte) error {
		o.set = true
		if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
			o.rules = nil
			return nil
		}
		d := json.NewDecoder(bytes.NewReader(b))
		d.DisallowUnknownFields()
		return d.Decode(&o.rules)
	}
	var folderMarkers, legacyRooms optRoomRules
	if raw.FolderMarkers != nil {
		if err := decodeOpt(&folderMarkers, raw.FolderMarkers); err != nil {
			return fileConfig{}, optRoomRules{}, optRoomRules{}, err
		}
	}
	if raw.Rooms != nil {
		if err := decodeOpt(&legacyRooms, raw.Rooms); err != nil {
			return fileConfig{}, optRoomRules{}, optRoomRules{}, err
		}
	}
	if folderMarkers.set && legacyRooms.set {
		return fileConfig{}, optRoomRules{}, optRoomRules{}, errors.New("cannot set both folder_markers and rooms")
	}
	return raw, folderMarkers, legacyRooms, nil
}

// MarshalJSON encodes c using whichever rooms key ("rooms" or
// "folder_markers") was present when c was loaded, defaulting to
// "folder_markers" for new configs.
func (c Config) MarshalJSON() ([]byte, error) {
	if c.legacyRoomsKey {
		return json.Marshal(struct {
			DataDir         string     `json:"data_dir"`
			SecretFiles     []string   `json:"secret_files"`
			PackAfterDays   int        `json:"pack_after_days"`
			Sources         []Source   `json:"sources"`
			Rooms           []RoomRule `json:"rooms"`
			Moved           []Move     `json:"moved"`
			LeaveOutMarkers []string   `json:"leave_out_markers"`
		}{
			DataDir:         c.DataDir,
			SecretFiles:     c.SecretFiles,
			PackAfterDays:   c.PackAfterDays,
			Sources:         c.Sources,
			Rooms:           c.Rooms,
			Moved:           c.Moved,
			LeaveOutMarkers: c.LeaveOutMarkers,
		})
	}
	return json.Marshal(struct {
		DataDir         string     `json:"data_dir"`
		SecretFiles     []string   `json:"secret_files"`
		PackAfterDays   int        `json:"pack_after_days"`
		Sources         []Source   `json:"sources"`
		Rooms           []RoomRule `json:"folder_markers"`
		Moved           []Move     `json:"moved"`
		LeaveOutMarkers []string   `json:"leave_out_markers"`
	}{
		DataDir:         c.DataDir,
		SecretFiles:     c.SecretFiles,
		PackAfterDays:   c.PackAfterDays,
		Sources:         c.Sources,
		Rooms:           c.Rooms,
		Moved:           c.Moved,
		LeaveOutMarkers: c.LeaveOutMarkers,
	})
}

// UnmarshalJSON decodes settings JSON, accepting either "folder_markers" or
// the legacy "rooms" key (never both) and remembering which key was used so
// subsequent marshaling preserves it.
func (c *Config) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	raw, folderMarkers, legacyRooms, err := decodeSettingsJSON(data)
	if err != nil {
		return err
	}
	var next Config
	if raw.DataDir != nil {
		next.DataDir = *raw.DataDir
	}
	if raw.SecretFiles != nil {
		next.SecretFiles = *raw.SecretFiles
	}
	if raw.PackAfterDays != nil {
		next.PackAfterDays = *raw.PackAfterDays
	}
	if raw.Sources != nil {
		next.Sources = *raw.Sources
	}
	if folderMarkers.set {
		next.Rooms = folderMarkers.rules
		next.legacyRoomsKey = false
	} else if legacyRooms.set {
		next.Rooms = legacyRooms.rules
		next.legacyRoomsKey = true
	}
	if raw.Moved != nil {
		next.Moved = *raw.Moved
	}
	if raw.LeaveOutMarkers != nil {
		next.LeaveOutMarkers = *raw.LeaveOutMarkers
	}
	*c = next
	return nil
}

// SettingsFile returns the full path to settings.json inside settingsDir.
func SettingsFile(settingsDir string) string {
	return filepath.Join(settingsDir, "settings.json")
}

// Defaults returns default settings and the resolved program, settings, and
// data folders using XDG environment variables with standard home fallbacks.
func Defaults() (Config, Paths, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Config{}, Paths{}, fmt.Errorf("resolve home directory: %w", err)
	}
	configHome := os.Getenv("XDG_CONFIG_HOME")
	if configHome == "" {
		configHome = filepath.Join(home, ".config")
	}
	dataHome := os.Getenv("XDG_DATA_HOME")
	if dataHome == "" {
		dataHome = filepath.Join(home, ".local", "share")
	}
	programDir := filepath.Join(home, ".local", "lib", "xs")
	if exe, exeErr := os.Executable(); exeErr == nil && exe != "" {
		programDir = filepath.Dir(exe)
	}

	paths := Paths{
		Program:  programDir,
		Settings: filepath.Join(configHome, "xs"),
		Data:     filepath.Join(dataHome, "xs"),
	}
	cfg := Config{
		DataDir:       paths.Data,
		SecretFiles:   []string{},
		PackAfterDays: DefaultPackAfterDays,
		Sources: []Source{
			{
				Name:   "claude",
				Kind:   "claude",
				Path:   filepath.Join(home, ".claude", "projects"),
				Worker: false,
			},
			{
				Name:   "agy",
				Kind:   "agy",
				Path:   filepath.Join(home, ".gemini", "antigravity-cli"),
				Worker: false,
			},
			{
				Name:   "grok",
				Kind:   "grok",
				Path:   filepath.Join(home, ".grok", "sessions"),
				Worker: false,
			},
		},
		Rooms:           []RoomRule{},
		Moved:           []Move{},
		LeaveOutMarkers: []string{},
	}
	return cfg, paths, nil
}

// Load resolves default paths and reads settings.json from the settings folder.
// If settings.json does not exist, defaults are returned with no error.
func Load(ctx context.Context) (Config, Paths, error) {
	defaults, paths, err := Defaults()
	if err != nil {
		return Config{}, Paths{}, err
	}
	cfg, err := LoadFile(ctx, SettingsFile(paths.Settings), defaults)
	if err != nil {
		return Config{}, Paths{}, err
	}
	if cfg.DataDir != "" {
		paths.Data = cfg.DataDir
	} else {
		cfg.DataDir = paths.Data
	}
	return cfg, paths, nil
}

// LoadFile reads JSON settings from path on top of defaults. A missing file
// returns a copy of defaults. Unknown JSON keys return an error naming the key.
func LoadFile(ctx context.Context, path string, defaults Config) (Config, error) {
	if err := ctx.Err(); err != nil {
		return Config{}, fmt.Errorf("load settings %s: %w", path, err)
	}
	cfg := cloneConfig(defaults)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cfg, nil
		}
		return Config{}, fmt.Errorf("read settings %s: %w", path, err)
	}

	raw, folderMarkers, legacyRooms, err := decodeSettingsJSON(data)
	if err != nil {
		return Config{}, fmt.Errorf("parse settings %s: %w", path, err)
	}
	if raw.DataDir != nil {
		cfg.DataDir = *raw.DataDir
	}
	if raw.SecretFiles != nil {
		cfg.SecretFiles = *raw.SecretFiles
	}
	if raw.PackAfterDays != nil {
		cfg.PackAfterDays = *raw.PackAfterDays
	}
	if raw.Sources != nil {
		cfg.Sources = *raw.Sources
	}
	if folderMarkers.set {
		cfg.Rooms = folderMarkers.rules
		cfg.legacyRoomsKey = false
	} else if legacyRooms.set {
		cfg.Rooms = legacyRooms.rules
		cfg.legacyRoomsKey = true
	}
	if raw.Moved != nil {
		cfg.Moved = *raw.Moved
	}
	if raw.LeaveOutMarkers != nil {
		cfg.LeaveOutMarkers = *raw.LeaveOutMarkers
	}

	if cfg.PackAfterDays < 0 {
		return Config{}, fmt.Errorf("parse settings %s: pack_after_days must be non-negative", path)
	}
	if cfg.DataDir == "" {
		cfg.DataDir = defaults.DataDir
	}
	if !filepath.IsAbs(cfg.DataDir) {
		return Config{}, fmt.Errorf("parse settings %s: data_dir must be an absolute path: %q", path, cfg.DataDir)
	}
	if cfg.SecretFiles == nil {
		cfg.SecretFiles = []string{}
	}
	for i, sf := range cfg.SecretFiles {
		if sf == "" || !filepath.IsAbs(sf) {
			return Config{}, fmt.Errorf("parse settings %s: secret_files[%d] must be an absolute path: %q", path, i, sf)
		}
	}
	if cfg.Sources == nil {
		cfg.Sources = []Source{}
	}
	seenSources := make(map[string]bool, len(cfg.Sources))
	for i, src := range cfg.Sources {
		if src.Name == "" {
			return Config{}, fmt.Errorf("parse settings %s: sources[%d].name is required", path, i)
		}
		if !(core.SessionID{Source: src.Name, Native: "x"}).Valid() {
			return Config{}, fmt.Errorf("parse settings %s: sources[%d].name %q is invalid", path, i, src.Name)
		}
		if seenSources[src.Name] {
			return Config{}, fmt.Errorf("parse settings %s: duplicate sources name %q", path, src.Name)
		}
		seenSources[src.Name] = true
		if src.Kind == "" {
			return Config{}, fmt.Errorf("parse settings %s: sources[%d].kind is required", path, i)
		}
		if src.Path == "" {
			return Config{}, fmt.Errorf("parse settings %s: sources[%d].path is required", path, i)
		}
		if !filepath.IsAbs(src.Path) {
			return Config{}, fmt.Errorf("parse settings %s: sources[%d].path must be an absolute path: %q", path, i, src.Path)
		}
	}
	if cfg.Rooms == nil {
		cfg.Rooms = []RoomRule{}
	}
	for i, r := range cfg.Rooms {
		if r.Root == "" || !filepath.IsAbs(r.Root) {
			return Config{}, fmt.Errorf("parse settings %s: folder_markers[%d].root must be an absolute path: %q", path, i, r.Root)
		}
	}
	if cfg.Moved == nil {
		cfg.Moved = []Move{}
	}
	if err := validateMoved(cfg.Moved); err != nil {
		return Config{}, fmt.Errorf("parse settings %s: %w", path, err)
	}
	if cfg.LeaveOutMarkers == nil {
		cfg.LeaveOutMarkers = []string{}
	}
	for i, m := range cfg.LeaveOutMarkers {
		if m == "" || m == "." || m == ".." || strings.ContainsAny(m, "/\\\x00") {
			return Config{}, fmt.Errorf("parse settings %s: leave_out_markers[%d] must be a file name: %q", path, i, m)
		}
	}
	return cfg, nil
}

func cloneConfig(in Config) Config {
	out := in
	out.SecretFiles = append([]string{}, in.SecretFiles...)
	out.Sources = append([]Source{}, in.Sources...)
	out.Rooms = append([]RoomRule{}, in.Rooms...)
	out.Moved = append([]Move{}, in.Moved...)
	out.LeaveOutMarkers = append([]string{}, in.LeaveOutMarkers...)
	return out
}
