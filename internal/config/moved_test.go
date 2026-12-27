package config

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"xs/internal/testkit"
)

func TestFollow(t *testing.T) {
	cases := []struct {
		name  string
		moved []Move
		dir   string
		want  []string
	}{
		{
			name:  "one_move",
			moved: []Move{{Old: "/home/pat/kite", New: "/home/pat/rooms/kite"}},
			dir:   "/home/pat/kite",
			want:  []string{"/home/pat/rooms/kite"},
		},
		{
			name: "chain_of_two",
			moved: []Move{
				{Old: "/a", New: "/b"},
				{Old: "/b", New: "/c"},
			},
			dir:  "/a",
			want: []string{"/b", "/c"},
		},
		{
			name: "folder_below",
			moved: []Move{
				{Old: "/home/pat/kite", New: "/home/pat/rooms/kite"},
				{Old: "/home/pat/rooms/kite", New: "/srv/kite"},
			},
			dir:  "/home/pat/kite/sub/deep",
			want: []string{"/home/pat/rooms/kite/sub/deep", "/srv/kite/sub/deep"},
		},
		{
			name:  "neighbour_not_matched",
			moved: []Move{{Old: "/home/pat/kite", New: "/home/pat/rooms/kite"}},
			dir:   "/home/pat/kite2",
			want:  nil,
		},
		{
			name: "longer_old_wins",
			moved: []Move{
				{Old: "/a", New: "/b"},
				{Old: "/a/sub", New: "/c"},
			},
			dir:  "/a/sub/leaf",
			want: []string{"/c/leaf"},
		},
		{
			name:  "no_move",
			moved: []Move{{Old: "/a", New: "/b"}},
			dir:   "/z",
			want:  nil,
		},
		{
			name:  "empty_list",
			moved: nil,
			dir:   "/a",
			want:  nil,
		},
		{
			name:  "trailing_slashes_cleaned",
			moved: []Move{{Old: "/a/", New: "/b/"}},
			dir:   "/a/sub/",
			want:  []string{"/b/sub"},
		},
		{
			name:  "invalid_dir_empty",
			moved: []Move{{Old: "/a", New: "/b"}},
			dir:   "",
			want:  nil,
		},
		{
			name:  "invalid_dir_relative",
			moved: []Move{{Old: "/a", New: "/b"}},
			dir:   "a/sub",
			want:  nil,
		},
		{
			name:  "invalid_dir_root",
			moved: []Move{{Old: "/a", New: "/b"}},
			dir:   "/",
			want:  nil,
		},
		{
			name:  "invalid_dir_nul",
			moved: []Move{{Old: "/a", New: "/b"}},
			dir:   "/a\x00b",
			want:  nil,
		},
		{
			name: "cyclic_input_terminates",
			moved: []Move{
				{Old: "/a", New: "/b"},
				{Old: "/b", New: "/a"},
			},
			dir:  "/a",
			want: []string{"/b", "/a"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Follow(tc.moved, tc.dir)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Follow(%+v, %q) = %#v, want %#v", tc.moved, tc.dir, got, tc.want)
			}
		})
	}
}

func TestLoadMovedValidation(t *testing.T) {
	home := testkit.Env(t)
	settingsDir := filepath.Join(home, ".config", "xs")
	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		t.Fatalf("mkdir settings: %v", err)
	}
	path := SettingsFile(settingsDir)
	defaults, _, err := Defaults()
	if err != nil {
		t.Fatalf("Defaults(): %v", err)
	}

	errCases := []struct {
		name     string
		body     string
		wantText []string
	}{
		{
			name:     "relative_old",
			body:     `{"moved":[{"old":"rel/a","new":"/b"}]}`,
			wantText: []string{"moved[0].old"},
		},
		{
			name:     "relative_new",
			body:     `{"moved":[{"old":"/a","new":"rel/b"}]}`,
			wantText: []string{"moved[0].new"},
		},
		{
			name:     "empty_old",
			body:     `{"moved":[{"old":"","new":"/b"}]}`,
			wantText: []string{"moved[0].old"},
		},
		{
			name:     "empty_new",
			body:     `{"moved":[{"old":"/a","new":""}]}`,
			wantText: []string{"moved[0].new"},
		},
		{
			name:     "nul_old",
			body:     `{"moved":[{"old":"/a\u0000x","new":"/b"}]}`,
			wantText: []string{"moved[0].old"},
		},
		{
			name:     "nul_new",
			body:     `{"moved":[{"old":"/a","new":"/b\u0000x"}]}`,
			wantText: []string{"moved[0].new"},
		},
		{
			name:     "root_old",
			body:     `{"moved":[{"old":"/","new":"/b"}]}`,
			wantText: []string{"moved[0].old"},
		},
		{
			name:     "root_new",
			body:     `{"moved":[{"old":"/a","new":"/"}]}`,
			wantText: []string{"moved[0].new"},
		},
		{
			name:     "root_after_clean",
			body:     `{"moved":[{"old":"/a/..","new":"/b"}]}`,
			wantText: []string{"moved[0].old"},
		},
		{
			name:     "duplicate_old_exact",
			body:     `{"moved":[{"old":"/a","new":"/b"},{"old":"/a","new":"/c"}]}`,
			wantText: []string{"moved[1].old"},
		},
		{
			name:     "duplicate_old_after_clean",
			body:     `{"moved":[{"old":"/a/","new":"/b"},{"old":"/a","new":"/c"}]}`,
			wantText: []string{"moved[1].old"},
		},
		{
			name:     "self_loop",
			body:     `{"moved":[{"old":"/a","new":"/a"}]}`,
			wantText: []string{"moved[0]", "loop"},
		},
		{
			name:     "self_loop_after_clean",
			body:     `{"moved":[{"old":"/a","new":"/a/."}]}`,
			wantText: []string{"moved[0]", "loop"},
		},
		{
			name:     "new_below_old",
			body:     `{"moved":[{"old":"/a","new":"/a/sub"}]}`,
			wantText: []string{"moved[0]", "loop"},
		},
		{
			name:     "new_below_old_shadowed",
			body:     `{"moved":[{"old":"/a","new":"/a/sub"},{"old":"/a/sub","new":"/c"}]}`,
			wantText: []string{"moved[0]", "loop"},
		},
		{
			name:     "two_step_loop",
			body:     `{"moved":[{"old":"/a","new":"/b"},{"old":"/b","new":"/a"}]}`,
			wantText: []string{"moved[", "loop"},
		},
		{
			name:     "three_step_loop",
			body:     `{"moved":[{"old":"/a","new":"/b"},{"old":"/b","new":"/c"},{"old":"/c","new":"/a"}]}`,
			wantText: []string{"moved[", "loop"},
		},
		{
			name:     "below_folder_loop_same_suffix",
			body:     `{"moved":[{"old":"/a","new":"/b"},{"old":"/b/x","new":"/a/x"}]}`,
			wantText: []string{"moved[", "loop"},
		},
		{
			name:     "below_folder_loop_growing",
			body:     `{"moved":[{"old":"/a","new":"/b"},{"old":"/b/x","new":"/a/x/y"}]}`,
			wantText: []string{"moved[", "loop"},
		},
	}
	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatalf("write settings: %v", err)
			}
			_, err := LoadFile(context.Background(), path, defaults)
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			for _, want := range tc.wantText {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err.Error(), want)
				}
			}
		})
	}

	validCases := []struct {
		name string
		body string
	}{
		{
			name: "chain",
			body: `{"moved":[{"old":"/a","new":"/b"},{"old":"/b","new":"/c"}]}`,
		},
		{
			name: "nested_non_loop",
			body: `{"moved":[{"old":"/a","new":"/b"},{"old":"/b/x","new":"/a/y"}]}`,
		},
		{
			name: "sibling_rename",
			body: `{"moved":[{"old":"/a/sub","new":"/a/other"},{"old":"/a","new":"/b"}]}`,
		},
		{
			name: "empty_array",
			body: `{"moved":[]}`,
		},
	}
	for _, tc := range validCases {
		t.Run("valid_"+tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatalf("write settings: %v", err)
			}
			if _, err := LoadFile(context.Background(), path, defaults); err != nil {
				t.Fatalf("unexpected error for %s: %v", tc.name, err)
			}
		})
	}
}
