package config

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"xs/internal/testkit"
)

func TestLoadNoFileReturnsDefaults(t *testing.T) {
	home := testkit.Env(t)
	cfg, paths, err := Load(context.Background())
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	wantSettings := filepath.Join(home, ".config", "xs")
	wantData := filepath.Join(home, ".local", "share", "xs")
	if paths.Settings != wantSettings {
		t.Errorf("Settings = %q, want %q", paths.Settings, wantSettings)
	}
	if paths.Data != wantData {
		t.Errorf("Data = %q, want %q", paths.Data, wantData)
	}
	if paths.Program == "" {
		t.Errorf("Program should be non-empty")
	}
	if cfg.DataDir != wantData {
		t.Errorf("DataDir = %q, want %q", cfg.DataDir, wantData)
	}
	if cfg.PackAfterDays != 7 {
		t.Errorf("PackAfterDays = %d, want 7", cfg.PackAfterDays)
	}
	if len(cfg.SecretFiles) != 0 {
		t.Errorf("SecretFiles = %v, want empty", cfg.SecretFiles)
	}
	if len(cfg.Rooms) != 0 {
		t.Errorf("Rooms = %v, want empty", cfg.Rooms)
	}
	if len(cfg.Moved) != 0 {
		t.Errorf("Moved = %v, want empty", cfg.Moved)
	}
	if len(cfg.LeaveOutMarkers) != 0 {
		t.Errorf("LeaveOutMarkers = %v, want empty", cfg.LeaveOutMarkers)
	}
	wantSources := []Source{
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
	}
	if !reflect.DeepEqual(cfg.Sources, wantSources) {
		t.Errorf("Sources = %+v, want %+v", cfg.Sources, wantSources)
	}
}

func TestLoadSourcesOnlyClaudeDoesNotAddGrok(t *testing.T) {
	home := testkit.Env(t)
	settingsDir := filepath.Join(home, ".config", "xs")
	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		t.Fatalf("mkdir settings: %v", err)
	}
	raw := `{"sources": [{"name": "claude", "kind": "claude", "path": "/example/claude"}]}`
	if err := os.WriteFile(SettingsFile(settingsDir), []byte(raw), 0o600); err != nil {
		t.Fatalf("write settings: %v", err)
	}
	cfg, _, err := Load(context.Background())
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	wantSources := []Source{
		{
			Name:   "claude",
			Kind:   "claude",
			Path:   "/example/claude",
			Worker: false,
		},
	}
	if !reflect.DeepEqual(cfg.Sources, wantSources) {
		t.Errorf("Sources = %+v, want %+v", cfg.Sources, wantSources)
	}
}

func TestLoadFullFile(t *testing.T) {
	home := testkit.Env(t)
	settingsDir := filepath.Join(home, ".config", "xs")
	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		t.Fatalf("mkdir settings: %v", err)
	}
	customData := filepath.Join(home, "custom-data")
	raw := `{
		"data_dir": "` + customData + `",
		"secret_files": ["/example/secrets.env"],
		"pack_after_days": 14,
		"sources": [
			{"name": "main", "kind": "claude", "path": "/example/claude", "worker": false},
			{"name": "jobs", "kind": "worker", "path": "/example/drop", "worker": true}
		],
		"rooms": [
			{"root": "/example/rooms", "marker": ".room"}
		],
		"moved": [
			{"old": "/example/old", "new": "/example/new"}
		],
		"leave_out_markers": [".private", ".keep-out"]
	}`
	if err := os.WriteFile(SettingsFile(settingsDir), []byte(raw), 0o600); err != nil {
		t.Fatalf("write settings: %v", err)
	}

	cfg, paths, err := Load(context.Background())
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	if cfg.DataDir != customData || paths.Data != customData {
		t.Errorf("DataDir/Paths.Data = %q/%q, want %q", cfg.DataDir, paths.Data, customData)
	}
	if cfg.PackAfterDays != 14 {
		t.Errorf("PackAfterDays = %d, want 14", cfg.PackAfterDays)
	}
	if !reflect.DeepEqual(cfg.SecretFiles, []string{"/example/secrets.env"}) {
		t.Errorf("SecretFiles = %v", cfg.SecretFiles)
	}
	if len(cfg.Sources) != 2 || !cfg.Sources[1].Worker || cfg.Sources[1].Name != "jobs" {
		t.Errorf("Sources = %+v", cfg.Sources)
	}
	wantRooms := []RoomRule{{Root: "/example/rooms", Marker: ".room"}}
	if !reflect.DeepEqual(cfg.Rooms, wantRooms) {
		t.Errorf("Rooms = %+v, want %+v", cfg.Rooms, wantRooms)
	}
	wantMoved := []Move{{Old: "/example/old", New: "/example/new"}}
	if !reflect.DeepEqual(cfg.Moved, wantMoved) {
		t.Errorf("Moved = %+v, want %+v", cfg.Moved, wantMoved)
	}
	wantMarkers := []string{".private", ".keep-out"}
	if !reflect.DeepEqual(cfg.LeaveOutMarkers, wantMarkers) {
		t.Errorf("LeaveOutMarkers = %v, want %v", cfg.LeaveOutMarkers, wantMarkers)
	}

	// folder_markers and legacy rooms produce the same config; both together fail.
	fmBody := `{"folder_markers": [{"root": "/example/work", "marker": "PROJECT.md"}]}`
	rmBody := `{"rooms": [{"root": "/example/work", "marker": "PROJECT.md"}]}`
	if err := os.WriteFile(SettingsFile(settingsDir), []byte(fmBody), 0o600); err != nil {
		t.Fatalf("write folder_markers settings: %v", err)
	}
	fmCfg, _, err := Load(context.Background())
	if err != nil {
		t.Fatalf("Load(folder_markers): %v", err)
	}
	if err := os.WriteFile(SettingsFile(settingsDir), []byte(rmBody), 0o600); err != nil {
		t.Fatalf("write rooms settings: %v", err)
	}
	rmCfg, _, err := Load(context.Background())
	if err != nil {
		t.Fatalf("Load(rooms): %v", err)
	}
	wantFM := []RoomRule{{Root: "/example/work", Marker: "PROJECT.md"}}
	if !reflect.DeepEqual(fmCfg.Rooms, wantFM) || !reflect.DeepEqual(rmCfg.Rooms, wantFM) {
		t.Errorf("folder_markers=%+v rooms=%+v, want both %+v", fmCfg.Rooms, rmCfg.Rooms, wantFM)
	}
	for _, both := range []string{
		`{"folder_markers": [{"root": "/example/work", "marker": "PROJECT.md"}], "rooms": [{"root": "/example/work", "marker": "PROJECT.md"}]}`,
		`{"folder_markers": [], "rooms": []}`,
		`{"folder_markers": null, "rooms": []}`,
		`{"folder_markers": [], "rooms": null}`,
	} {
		if err := os.WriteFile(SettingsFile(settingsDir), []byte(both), 0o600); err != nil {
			t.Fatalf("write both settings: %v", err)
		}
		_, _, err := Load(context.Background())
		if err == nil || !strings.Contains(err.Error(), "folder_markers") || !strings.Contains(err.Error(), "rooms") {
			t.Errorf("Load(%s) err = %v, want error naming both folder_markers and rooms", both, err)
		}
	}
	for _, bad := range []struct {
		name string
		body string
		want string
	}{
		{"unknown_nested_folder_markers", `{"folder_markers": [{"root": "/example/work", "marker": "PROJECT.md", "extra_fm": 1}]}`, "extra_fm"},
		{"unknown_nested_rooms", `{"rooms": [{"root": "/example/work", "marker": "PROJECT.md", "extra_rm": 1}]}`, "extra_rm"},
		{"relative_folder_markers_root", `{"folder_markers": [{"root": "relative/work", "marker": "PROJECT.md"}]}`, "folder_markers"},
	} {
		t.Run(bad.name, func(t *testing.T) {
			if err := os.WriteFile(SettingsFile(settingsDir), []byte(bad.body), 0o600); err != nil {
				t.Fatalf("write settings: %v", err)
			}
			_, _, err := Load(context.Background())
			if err == nil || !strings.Contains(err.Error(), bad.want) {
				t.Errorf("Load(%s) err = %v, want error naming %q", bad.name, err, bad.want)
			}
		})
	}

	// Empty list and built-in name are both valid.
	for _, tc := range []struct {
		name string
		body string
		want []string
	}{
		{"empty_list", `{"leave_out_markers": []}`, []string{}},
		{"builtin_name", `{"leave_out_markers": [".xs-leave-out"]}`, []string{".xs-leave-out"}},
		{"duplicate_names", `{"leave_out_markers": [".private", ".private"]}`, []string{".private", ".private"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(SettingsFile(settingsDir), []byte(tc.body), 0o600); err != nil {
				t.Fatalf("write settings: %v", err)
			}
			got, _, err := Load(context.Background())
			if err != nil {
				t.Fatalf("Load() unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got.LeaveOutMarkers, tc.want) {
				t.Errorf("LeaveOutMarkers = %v, want %v", got.LeaveOutMarkers, tc.want)
			}
		})
	}
}

func TestLoadUnknownKey(t *testing.T) {
	home := testkit.Env(t)
	settingsDir := filepath.Join(home, ".config", "xs")
	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		t.Fatalf("mkdir settings: %v", err)
	}

	cases := []struct {
		name string
		body string
		key  string
	}{
		{"top_level", `{"bogus_setting": true}`, "bogus_setting"},
		{"nested_source", `{"sources": [{"name": "a", "kind": "claude", "path": "/x", "extra_flag": 1}]}`, "extra_flag"},
		{"nested_moved", `{"moved": [{"old": "/a", "new": "/b", "extra_move": 1}]}`, "extra_move"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(SettingsFile(settingsDir), []byte(tc.body), 0o600); err != nil {
				t.Fatalf("write settings: %v", err)
			}
			_, _, err := Load(context.Background())
			if err == nil {
				t.Fatalf("expected error for unknown key %q", tc.key)
			}
			if !strings.Contains(err.Error(), tc.key) {
				t.Errorf("error %q does not name unknown key %q", err.Error(), tc.key)
			}
		})
	}
}

func TestLoadValidation(t *testing.T) {
	home := testkit.Env(t)
	settingsDir := filepath.Join(home, ".config", "xs")
	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		t.Fatalf("mkdir settings: %v", err)
	}

	cases := []struct {
		name     string
		body     string
		wantText string
	}{
		{
			name:     "source_missing_path_does_not_inherit_default",
			body:     `{"sources":[{"name":"jobs","kind":"worker","worker":true}]}`,
			wantText: "path",
		},
		{
			name:     "source_missing_name",
			body:     `{"sources":[{"kind":"worker","path":"/example/drop"}]}`,
			wantText: "name",
		},
		{
			name:     "source_missing_kind",
			body:     `{"sources":[{"name":"jobs","path":"/example/drop"}]}`,
			wantText: "kind",
		},
		{
			name:     "source_invalid_name_slash",
			body:     `{"sources":[{"name":"../bad","kind":"worker","path":"/example/drop"}]}`,
			wantText: "name",
		},
		{
			name:     "source_invalid_name_dot",
			body:     `{"sources":[{"name":".","kind":"worker","path":"/example/drop"}]}`,
			wantText: "name",
		},
		{
			name:     "source_invalid_name_dotdot",
			body:     `{"sources":[{"name":"..","kind":"worker","path":"/example/drop"}]}`,
			wantText: "name",
		},
		{
			name:     "source_invalid_name_colon",
			body:     `{"sources":[{"name":"a:b","kind":"worker","path":"/example/drop"}]}`,
			wantText: "name",
		},
		{
			name:     "source_invalid_name_space",
			body:     `{"sources":[{"name":"a b","kind":"worker","path":"/example/drop"}]}`,
			wantText: "name",
		},
		{
			name:     "source_invalid_name_nul",
			body:     `{"sources":[{"name":"a\u0000b","kind":"worker","path":"/example/drop"}]}`,
			wantText: "name",
		},
		{
			name:     "source_duplicate_name",
			body:     `{"sources":[{"name":"jobs","kind":"worker","path":"/example/a"},{"name":"jobs","kind":"worker","path":"/example/b"}]}`,
			wantText: "name",
		},
		{
			name:     "relative_data_dir",
			body:     `{"data_dir":"relative/data"}`,
			wantText: "data_dir",
		},
		{
			name:     "relative_secret_file",
			body:     `{"secret_files":["secrets.env"]}`,
			wantText: "secret_files",
		},
		{
			name:     "relative_source_path",
			body:     `{"sources":[{"name":"jobs","kind":"worker","path":"relative/drop"}]}`,
			wantText: "path",
		},
		{
			name:     "relative_room_root",
			body:     `{"rooms":[{"root":"relative/rooms","marker":".room"}]}`,
			wantText: "root",
		},
		{
			name:     "marker_empty",
			body:     `{"leave_out_markers":[""]}`,
			wantText: "leave_out_markers",
		},
		{
			name:     "marker_dot",
			body:     `{"leave_out_markers":["."]}`,
			wantText: "leave_out_markers",
		},
		{
			name:     "marker_dotdot",
			body:     `{"leave_out_markers":[".."]}`,
			wantText: "leave_out_markers",
		},
		{
			name:     "marker_slash",
			body:     `{"leave_out_markers":["a/b"]}`,
			wantText: "leave_out_markers",
		},
		{
			name:     "marker_backslash",
			body:     `{"leave_out_markers":["a\\b"]}`,
			wantText: "leave_out_markers",
		},
		{
			name:     "marker_nul",
			body:     `{"leave_out_markers":["a\u0000b"]}`,
			wantText: "leave_out_markers",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(SettingsFile(settingsDir), []byte(tc.body), 0o600); err != nil {
				t.Fatalf("write settings: %v", err)
			}
			_, _, err := Load(context.Background())
			if err == nil {
				t.Fatalf("expected validation error containing %q, got nil", tc.wantText)
			}
			if !strings.Contains(err.Error(), tc.wantText) {
				t.Errorf("error %q does not mention %q", err.Error(), tc.wantText)
			}
		})
	}
}

func TestMarshalPreservesRoomsKey(t *testing.T) {
	home := testkit.Env(t)
	settingsDir := filepath.Join(home, ".config", "xs")
	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		t.Fatalf("mkdir settings: %v", err)
	}
	settingsPath := SettingsFile(settingsDir)

	assertKey := func(t *testing.T, label string, data []byte, wantKey, forbidKey string) map[string]any {
		t.Helper()
		var obj map[string]any
		if err := json.Unmarshal(data, &obj); err != nil {
			t.Fatalf("%s: unmarshal marshaled JSON: %v\n%s", label, err, data)
		}
		if _, ok := obj[wantKey]; !ok {
			t.Errorf("%s: missing key %q in:\n%s", label, wantKey, data)
		}
		if _, ok := obj[forbidKey]; ok {
			t.Errorf("%s: unexpected key %q in:\n%s", label, forbidKey, data)
		}
		return obj
	}

	// New/default config and Load with no file write "folder_markers".
	defCfg, _, err := Defaults()
	if err != nil {
		t.Fatalf("Defaults(): %v", err)
	}
	data, err := json.MarshalIndent(defCfg, "", "  ")
	if err != nil {
		t.Fatalf("MarshalIndent(Defaults): %v", err)
	}
	assertKey(t, "defaults", data, "folder_markers", "rooms")

	missingCfg, _, err := Load(context.Background())
	if err != nil {
		t.Fatalf("Load(missing): %v", err)
	}
	data, err = json.MarshalIndent(missingCfg, "", "  ")
	if err != nil {
		t.Fatalf("MarshalIndent(missing): %v", err)
	}
	assertKey(t, "missing file", data, "folder_markers", "rooms")

	// Existing file with neither key writes "folder_markers".
	if err := os.WriteFile(settingsPath, []byte(`{"pack_after_days": 10}`), 0o600); err != nil {
		t.Fatalf("write neither-key settings: %v", err)
	}
	neitherCfg, _, err := Load(context.Background())
	if err != nil {
		t.Fatalf("Load(neither): %v", err)
	}
	data, err = json.MarshalIndent(neitherCfg, "", "  ")
	if err != nil {
		t.Fatalf("MarshalIndent(neither): %v", err)
	}
	assertKey(t, "neither key", data, "folder_markers", "rooms")

	wantRule := []RoomRule{{Root: "/example/work", Marker: "PROJECT.md"}}

	// Existing file with "folder_markers" keeps "folder_markers" after modification.
	if err := os.WriteFile(settingsPath, []byte(`{"folder_markers": [{"root": "/example/work", "marker": "PROJECT.md"}]}`), 0o600); err != nil {
		t.Fatalf("write folder_markers settings: %v", err)
	}
	fmCfg, _, err := Load(context.Background())
	if err != nil {
		t.Fatalf("Load(folder_markers): %v", err)
	}
	fmCfg.PackAfterDays = 21
	data, err = json.MarshalIndent(fmCfg, "", "  ")
	if err != nil {
		t.Fatalf("MarshalIndent(folder_markers): %v", err)
	}
	assertKey(t, "folder_markers preserved", data, "folder_markers", "rooms")
	if err := os.WriteFile(settingsPath, data, 0o600); err != nil {
		t.Fatalf("write back folder_markers: %v", err)
	}
	fmReload, _, err := Load(context.Background())
	if err != nil {
		t.Fatalf("reload folder_markers: %v", err)
	}
	if fmReload.PackAfterDays != 21 || !reflect.DeepEqual(fmReload.Rooms, wantRule) {
		t.Errorf("reloaded folder_markers = (PackAfterDays=%d, Rooms=%+v), want (21, %+v)", fmReload.PackAfterDays, fmReload.Rooms, wantRule)
	}

	// Existing file with "rooms" keeps "rooms" across modify/write/reload/marshal.
	if err := os.WriteFile(settingsPath, []byte(`{"rooms": [{"root": "/example/work", "marker": "PROJECT.md"}]}`), 0o600); err != nil {
		t.Fatalf("write rooms settings: %v", err)
	}
	rmCfg, _, err := Load(context.Background())
	if err != nil {
		t.Fatalf("Load(rooms): %v", err)
	}
	rmCfg.PackAfterDays = 21
	data, err = json.MarshalIndent(rmCfg, "", "  ")
	if err != nil {
		t.Fatalf("MarshalIndent(rooms): %v", err)
	}
	assertKey(t, "rooms preserved", data, "rooms", "folder_markers")
	if err := os.WriteFile(settingsPath, data, 0o600); err != nil {
		t.Fatalf("write back rooms: %v", err)
	}
	rmReload, _, err := Load(context.Background())
	if err != nil {
		t.Fatalf("reload rooms: %v", err)
	}
	if rmReload.PackAfterDays != 21 || !reflect.DeepEqual(rmReload.Rooms, wantRule) {
		t.Errorf("reloaded rooms = (PackAfterDays=%d, Rooms=%+v), want (21, %+v)", rmReload.PackAfterDays, rmReload.Rooms, wantRule)
	}
	data2, err := json.MarshalIndent(rmReload, "", "  ")
	if err != nil {
		t.Fatalf("MarshalIndent(reloaded rooms): %v", err)
	}
	assertKey(t, "rooms preserved after reload", data2, "rooms", "folder_markers")

	// Empty list and null for legacy "rooms" still preserve "rooms".
	for _, tc := range []struct {
		name string
		body string
	}{
		{"rooms_empty", `{"rooms": []}`},
		{"rooms_null", `{"rooms": null}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(settingsPath, []byte(tc.body), 0o600); err != nil {
				t.Fatalf("write settings: %v", err)
			}
			cfg, _, err := Load(context.Background())
			if err != nil {
				t.Fatalf("Load(%s): %v", tc.body, err)
			}
			b, err := json.MarshalIndent(cfg, "", "  ")
			if err != nil {
				t.Fatalf("MarshalIndent(%s): %v", tc.body, err)
			}
			assertKey(t, tc.name, b, "rooms", "folder_markers")
		})
	}

	// Direct json.Unmarshal / json.Marshal round-trip.
	t.Run("json_roundtrip", func(t *testing.T) {
		var uRM Config
		if err := json.Unmarshal([]byte(`{"rooms": [{"root": "/example/work", "marker": "PROJECT.md"}]}`), &uRM); err != nil {
			t.Fatalf("Unmarshal(rooms): %v", err)
		}
		if !reflect.DeepEqual(uRM.Rooms, wantRule) {
			t.Errorf("uRM.Rooms = %+v, want %+v", uRM.Rooms, wantRule)
		}
		b, err := json.Marshal(uRM)
		if err != nil {
			t.Fatalf("Marshal(uRM): %v", err)
		}
		assertKey(t, "unmarshal rooms", b, "rooms", "folder_markers")

		var uFM Config
		if err := json.Unmarshal([]byte(`{"folder_markers": [{"root": "/example/work", "marker": "PROJECT.md"}]}`), &uFM); err != nil {
			t.Fatalf("Unmarshal(folder_markers): %v", err)
		}
		if !reflect.DeepEqual(uFM.Rooms, wantRule) {
			t.Errorf("uFM.Rooms = %+v, want %+v", uFM.Rooms, wantRule)
		}
		b, err = json.Marshal(uFM)
		if err != nil {
			t.Fatalf("Marshal(uFM): %v", err)
		}
		assertKey(t, "unmarshal folder_markers", b, "folder_markers", "rooms")

		var uBoth Config
		err = json.Unmarshal([]byte(`{"rooms": [], "folder_markers": []}`), &uBoth)
		if err == nil || !strings.Contains(err.Error(), "folder_markers") || !strings.Contains(err.Error(), "rooms") {
			t.Errorf("Unmarshal(both) err = %v, want error naming both folder_markers and rooms", err)
		}
	})
}
