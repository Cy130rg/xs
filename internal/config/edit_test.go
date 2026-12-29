package config

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func testEditDefaults() Config {
	return Config{
		DataDir:       "/example/data",
		SecretFiles:   []string{},
		PackAfterDays: DefaultPackAfterDays,
		Sources: []Source{
			{Name: "claude", Kind: "claude", Path: "/example/home/.claude/projects"},
			{Name: "agy", Kind: "agy", Path: "/example/home/.gemini/antigravity-cli"},
			{Name: "grok", Kind: "grok", Path: "/example/home/.grok/sessions"},
		},
		Rooms:           []RoomRule{},
		Moved:           []Move{},
		LeaveOutMarkers: []string{},
	}
}

func TestAddSourceJSONTable(t *testing.T) {
	defaults := testEditDefaults()
	cases := []struct {
		name          string
		input         []byte // nil means no file
		wantDefaults  bool
		wantPrefix    string // unchanged prefix before new part
		wantSuffix    string // unchanged suffix after new part
		wantSubstrs   []string
		checkLegacyRm bool
	}{
		{
			name:         "no_file",
			input:        nil,
			wantDefaults: true,
			wantPrefix:   "{\n  \"sources\": [\n",
			wantSuffix:   "\n  ]\n}\n",
		},
		{
			name:         "empty_object",
			input:        []byte("{}"),
			wantDefaults: true,
			wantPrefix:   "{",
			wantSuffix:   "}",
		},
		{
			name:         "empty_object_newline",
			input:        []byte("{}\n"),
			wantDefaults: true,
			wantPrefix:   "{",
			wantSuffix:   "}\n",
		},
		{
			name:         "other_keys_no_sources",
			input:        []byte("{\n  \"pack_after_days\":  12,\n  \"secret_files\": [\"/example/s.env\"]\n}\n"),
			wantDefaults: true,
			wantPrefix:   "{\n  \"pack_after_days\":  12,\n  \"secret_files\": [\"/example/s.env\"]",
			wantSuffix:   "\n}\n",
		},
		{
			name:         "sources_null",
			input:        []byte("{\n  \"pack_after_days\": 3,\n  \"sources\": null,\n  \"secret_files\": []\n}\n"),
			wantDefaults: true,
			wantPrefix:   "{\n  \"pack_after_days\": 3,\n  \"sources\": ",
			wantSuffix:   ",\n  \"secret_files\": []\n}\n",
		},
		{
			name:         "empty_list",
			input:        []byte(`{"sources": []}` + "\n"),
			wantDefaults: false,
			wantPrefix:   `{"sources": [`,
			wantSuffix:   "]}\n",
		},
		{
			name:         "empty_list_multiline",
			input:        []byte("{\n  \"sources\": [\n  ]\n}\n"),
			wantDefaults: false,
			wantPrefix:   "{\n  \"sources\": [",
			wantSuffix:   "\n  ]\n}\n",
		},
		{
			name:         "one_line_odd_spacing",
			input:        []byte(`{ "pack_after_days" : 5 ,  "sources" : [   { "name" : "a" , "kind" : "claude" , "path" : "/example/a" }   ]  }`),
			wantDefaults: false,
			wantPrefix:   `{ "pack_after_days" : 5 ,  "sources" : [   { "name" : "a" , "kind" : "claude" , "path" : "/example/a" }`,
			wantSuffix:   `   ]  }`,
		},
		{
			name: "legacy_rooms_and_worker",
			input: []byte("{\n" +
				"  \"rooms\": [{\"root\": \"/example/r\", \"marker\": \"M\"}],\n" +
				"  \"sources\": [\n" +
				"    {\"name\": \"jobs\", \"kind\": \"worker\", \"path\": \"/example/w\", \"worker\": true}\n" +
				"  ]\n" +
				"}\n"),
			wantDefaults:  false,
			wantPrefix:    "{\n  \"rooms\": [{\"root\": \"/example/r\", \"marker\": \"M\"}],\n  \"sources\": [\n    {\"name\": \"jobs\", \"kind\": \"worker\", \"path\": \"/example/w\", \"worker\": true}",
			wantSuffix:    "\n  ]\n}\n",
			wantSubstrs:   []string{`"rooms":`, `"kind": "worker"`, `"worker": true`},
			checkLegacyRm: true,
		},
		{
			name:         "capital_Sources_list",
			input:        []byte("{\n  \"Sources\": [\n    {\"name\": \"a\", \"kind\": \"claude\", \"path\": \"/example/a\"}\n  ]\n}\n"),
			wantDefaults: false,
			wantPrefix:   "{\n  \"Sources\": [\n    {\"name\": \"a\", \"kind\": \"claude\", \"path\": \"/example/a\"}",
			wantSuffix:   "\n  ]\n}\n",
			wantSubstrs:  []string{`"Sources":`},
		},
		{
			name:         "capital_Sources_null",
			input:        []byte("{\"pack_after_days\": 4, \"Sources\": null, \"secret_files\": []}\n"),
			wantDefaults: true,
			wantPrefix:   "{\"pack_after_days\": 4, \"Sources\": ",
			wantSuffix:   ", \"secret_files\": []}\n",
			wantSubstrs:  []string{`"Sources":`},
		},
	}

	for _, tc := range cases {
		for _, attended := range []bool{false, true} {
			mode := "unattended"
			if attended {
				mode = "attended"
			}
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				src := Source{
					Name:   "chat",
					Kind:   "session-format",
					Path:   "/example/r&d/chat",
					Worker: !attended,
					Hidden: false,
				}
				var oldCfg Config
				if tc.input == nil {
					oldCfg = cloneConfig(defaults)
				} else {
					var err error
					oldCfg, err = LoadBytes(tc.input, defaults)
					if err != nil {
						t.Fatalf("LoadBytes(input): %v", err)
					}
				}
				wantCfg := cloneConfig(oldCfg)
				wantCfg.Sources = append(wantCfg.Sources, src)

				updated, wroteDefaults, err := AddSourceJSON(tc.input, defaults, src)
				if err != nil {
					t.Fatalf("AddSourceJSON: %v", err)
				}
				if wroteDefaults != tc.wantDefaults {
					t.Errorf("wroteDefaults = %v, want %v", wroteDefaults, tc.wantDefaults)
				}

				gotCfg, err := LoadBytes(updated, defaults)
				if err != nil {
					t.Fatalf("LoadBytes(updated): %v\nupdated:\n%s", err, updated)
				}
				if !reflect.DeepEqual(gotCfg, wantCfg) {
					t.Errorf("loaded config mismatch:\ngot:  %+v\nwant: %+v\nupdated:\n%s", gotCfg, wantCfg, updated)
				}
				if tc.checkLegacyRm && !gotCfg.legacyRoomsKey {
					t.Errorf("legacyRoomsKey lost after AddSourceJSON")
				}

				text := string(updated)
				if !strings.HasPrefix(text, tc.wantPrefix) {
					t.Errorf("prefix changed:\ngot:\n%q\nwant prefix:\n%q", text, tc.wantPrefix)
				}
				if !strings.HasSuffix(text, tc.wantSuffix) {
					t.Errorf("suffix changed:\ngot:\n%q\nwant suffix:\n%q", text, tc.wantSuffix)
				}
				if !strings.HasPrefix(text, tc.wantPrefix) || !strings.HasSuffix(text, tc.wantSuffix) {
					return
				}
				inserted := text[len(tc.wantPrefix) : len(text)-len(tc.wantSuffix)]
				if !strings.Contains(inserted, `"/example/r&d/chat"`) || strings.Contains(inserted, `\u0026`) {
					t.Errorf("ampersand escaped or path missing in inserted text: %q", inserted)
				}
				if strings.Contains(inserted, `"hidden"`) {
					t.Errorf("inserted text unexpectedly contains hidden: %q", inserted)
				}
				if attended {
					if !strings.Contains(inserted, `"unattended": false`) {
						t.Errorf("attended inserted text missing unattended:false: %q", inserted)
					}
				} else {
					if strings.Contains(inserted, `"unattended"`) {
						t.Errorf("default inserted text unexpectedly contains unattended: %q", inserted)
					}
				}
				for _, sub := range tc.wantSubstrs {
					if !strings.Contains(text, sub) {
						t.Errorf("updated text missing %q:\n%s", sub, text)
					}
				}
				// Re-check JSON validity via standard unmarshaler.
				if !json.Valid(updated) {
					t.Errorf("updated JSON is invalid:\n%s", updated)
				}
			})
		}
	}
}

func TestAddSourceJSONErrors(t *testing.T) {
	defaults := testEditDefaults()
	src := Source{Name: "chat", Kind: "session-format", Path: "/example/chat", Worker: true}

	t.Run("duplicate_sources_keys", func(t *testing.T) {
		raw := []byte(`{"sources": [], "Sources": []}`)
		if _, _, err := AddSourceJSON(raw, defaults, src); err == nil || !strings.Contains(err.Error(), "by hand") {
			t.Fatalf("err = %v, want by hand error", err)
		}
	})

	t.Run("top_level_null", func(t *testing.T) {
		raw := []byte(`null`)
		if _, _, err := AddSourceJSON(raw, defaults, src); err == nil || !strings.Contains(err.Error(), "by hand") {
			t.Fatalf("err = %v, want by hand error", err)
		}
	})

	t.Run("invalid_json", func(t *testing.T) {
		raw := []byte(`{broken`)
		if _, _, err := AddSourceJSON(raw, defaults, src); err == nil {
			t.Fatal("expected error for invalid JSON")
		}
	})

	t.Run("verify_mismatch_returns_by_hand", func(t *testing.T) {
		want := cloneConfig(defaults)
		want.Sources = append(want.Sources, src)
		// Valid JSON but missing the new source.
		bad := []byte(`{"sources": []}`)
		if err := verifyAddedSource(bad, defaults, want); err == nil || !strings.Contains(err.Error(), "by hand") {
			t.Fatalf("verifyAddedSource err = %v, want by hand error", err)
		}
		// Invalid JSON fails verification.
		if err := verifyAddedSource([]byte(`{bad`), defaults, want); err == nil || !strings.Contains(err.Error(), "by hand") {
			t.Fatalf("verifyAddedSource invalid err = %v, want by hand error", err)
		}
	})

	t.Run("escaped_sources_key", func(t *testing.T) {
		// \u0053ources decodes to "Sources" which matches sources case-insensitively.
		raw := []byte(`{"\u0053ources": []}`)
		updated, wroteDefaults, err := AddSourceJSON(raw, defaults, src)
		if err != nil {
			t.Fatalf("AddSourceJSON: %v", err)
		}
		if wroteDefaults {
			t.Errorf("wroteDefaults = true, want false")
		}
		if !bytes.HasPrefix(updated, []byte(`{"\u0053ources": [`)) {
			t.Errorf("escaped key modified: %s", updated)
		}
	})

	t.Run("single_line_other_key_then_add", func(t *testing.T) {
		raw := []byte(`{"pack_after_days": 9}`)
		updated, wroteDefaults, err := AddSourceJSON(raw, defaults, src)
		if err != nil {
			t.Fatalf("AddSourceJSON: %v", err)
		}
		if !wroteDefaults {
			t.Errorf("wroteDefaults = false, want true")
		}
		if !bytes.HasPrefix(updated, []byte(`{"pack_after_days": 9`)) || !bytes.HasSuffix(updated, []byte(`}`)) {
			t.Errorf("unexpected splice: %s", updated)
		}
		if bytes.Contains(updated, []byte("\n")) {
			t.Errorf("single-line file unexpectedly gained newline: %q", updated)
		}
	})
}

func TestAddSourceJSONPreservesOddLineFormatting(t *testing.T) {
	defaults := testEditDefaults()
	// Source key has a tab indent and trailing comma-less element with spaces/comment-free trailing newline.
	raw := []byte("{\n\t\"sources\": [\n\t\t{\"name\": \"one\", \"kind\": \"claude\", \"path\": \"/example/one\"}\n\t]\n}\n")
	src := Source{Name: "two", Kind: "session-format", Path: "/example/two", Worker: true}
	updated, wroteDefaults, err := AddSourceJSON(raw, defaults, src)
	if err != nil {
		t.Fatalf("AddSourceJSON: %v", err)
	}
	if wroteDefaults {
		t.Fatalf("wroteDefaults = true, want false")
	}
	wantPrefix := "{\n\t\"sources\": [\n\t\t{\"name\": \"one\", \"kind\": \"claude\", \"path\": \"/example/one\"}"
	wantSuffix := "\n\t]\n}\n"
	if !strings.HasPrefix(string(updated), wantPrefix) || !strings.HasSuffix(string(updated), wantSuffix) {
		t.Fatalf("tabs/formatting changed:\n%q", string(updated))
	}
	if !strings.Contains(string(updated), ",\n\t\t{\"name\": \"two\"") {
		t.Fatalf("expected new entry to reuse tab indent:\n%q", string(updated))
	}
}

func TestAddSourceJSONWorkerKindDefault(t *testing.T) {
	defaults := testEditDefaults()
	defaults.Sources = append(defaults.Sources,
		Source{Name: "w_unatt", Kind: "worker", Path: "/example/w1", Worker: true},
		Source{Name: "w_att", Kind: "worker", Path: "/example/w2", Worker: false},
	)
	src := Source{Name: "chat", Kind: "session-format", Path: "/example/chat", Worker: true}
	updated, wroteDefaults, err := AddSourceJSON(nil, defaults, src)
	if err != nil {
		t.Fatalf("AddSourceJSON: %v", err)
	}
	if !wroteDefaults {
		t.Fatalf("wroteDefaults = false, want true")
	}
	text := string(updated)
	if !strings.Contains(text, `{"name": "w_unatt", "kind": "worker", "path": "/example/w1"}`) {
		t.Errorf("worker kind with Worker=true should omit unattended:\n%s", text)
	}
	if !strings.Contains(text, `{"name": "w_att", "kind": "worker", "path": "/example/w2", "unattended": false}`) {
		t.Errorf("worker kind with Worker=false should write unattended:false:\n%s", text)
	}
	got, err := LoadBytes(updated, defaults)
	if err != nil {
		t.Fatalf("LoadBytes: %v\n%s", err, text)
	}
	want := cloneConfig(defaults)
	want.Sources = append(want.Sources, src)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("loaded config mismatch:\ngot:  %+v\nwant: %+v", got, want)
	}
}
