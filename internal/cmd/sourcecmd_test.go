package cmd

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xs/internal/config"
	"xs/internal/rooms"
	"xs/internal/testkit"
)

func runSourceCmd(ctx context.Context, args ...string) (code int, out, errStr string) {
	var outBuf, errBuf bytes.Buffer
	code = Source(ctx, IO{Out: &outBuf, Err: &errBuf}, args)
	return code, outBuf.String(), errBuf.String()
}

func writeSourceRawSettings(t *testing.T, home string, data []byte) string {
	t.Helper()
	dir := filepath.Join(home, ".config", "xs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSourceList(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)

	// No settings file: built-in sources, claude exists, agy and grok missing.
	claudeDir := filepath.Join(home, ".claude", "projects")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	code, out, errStr := runSourceCmd(ctx, "list")
	if code != ExitOK || errStr != "" {
		t.Fatalf("source list code=%d err=%q", code, errStr)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want 3:\n%s", len(lines), out)
	}
	if lines[0] != "claude kind=claude "+claudeDir {
		t.Errorf("line 0 = %q", lines[0])
	}
	if lines[1] != "agy kind=agy [no such folder] "+filepath.Join(home, ".gemini", "antigravity-cli") {
		t.Errorf("line 1 = %q", lines[1])
	}
	if lines[2] != "grok kind=grok [no such folder] "+filepath.Join(home, ".grok", "sessions") {
		t.Errorf("line 2 = %q", lines[2])
	}

	// Legacy worker kind shown as session-format, tags ordered [unattended] [hidden] [no such folder],
	// and control characters cleaned.
	base := t.TempDir()
	chatDir := filepath.Join(base, "chat")
	if err := os.MkdirAll(chatDir, 0o700); err != nil {
		t.Fatal(err)
	}
	notADir := filepath.Join(base, "regular-file")
	if err := os.WriteFile(notADir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctrlDirJSON := filepath.Join(base, `bad\u001b[31mname`)
	raw := `{
  "sources": [
    {"name": "jobs", "kind": "worker", "path": "` + filepath.Join(base, "missing") + `", "worker": true},
    {"name": "chat", "kind": "session-format", "path": "` + chatDir + `"},
    {"name": "ctrl\u001b[2J", "kind": "session-format", "path": "` + ctrlDirJSON + `", "unattended": false},
    {"name": "file", "kind": "session-format", "path": "` + notADir + `", "unattended": false}
  ]
}`
	writeSourceRawSettings(t, home, []byte(raw))
	code, out, errStr = runSourceCmd(ctx, "list")
	if code != ExitOK || errStr != "" {
		t.Fatalf("source list custom code=%d err=%q", code, errStr)
	}
	lines = strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("got %d lines, want 4:\n%s", len(lines), out)
	}
	if lines[0] != "jobs kind=session-format [unattended] [hidden] [no such folder] "+filepath.Join(base, "missing") {
		t.Errorf("jobs line = %q", lines[0])
	}
	if lines[1] != "chat kind=session-format [unattended] "+chatDir {
		t.Errorf("chat line = %q", lines[1])
	}
	if strings.ContainsRune(lines[2], 0x1b) {
		t.Errorf("control char leaked in line: %q", lines[2])
	}
	if lines[2] != "ctrl kind=session-format [no such folder] "+filepath.Join(base, "badname") {
		t.Errorf("ctrl line = %q", lines[2])
	}
	if lines[3] != "file kind=session-format [no such folder] "+notADir {
		t.Errorf("file line = %q", lines[3])
	}
}

func TestSourceAddRefusalsLeaveFileUnchanged(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	base := t.TempDir()

	otherSrc := filepath.Join(base, "other")
	otherSub := filepath.Join(otherSrc, "sub")
	linkToOther := filepath.Join(base, "link-other")
	validFile := filepath.Join(base, "file.txt")
	brokenLink := filepath.Join(base, "broken-link")
	dataDir := filepath.Join(home, ".local", "share", "xs")
	dataSub := filepath.Join(dataDir, "raw")
	linkToData := filepath.Join(base, "link-data")
	symSrcReal := filepath.Join(base, "sym-real")
	symSrcLink := filepath.Join(base, "sym-link")
	symSrcChild := filepath.Join(symSrcReal, "child")

	for _, d := range []string{otherSub, dataSub, symSrcChild} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(validFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(otherSrc, linkToOther); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "does-not-exist"), brokenLink); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dataDir, linkToData); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(symSrcReal, symSrcLink); err != nil {
		t.Fatal(err)
	}

	initial := []byte("{\n  \"sources\": [\n    {\"name\": \"existing\", \"kind\": \"session-format\", \"path\": \"" + otherSrc + "\"},\n    {\"name\": \"linked\", \"kind\": \"session-format\", \"path\": \"" + symSrcLink + "\"}\n  ]\n}\n")
	settingsPath := writeSourceRawSettings(t, home, initial)

	cases := []struct {
		name string
		args []string
	}{
		{"empty_name", []string{"add", "", base}},
		{"dot_name", []string{"add", ".", base}},
		{"dotdot_name", []string{"add", "..", base}},
		{"slash_name", []string{"add", "a/b", base}},
		{"backslash_name", []string{"add", `a\b`, base}},
		{"colon_name", []string{"add", "a:b", base}},
		{"space_name", []string{"add", "a b", base}},
		{"taken_existing", []string{"add", "existing", filepath.Join(base, "fresh")}},
		{"taken_builtin_claude", []string{"add", "claude", filepath.Join(base, "fresh")}},
		{"taken_builtin_agy", []string{"add", "agy", filepath.Join(base, "fresh")}},
		{"taken_builtin_grok", []string{"add", "grok", filepath.Join(base, "fresh")}},
		{"missing_dir", []string{"add", "okname", filepath.Join(base, "missing")}},
		{"broken_symlink_dir", []string{"add", "okname", brokenLink}},
		{"regular_file_dir", []string{"add", "okname", validFile}},
		{"same_as_other_source", []string{"add", "okname", otherSrc}},
		{"parent_of_other_source", []string{"add", "okname", base}},
		{"child_of_other_source", []string{"add", "okname", otherSub}},
		{"symlink_to_other_source", []string{"add", "okname", linkToOther}},
		{"child_of_symlink_source", []string{"add", "okname", symSrcChild}},
		{"same_as_data_dir", []string{"add", "okname", dataDir}},
		{"child_of_data_dir", []string{"add", "okname", dataSub}},
		{"symlink_to_data_dir", []string{"add", "okname", linkToData}},
		{"home_tilde_contains_data_dir", []string{"add", "home", "~"}},
		{"home_dir_contains_data_dir", []string{"add", "home", home}},
	}

	if err := os.MkdirAll(filepath.Join(base, "fresh"), 0o700); err != nil {
		t.Fatal(err)
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, out, errStr := runSourceCmd(ctx, tc.args...)
			if code != ExitFail {
				t.Errorf("code = %d, want 1 (out=%q err=%q)", code, out, errStr)
			}
			if out != "" {
				t.Errorf("stdout = %q, want empty", out)
			}
			if errStr == "" {
				t.Errorf("expected error on stderr")
			}
			got, err := os.ReadFile(settingsPath)
			if err != nil {
				t.Fatalf("read settings: %v", err)
			}
			if !bytes.Equal(got, initial) {
				t.Fatalf("settings.json changed on refusal!\ngot:\n%s\nwant:\n%s", got, initial)
			}
		})
	}

	// Refusal when settings don't load leaves file byte-for-byte unchanged.
	for _, bad := range []struct {
		name string
		body []byte
	}{
		{"invalid_json", []byte("{not json")},
		{"unknown_key", []byte(`{"no_such_key": 1}`)},
	} {
		t.Run("bad_settings_"+bad.name, func(t *testing.T) {
			writeSourceRawSettings(t, home, bad.body)
			code, _, errStr := runSourceCmd(ctx, "add", "okname", filepath.Join(base, "fresh"))
			if code != ExitFail || errStr == "" {
				t.Fatalf("code=%d err=%q, want exit 1 with error", code, errStr)
			}
			got, err := os.ReadFile(settingsPath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, bad.body) {
				t.Fatalf("bad settings changed: got %q, want %q", got, bad.body)
			}
		})
	}

	// Custom data_dir in settings.json is checked (not just default paths.Data).
	customData := filepath.Join(base, "custom-data")
	customDataSub := filepath.Join(customData, "raw")
	if err := os.MkdirAll(customDataSub, 0o700); err != nil {
		t.Fatal(err)
	}
	customCfg := []byte("{\n  \"data_dir\": \"" + customData + "\",\n  \"sources\": []\n}\n")
	writeSourceRawSettings(t, home, customCfg)
	for _, dir := range []string{customData, customDataSub} {
		t.Run("custom_data_dir_"+filepath.Base(dir), func(t *testing.T) {
			code, out, errStr := runSourceCmd(ctx, "add", "okname", dir)
			if code != ExitFail || out != "" || errStr == "" {
				t.Fatalf("code=%d out=%q err=%q, want refusal", code, out, errStr)
			}
			got, err := os.ReadFile(settingsPath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, customCfg) {
				t.Fatalf("settings changed on custom data_dir refusal:\ngot:\n%s\nwant:\n%s", got, customCfg)
			}
		})
	}

	// Empty sources list still refuses built-in names.
	empty := []byte(`{"sources": []}`)
	writeSourceRawSettings(t, home, empty)
	for _, builtin := range []string{"claude", "agy", "grok"} {
		code, _, _ := runSourceCmd(ctx, "add", builtin, filepath.Join(base, "fresh"))
		if code != ExitFail {
			t.Errorf("builtin %q allowed when sources is [] (code=%d)", builtin, code)
		}
		got, _ := os.ReadFile(settingsPath)
		if !bytes.Equal(got, empty) {
			t.Fatalf("settings changed when refusing builtin %q", builtin)
		}
	}

	// Sibling folder with shared prefix is allowed.
	sibA := filepath.Join(base, "foo")
	sibB := filepath.Join(base, "foobar")
	if err := os.MkdirAll(sibA, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sibB, 0o700); err != nil {
		t.Fatal(err)
	}
	writeSourceRawSettings(t, home, []byte(`{"sources": [{"name": "foo", "kind": "session-format", "path": "`+sibA+`"}]}`))
	if code, out, errStr := runSourceCmd(ctx, "add", "foobar", sibB); code != ExitOK {
		t.Fatalf("sibling with shared prefix refused: code=%d out=%q err=%q", code, out, errStr)
	}
}

func TestSourceAddHomeRefusedWhenDataDirMissing(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	// No settings file and no data folder yet.
	settingsPath := filepath.Join(home, ".config", "xs", "settings.json")
	code, _, errStr := runSourceCmd(ctx, "add", "home", "~")
	if code != ExitFail || errStr == "" {
		t.Fatalf("code=%d err=%q, want refusal", code, errStr)
	}
	if _, err := os.Lstat(settingsPath); !os.IsNotExist(err) {
		t.Fatalf("expected settings.json not to be created, err=%v", err)
	}
}

func TestSourceAddSymlinkSettings(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	settingsDir := filepath.Join(home, ".config", "xs")
	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dotfilesDir := filepath.Join(t.TempDir(), "dotfiles")
	if err := os.MkdirAll(dotfilesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dotfilesDir, "xs-settings.json")
	orig := []byte("{\n  \"pack_after_days\": 5\n}\n")
	if err := os.WriteFile(target, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(settingsDir, "settings.json")
	if err := os.Symlink(target, linkPath); err != nil {
		t.Fatal(err)
	}
	dropDir := filepath.Join(t.TempDir(), "drop&box")
	if err := os.MkdirAll(dropDir, 0o700); err != nil {
		t.Fatal(err)
	}

	code, out, errStr := runSourceCmd(ctx, "add", "chat", dropDir)
	if code != ExitOK {
		t.Fatalf("code=%d out=%q err=%q", code, out, errStr)
	}
	// Link stays a link pointing at target.
	lfi, err := os.Lstat(linkPath)
	if err != nil {
		t.Fatalf("lstat link: %v", err)
	}
	if lfi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("settings.json is no longer a symlink!")
	}
	dest, err := os.Readlink(linkPath)
	if err != nil || dest != target {
		t.Fatalf("readlink = %q, %v; want %q", dest, err, target)
	}
	// Target file has the new source and unescaped &.
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), dropDir) || strings.Contains(string(data), `\u0026`) {
		t.Errorf("target content unexpected:\n%s", data)
	}
	if !strings.Contains(string(data), `"pack_after_days": 5`) {
		t.Errorf("target lost existing key:\n%s", data)
	}
	// Dotfiles dir permissions untouched.
	dfi, err := os.Stat(dotfilesDir)
	if err != nil {
		t.Fatal(err)
	}
	if dfi.Mode().Perm() != 0o755 {
		t.Errorf("dotfiles dir perm = %o, want 755", dfi.Mode().Perm())
	}

	// Dangling symlink refuses and stays dangling.
	dangling := filepath.Join(t.TempDir(), "dangling.json")
	_ = os.Remove(linkPath)
	if err := os.Symlink(filepath.Join(t.TempDir(), "nowhere.json"), dangling); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dangling, linkPath); err != nil {
		t.Fatal(err)
	}
	if code, _, errStr := runSourceCmd(ctx, "add", "chat2", dropDir); code != ExitFail || !strings.Contains(errStr, "leads nowhere") {
		t.Fatalf("dangling link add code=%d err=%q, want 1 mentioning leads nowhere", code, errStr)
	}
	if lfi, err := os.Lstat(linkPath); err != nil || lfi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("dangling link was replaced: %v", err)
	}
	if code, _, errStr := runSourceCmd(ctx, "list"); code != ExitFail || !strings.Contains(errStr, "leads nowhere") {
		t.Fatalf("dangling link list code=%d err=%q, want 1 mentioning leads nowhere", code, errStr)
	}
}

func TestSourceAddFlagsMessagesAndRelativeDir(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	base := t.TempDir()
	d1 := filepath.Join(base, "one")
	d2 := filepath.Join(base, "two")
	d3 := filepath.Join(base, "three")
	for _, d := range []string{d1, d2, d3} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// Relative DIR without settings file, no --attended.
	t.Chdir(base)
	code, out, errStr := runSourceCmd(ctx, "add", "first", "one")
	if code != ExitOK || errStr != "" {
		t.Fatalf("add first code=%d out=%q err=%q", code, out, errStr)
	}
	settingsPath := filepath.Join(home, ".config", "xs", "settings.json")
	if !strings.Contains(out, settingsPath) || !strings.Contains(out, "xs collect") {
		t.Errorf("first add stdout missing settings path or xs collect:\n%s", out)
	}
	if !strings.Contains(out, "[unattended]") || !strings.Contains(out, `"unattended": false`) {
		t.Errorf("first add stdout missing unattended guidance:\n%s", out)
	}
	if !strings.Contains(out, sourceFixedListNotice) {
		t.Errorf("first add stdout missing fixed-list notice:\n%s", out)
	}
	cfg, _, err := config.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	last := cfg.Sources[len(cfg.Sources)-1]
	if last.Name != "first" || last.Kind != "session-format" || last.Path != d1 || !last.Worker || last.Hidden {
		t.Errorf("first source = %+v, want abs path %q unattended", last, d1)
	}

	// --attended between NAME and DIR: no unattended line, no fixed-list notice.
	code, out, errStr = runSourceCmd(ctx, "add", "second", "--attended", d2)
	if code != ExitOK || errStr != "" {
		t.Fatalf("add second code=%d out=%q err=%q", code, out, errStr)
	}
	if strings.Contains(out, "[unattended]") {
		t.Errorf("second add (--attended) printed unattended line:\n%s", out)
	}
	if strings.Contains(out, sourceFixedListNotice) {
		t.Errorf("second add unexpectedly printed fixed-list notice:\n%s", out)
	}

	// --attended at the end.
	code, out, errStr = runSourceCmd(ctx, "add", "third", d3, "--attended")
	if code != ExitOK || errStr != "" {
		t.Fatalf("add third code=%d out=%q err=%q", code, out, errStr)
	}
	if strings.Contains(out, "[unattended]") || strings.Contains(out, sourceFixedListNotice) {
		t.Errorf("third add stdout unexpected:\n%s", out)
	}
	cfg, _, err = config.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s := cfg.Sources[len(cfg.Sources)-2]; s.Name != "second" || s.Worker {
		t.Errorf("second source = %+v, want attended", s)
	}
	if s := cfg.Sources[len(cfg.Sources)-1]; s.Name != "third" || s.Worker {
		t.Errorf("third source = %+v, want attended", s)
	}
}

func TestSourceWrongArgsPrintSearchHint(t *testing.T) {
	ctx := context.Background()
	_ = testkit.Env(t)

	cases := [][]string{
		{},
		{"code"},
		{"list", "extra"},
		{"list", "--bad"},
		{"add"},
		{"add", "onlyone"},
		{"add", "a", "b", "c"},
		{"add", "--bad", "a", "b"},
	}
	for _, args := range cases {
		code, out, errStr := runSourceCmd(ctx, args...)
		if code != ExitUsage {
			t.Errorf("source %v: code=%d, want 2 (err=%q)", args, code, errStr)
		}
		if out != "" {
			t.Errorf("source %v: stdout=%q, want empty", args, out)
		}
		if !strings.Contains(errStr, sourceSearchHint) {
			t.Errorf("source %v: stderr missing search hint:\n%s", args, errStr)
		}
	}
}

type fakeSourceFileInfo struct {
	name string
	id   int
}

func (f fakeSourceFileInfo) Name() string       { return f.name }
func (f fakeSourceFileInfo) Size() int64        { return 0 }
func (f fakeSourceFileInfo) Mode() fs.FileMode  { return fs.ModeDir | 0o700 }
func (f fakeSourceFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeSourceFileInfo) IsDir() bool        { return true }
func (f fakeSourceFileInfo) Sys() any           { return f.id }

type fakeSourceDisk struct {
	ignoresCase bool
	dirs        map[string]int
	lstatErr    map[string]error
}

func (d *fakeSourceDisk) Lstat(path string) (os.FileInfo, error) {
	if err, ok := d.lstatErr[path]; ok {
		return nil, err
	}
	if id, ok := d.dirs[path]; ok {
		return fakeSourceFileInfo{name: filepath.Base(path), id: id}, nil
	}
	return nil, os.ErrNotExist
}

func (d *fakeSourceDisk) SameFile(a, b os.FileInfo) bool {
	fa, okA := a.(fakeSourceFileInfo)
	fb, okB := b.(fakeSourceFileInfo)
	return okA && okB && fa.id == fb.id
}

func (d *fakeSourceDisk) IgnoresCase(string) (bool, error) {
	return d.ignoresCase, nil
}

func TestSourceAddCaseInsensitiveOverlap(t *testing.T) {
	ctx := context.Background()
	home := testkit.Env(t)
	base := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}

	upperDrops := filepath.Join(base, "Drops")
	lowerDrops := filepath.Join(base, "drops")
	upperChat := filepath.Join(upperDrops, "Chat")
	lowerChat := filepath.Join(lowerDrops, "chat")
	lowerChatSub := filepath.Join(lowerChat, "sub")
	upperDataRoot := filepath.Join(base, "DataRoot")
	lowerDataRoot := filepath.Join(base, "dataroot")
	upperData := filepath.Join(upperDataRoot, "xs")
	lowerData := filepath.Join(lowerDataRoot, "XS")
	otherDir := filepath.Join(lowerDrops, "other")

	for _, dir := range []string{upperChat, lowerChatSub, upperData, lowerData, otherDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	d := &fakeSourceDisk{
		ignoresCase: true,
		dirs: map[string]int{
			"/":           1,
			base:          2,
			upperDrops:    3,
			lowerDrops:    3,
			upperChat:     4,
			lowerChat:     4,
			upperDataRoot: 5,
			lowerDataRoot: 5,
			upperData:     6,
			lowerData:     6,
			otherDir:      7,
		},
		lstatErr: map[string]error{},
	}
	t.Cleanup(rooms.UseDisk(d))

	initial := []byte("{\n  \"data_dir\": \"" + upperData + "\",\n  \"sources\": [\n    {\"name\": \"existing\", \"kind\": \"session-format\", \"path\": \"" + upperChat + "\"}\n  ]\n}\n")
	settingsPath := writeSourceRawSettings(t, home, initial)

	cases := []struct {
		name string
		dir  string
	}{
		{"same_source_diff_case", lowerChat},
		{"child_of_source_diff_case", lowerChatSub},
		{"parent_of_source_diff_case", lowerDrops},
		{"same_data_dir_diff_case", lowerData},
		{"parent_of_data_dir_diff_case", lowerDataRoot},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, out, errStr := runSourceCmd(ctx, "add", "chat2", tc.dir)
			if code != ExitFail || out != "" || errStr == "" {
				t.Fatalf("add %q: code=%d out=%q err=%q, want refusal", tc.dir, code, out, errStr)
			}
			got, err := os.ReadFile(settingsPath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, initial) {
				t.Fatalf("settings.json changed on refusal:\ngot:\n%s\nwant:\n%s", got, initial)
			}
		})
	}

	t.Run("disk_error_refuses", func(t *testing.T) {
		d.lstatErr[lowerChat] = errors.New("permission denied")
		defer delete(d.lstatErr, lowerChat)
		code, out, errStr := runSourceCmd(ctx, "add", "chat2", lowerChat)
		if code != ExitFail || out != "" || !strings.Contains(errStr, "cannot compare folder") {
			t.Fatalf("disk error: code=%d out=%q err=%q, want refusal mentioning cannot compare folder", code, out, errStr)
		}
		got, err := os.ReadFile(settingsPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, initial) {
			t.Fatalf("settings.json changed on disk error refusal")
		}
	})

	t.Run("non_overlapping_allowed", func(t *testing.T) {
		code, out, errStr := runSourceCmd(ctx, "add", "other", otherDir)
		if code != ExitOK || errStr != "" {
			t.Fatalf("add other: code=%d out=%q err=%q, want ok", code, out, errStr)
		}
	})
}

func TestSourceAddSanitizesOutput(t *testing.T) {
	ctx := context.Background()
	_ = testkit.Env(t)
	base := t.TempDir()

	cfgHome := filepath.Join(base, "cfg\x1b[32mgreen")
	settingsDir := filepath.Join(cfgHome, "xs")
	dotDir := filepath.Join(base, "dot\x1b[33myellow")
	dropDir := filepath.Join(base, "drop")
	for _, d := range []string{settingsDir, dotDir, dropDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(dotDir, "settings.json")
	if err := os.WriteFile(target, []byte("{\"sources\": []}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(settingsDir, "settings.json")
	if err := os.Symlink(target, linkPath); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", cfgHome)

	code, out, errStr := runSourceCmd(ctx, "add", "chat\x1b[31mred", dropDir)
	if code != ExitOK || errStr != "" {
		t.Fatalf("code=%d out=%q err=%q, want ok", code, out, errStr)
	}
	if strings.ContainsRune(out, 0x1b) {
		t.Fatalf("control character leaked in stdout: %q", out)
	}
	for _, want := range []string{"chatred", "cfggreen", "dotyellow"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout missing sanitized %q:\n%s", want, out)
		}
	}

	// Error path: missing dir with ANSI escape and config path with ANSI escape.
	missingDir := filepath.Join(base, "miss\x1b[31mfolder")
	code, _, errStr = runSourceCmd(ctx, "add", "bad2", missingDir)
	if code != ExitFail || errStr == "" {
		t.Fatalf("missing dir: code=%d err=%q, want refusal", code, errStr)
	}
	if strings.ContainsRune(errStr, 0x1b) {
		t.Fatalf("control character leaked in missing-dir stderr: %q", errStr)
	}

	// Error path: dangling settings symlink under ANSI config path.
	_ = os.Remove(linkPath)
	if err := os.Symlink(filepath.Join(dotDir, "nowhere.json"), linkPath); err != nil {
		t.Fatal(err)
	}
	code, _, errStr = runSourceCmd(ctx, "add", "bad3", dropDir)
	if code != ExitFail || errStr == "" {
		t.Fatalf("dangling link: code=%d err=%q, want refusal", code, errStr)
	}
	if strings.ContainsRune(errStr, 0x1b) {
		t.Fatalf("control character leaked in dangling-link stderr: %q", errStr)
	}
}
