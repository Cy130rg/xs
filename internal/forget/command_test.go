package forget

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xs/internal/core"
	"xs/internal/fsx"
	"xs/internal/index"
	"xs/internal/lock"
	"xs/internal/raw"
	"xs/internal/testkit"
)

func TestFolderPartialFailureAndUnindexed(t *testing.T) {
	ctx := context.Background()
	dataDir, held, db := openFixture(t)
	ts := time.Date(2026, 6, 2, 10, 0, 0, 0, time.UTC)
	dir := filepath.Join(t.TempDir(), "proj")

	okID := core.SessionID{Source: "claude", Native: "ok-1"}
	badID := core.SessionID{Source: "claude", Native: "bad-1"}
	rawOnlyID := core.SessionID{Source: "claude", Native: "raw-only"}

	copyRaw(t, held, dataDir, okID.Source, okID.Native, ts, map[string][]byte{"p/ok-1.jsonl": []byte("{\"text\":\"ok\"}\n")})
	copyRaw(t, held, dataDir, badID.Source, badID.Native, ts, map[string][]byte{"p/bad-1.jsonl": []byte("{\"text\":\"bad\"}\n")})
	copyRaw(t, held, dataDir, rawOnlyID.Source, rawOnlyID.Native, ts, map[string][]byte{"p/raw-only.jsonl": []byte("{\"text\":\"unindexed\"}\n")})

	for _, id := range []core.SessionID{okID, badID} {
		if err := db.WriteSession(ctx, held, core.Session{
			ID: id, Engine: "claude", Cwd: dir, Cwds: []string{dir}, Kind: core.KindConversation,
			Turns: []core.Turn{{Seq: 1, Role: core.RoleUser, Text: "text " + id.Native}},
		}); err != nil {
			t.Fatalf("WriteSession(%s): %v", id, err)
		}
	}

	// Corrupt badID's state file so raw.Remove fails for it.
	stateDir := filepath.Join(dataDir, "state")
	items, err := raw.List(ctx, dataDir)
	if err != nil {
		t.Fatalf("raw.List: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("raw.List len = %d, want 3", len(items))
	}
	entries, err := filepath.Glob(filepath.Join(stateDir, "*.json"))
	if err != nil {
		t.Fatalf("glob state: %v", err)
	}
	for _, p := range entries {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read state: %v", err)
		}
		if strings.Contains(string(b), `"bad-1"`) {
			if err := os.WriteFile(p, []byte("{corrupt"), 0o600); err != nil {
				t.Fatalf("corrupt state: %v", err)
			}
		}
	}

	leftover := filepath.Join(dataDir, fsx.TempPrefix+"folder-left")
	extraIdx := filepath.Join(dataDir, index.FileName+".new")
	if err := os.WriteFile(leftover, []byte("left"), 0o600); err != nil {
		t.Fatalf("write leftover: %v", err)
	}
	if err := os.WriteFile(extraIdx, []byte("extra"), 0o600); err != nil {
		t.Fatalf("write extra index: %v", err)
	}

	n, err := Folder(ctx, held, dataDir, db, dir)
	if err == nil {
		t.Fatal("Folder() succeeded, want joined error")
	}
	if n != 1 {
		t.Errorf("Folder() erased = %d, want 1", n)
	}
	for _, absent := range []string{leftover, extraIdx} {
		if _, statErr := os.Lstat(absent); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected %s cleaned up even after partial failure, err=%v", absent, statErr)
		}
	}
	msg := err.Error()
	for _, want := range []string{"1 raw session", fmt.Sprintf("%q", rawOnlyID.String()), "xs collect"} {
		if !strings.Contains(msg, want) {
			t.Errorf("Folder() error %q missing %q", msg, want)
		}
	}
	// raw-only remains in raw.
	if st, rerr := raw.LoadState(ctx, dataDir, rawOnlyID); rerr != nil || len(st.Files) == 0 {
		t.Errorf("raw-only was touched: st=%+v err=%v", st, rerr)
	}
}

func TestCommandAndNilLocks(t *testing.T) {
	ctx := context.Background()
	dataDir, held, db := openFixture(t)
	ts := time.Date(2026, 6, 3, 10, 0, 0, 0, time.UTC)

	dir := filepath.Join(t.TempDir(), "folder")
	parentID := core.SessionID{Source: "claude", Native: "s1"}
	subID := core.SessionID{Source: "claude", Native: "s1.sub"}
	copyRaw(t, held, dataDir, parentID.Source, parentID.Native, ts, map[string][]byte{"p/s1.jsonl": []byte("{\"text\":\"x\"}\n")})
	if err := db.WriteSession(ctx, held, core.Session{
		ID: parentID, Engine: "claude", Cwd: dir, Cwds: []string{dir}, Kind: core.KindConversation,
		Turns: []core.Turn{{Seq: 1, Role: core.RoleUser, Text: "parent"}},
	}); err != nil {
		t.Fatalf("WriteSession(parent): %v", err)
	}
	if err := db.WriteSession(ctx, held, core.Session{
		ID: subID, Engine: "claude", Parent: parentID.String(), Cwd: dir, Cwds: []string{dir}, Kind: core.KindSubagent,
		Turns: []core.Turn{{Seq: 1, Role: core.RoleAssistant, Text: "sub"}},
	}); err != nil {
		t.Fatalf("WriteSession(sub): %v", err)
	}

	// Nil lock refused everywhere that mutates state.
	markers := []string{".xs-leave-out"}
	var out bytes.Buffer
	if err := Session(ctx, nil, dataDir, db, parentID); err == nil {
		t.Error("Session accepted nil lock")
	}
	if _, err := Folder(ctx, nil, dataDir, db, dir); err == nil {
		t.Error("Folder accepted nil lock")
	}
	if err := Command(ctx, nil, dataDir, db, parentID.String(), "", false, markers, nil, &out); err == nil {
		t.Error("Command accepted nil lock")
	}
	if err := Command(ctx, held, dataDir, db, parentID.String(), "", false, nil, nil, &out); err == nil {
		t.Error("Command accepted empty markers for id forget")
	}
	if err := raw.Remove(ctx, nil, dataDir, parentID); err == nil {
		t.Error("raw.Remove accepted nil lock")
	}
	if err := db.RemoveSession(ctx, nil, parentID); err == nil {
		t.Error("db.RemoveSession accepted nil lock")
	}

	// Unknown ID, partial IDs, and subagent ID fail without erasing or listing.
	for _, tc := range []struct {
		name string
		id   string
		want string
	}{
		{"unknown", "claude:nope", "no session"},
		{"no_colon_part", "s", "write the whole ID with its source in front, such as claude:s"},
		{"prefix_part", "claude:s", "no session"},
		{"subagent", subID.String(), fmt.Sprintf("%q", parentID.String())},
	} {
		t.Run("id_"+tc.name, func(t *testing.T) {
			out.Reset()
			err := Command(ctx, held, dataDir, db, tc.id, "", false, markers, nil, &out)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Command(%q) err = %v, want substring %q", tc.id, err, tc.want)
			}
			if list, _ := List(ctx, dataDir); len(list) != 0 {
				t.Errorf("forgotten list modified: %v", list)
			}
		})
	}

	// Control characters are quoted with %q.
	out.Reset()
	badCtrl := "claude:bad\x1b"
	if err := Command(ctx, held, dataDir, db, badCtrl, "", false, markers, nil, &out); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", badCtrl)) {
		t.Errorf("control char id not quoted: err=%v", err)
	}

	// Declining folder confirmation erases nothing.
	for _, tc := range []struct {
		name  string
		input string
	}{
		{"y_only", "y\n"},
		{"empty_line", "\n"},
	} {
		t.Run("decline_"+tc.name, func(t *testing.T) {
			out.Reset()
			if err := Command(ctx, held, dataDir, db, "", dir, false, markers, strings.NewReader(tc.input), &out); err != nil {
				t.Fatalf("Command(decline %s): %v", tc.name, err)
			}
			if !strings.Contains(out.String(), "Nothing was erased.") {
				t.Errorf("output = %q, want Nothing was erased.", out.String())
			}
			if ids, _ := InFolder(ctx, db, dir); len(ids) != 1 {
				t.Errorf("session erased on %s: ids=%v", tc.name, ids)
			}
		})
	}

	// Nobody there to answer: an error, and nothing is erased.
	for name, in := range map[string]io.Reader{"nil": nil, "ends_at_once": strings.NewReader("")} {
		if err := Command(ctx, held, dataDir, db, "", dir, false, markers, in, &out); err == nil || !strings.Contains(err.Error(), "nothing was erased; a person has to run this in a terminal") {
			t.Errorf("Command(%s) error = %v, want nothing was erased", name, err)
		}
		if ids, _ := InFolder(ctx, db, dir); len(ids) != 1 {
			t.Errorf("session erased on %s: ids=%v", name, ids)
		}
	}

	// Accepting with "yes\n" erases and reports untouched copies.
	out.Reset()
	if err := Command(ctx, held, dataDir, db, "", dir, false, markers, strings.NewReader("yes\n"), &out); err != nil {
		t.Fatalf("Command(yes): %v", err)
	}
	wantNotTouched := "Not touched: the AI tools' own copies (Claude Code: ~/.claude/projects, agy: ~/.gemini/antigravity-cli, Grok: ~/.grok/sessions), a workers' drop folder, and backups of xs's data folder.\n"
	for _, want := range []string{"Erased 1 session.\n", wantNotTouched} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("summary missing %q: %q", want, out.String())
		}
	}

	// Empty folder returns error and prints message.
	out.Reset()
	if err := Command(ctx, held, dataDir, db, "", dir, false, markers, nil, &out); err == nil {
		t.Error("Command(empty folder) succeeded, want error")
	}
	if !strings.Contains(out.String(), "No sessions found") {
		t.Errorf("output = %q, want No sessions found", out.String())
	}

	// --yes skips prompt.
	id2 := core.SessionID{Source: "claude", Native: "s2"}
	if err := db.WriteSession(ctx, held, core.Session{
		ID: id2, Engine: "claude", Cwd: dir, Cwds: []string{dir}, Kind: core.KindConversation,
		Turns: []core.Turn{{Seq: 1, Role: core.RoleUser, Text: "second"}},
	}); err != nil {
		t.Fatalf("WriteSession(s2): %v", err)
	}
	out.Reset()
	if err := Command(ctx, held, dataDir, db, "", dir, true, markers, nil, &out); err != nil {
		t.Fatalf("Command(--yes): %v", err)
	}
	if strings.Contains(out.String(), "Type \"yes\"") || !strings.Contains(out.String(), "Erased 1 session.") {
		t.Errorf("unexpected --yes output: %q", out.String())
	}
}

func TestCommandWithoutSource(t *testing.T) {
	ctx := context.Background()
	dataDir, held, db := openFixture(t)
	ts := time.Date(2026, 6, 4, 10, 0, 0, 0, time.UTC)
	dir := filepath.Join(t.TempDir(), "proj")

	uniqueID := core.SessionID{Source: "claude", Native: "unique-1"}
	keepID := core.SessionID{Source: "claude", Native: "keep-1"}
	sharedClaude := core.SessionID{Source: "claude", Native: "shared-1"}
	sharedWorker := core.SessionID{Source: "workers", Native: "shared-1"}

	for _, id := range []core.SessionID{uniqueID, keepID, sharedClaude, sharedWorker} {
		copyRaw(t, held, dataDir, id.Source, id.Native, ts, map[string][]byte{
			"p/" + id.Native + ".jsonl": []byte(`{"text":"data ` + id.String() + `"}` + "\n"),
		})
		if err := db.WriteSession(ctx, held, core.Session{
			ID: id, Engine: id.Source, Cwd: dir, Cwds: []string{dir}, Kind: core.KindConversation,
			Turns: []core.Turn{{Seq: 1, Role: core.RoleUser, Text: "data " + id.String()}},
		}); err != nil {
			t.Fatalf("WriteSession(%s): %v", id, err)
		}
	}

	assertStillPresent := func(t *testing.T, id core.SessionID) {
		t.Helper()
		var n int
		if err := db.SQL().QueryRowContext(ctx, `SELECT count(*) FROM sessions WHERE id = ?`, id.String()).Scan(&n); err != nil || n != 1 {
			t.Errorf("session %s count = %d (err=%v), want 1", id, n, err)
		}
		if st, err := raw.LoadState(ctx, dataDir, id); err != nil || len(st.Files) == 0 {
			t.Errorf("raw state for %s missing: st=%+v err=%v", id, st, err)
		}
	}

	markers := []string{".xs-leave-out"}
	// Whole ID matching two sources, none, or only a prefix erase nothing and report exact message.
	for _, tc := range []struct {
		name    string
		id      string
		wantErr string
	}{
		{"two_sources", "shared-1", "write the whole ID with its source in front, such as claude:shared-1"},
		{"none", "nope-1", "write the whole ID with its source in front, such as claude:nope-1"},
		{"prefix", "keep", "write the whole ID with its source in front, such as claude:keep"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := Command(ctx, held, dataDir, db, tc.id, "", false, markers, nil, &out)
			if err == nil || err.Error() != tc.wantErr {
				t.Fatalf("Command(%q) err = %q, want %q", tc.id, err, tc.wantErr)
			}
			for _, bad := range []string{"2", "two", "workers", "sources"} {
				if strings.Contains(strings.ToLower(err.Error()), bad) {
					t.Errorf("Command(%q) err %q leaked %q", tc.id, err.Error(), bad)
				}
			}
			if list, _ := List(ctx, dataDir); len(list) != 0 {
				t.Errorf("forgotten list modified: %v", list)
			}
			for _, id := range []core.SessionID{uniqueID, keepID, sharedClaude, sharedWorker} {
				assertStillPresent(t, id)
			}
		})
	}

	// Control characters in a no-colon ID are quoted.
	t.Run("control_char", func(t *testing.T) {
		var out bytes.Buffer
		badID := "bad\x1b"
		err := Command(ctx, held, dataDir, db, badID, "", false, markers, nil, &out)
		if err == nil {
			t.Fatalf("Command(%q) succeeded, want error", badID)
		}
		if strings.Contains(err.Error(), "\x1b") || !strings.Contains(err.Error(), fmt.Sprintf("%q", "claude:"+badID)) {
			t.Errorf("Command(%q) err = %q, want escaped control char", badID, err.Error())
		}
	})

	// Whole ID fitting one session erases it and leaves others untouched.
	var out bytes.Buffer
	if err := Command(ctx, held, dataDir, db, "unique-1", "", false, markers, nil, &out); err != nil {
		t.Fatalf("Command(unique-1): %v", err)
	}
	if !strings.Contains(out.String(), "Erased 1 session.") {
		t.Errorf("output = %q, want Erased 1 session.", out.String())
	}
	if list, err := List(ctx, dataDir); err != nil || len(list) != 1 || list[0] != uniqueID {
		t.Fatalf("forgotten list = %v (err=%v), want [%v]", list, err, uniqueID)
	}
	var n int
	if err := db.SQL().QueryRowContext(ctx, `SELECT count(*) FROM sessions WHERE id = ?`, uniqueID.String()).Scan(&n); err != nil || n != 0 {
		t.Errorf("unique-1 still in index: n=%d err=%v", n, err)
	}
	if st, err := raw.LoadState(ctx, dataDir, uniqueID); err != nil || len(st.Files) != 0 {
		t.Errorf("unique-1 raw state not erased: st=%+v err=%v", st, err)
	}
	for _, id := range []core.SessionID{keepID, sharedClaude, sharedWorker} {
		assertStillPresent(t, id)
	}

	// Full ID with colon still erases only the named source.
	out.Reset()
	if err := Command(ctx, held, dataDir, db, sharedClaude.String(), "", false, markers, nil, &out); err != nil {
		t.Fatalf("Command(%s): %v", sharedClaude, err)
	}
	if list, err := List(ctx, dataDir); err != nil || len(list) != 2 || list[0] != sharedClaude || list[1] != uniqueID {
		t.Fatalf("forgotten list = %v (err=%v), want [%v %v]", list, err, sharedClaude, uniqueID)
	}
	assertStillPresent(t, sharedWorker)
	assertStillPresent(t, keepID)
}

func TestFolderStopAtEveryStep(t *testing.T) {
	ctx := context.Background()
	ts := time.Date(2026, 6, 6, 10, 0, 0, 0, time.UTC)

	var steps []string
	{
		dataDir, held, db := openFixture(t)
		dir := filepath.Join(t.TempDir(), "disc")
		id := core.SessionID{Source: "claude", Native: "f-disc"}
		if err := db.WriteSession(ctx, held, core.Session{
			ID: id, Engine: "claude", Cwd: dir, Cwds: []string{dir}, Kind: core.KindConversation,
			Turns: []core.Turn{{Seq: 1, Time: ts, Role: core.RoleUser, Text: "disc"}},
		}); err != nil {
			t.Fatalf("WriteSession(disc): %v", err)
		}
		if _, err := folder(ctx, held, dataDir, db, dir, func(s string) error {
			steps = append(steps, s)
			return nil
		}); err != nil {
			t.Fatalf("discover folder steps: %v", err)
		}
	}
	if len(steps) != 5 {
		t.Fatalf("steps = %v, want 5 steps", steps)
	}

	stopErr := errors.New("stopped")
	const secret = "FolderRetrySecretToken"
	for _, count := range []int{1, 2} {
		t.Run(fmt.Sprintf("%d_session", count), func(t *testing.T) {
			for _, stopAt := range steps {
				t.Run(stopAt, func(t *testing.T) {
					dataDir := t.TempDir()
					held, err := lock.Take(ctx, dataDir, time.Second)
					if err != nil {
						t.Fatalf("lock.Take: %v", err)
					}
					t.Cleanup(func() { _ = held.Release() })
					db, err := index.Open(ctx, filepath.Join(dataDir, index.FileName))
					if err != nil {
						t.Fatalf("index.Open: %v", err)
					}

					dir := filepath.Join(t.TempDir(), "target")
					otherDir := filepath.Join(t.TempDir(), "other")
					for i := 1; i <= count; i++ {
						id := core.SessionID{Source: "claude", Native: fmt.Sprintf("f-%d", i)}
						copyRaw(t, held, dataDir, id.Source, id.Native, ts, map[string][]byte{
							"proj/" + id.Native + ".jsonl": []byte(`{"text":"` + secret + `"}` + "\n"),
						})
						if err := db.WriteSession(ctx, held, core.Session{
							ID: id, Engine: "claude", Cwd: dir, Cwds: []string{dir}, Kind: core.KindConversation,
							Turns: []core.Turn{{Seq: 1, Time: ts, Role: core.RoleUser, Text: secret}},
						}); err != nil {
							t.Fatalf("WriteSession(%s): %v", id, err)
						}
					}

					bystander := core.SessionID{Source: "claude", Native: "keep-bystander"}
					bystanderRel := "keep/keep-bystander.jsonl"
					copyRaw(t, held, dataDir, bystander.Source, bystander.Native, ts, map[string][]byte{
						bystanderRel: []byte(`{"text":"safe bystander"}` + "\n"),
					})
					if err := db.WriteSession(ctx, held, core.Session{
						ID: bystander, Engine: "claude", Cwd: otherDir, Cwds: []string{otherDir}, Kind: core.KindConversation,
						Turns: []core.Turn{{Seq: 1, Time: ts, Role: core.RoleUser, Text: "safe bystander"}},
					}); err != nil {
						t.Fatalf("WriteSession(bystander): %v", err)
					}

					if err := os.WriteFile(filepath.Join(dataDir, fsx.TempPrefix+"folder-left"), []byte(secret), 0o600); err != nil {
						t.Fatalf("write leftover: %v", err)
					}
					if err := os.WriteFile(filepath.Join(dataDir, index.FileName+".new"), []byte(secret), 0o600); err != nil {
						t.Fatalf("write extra index: %v", err)
					}

					_, err = folder(ctx, held, dataDir, db, dir, func(s string) error {
						if s == stopAt {
							return stopErr
						}
						return nil
					})
					if !errors.Is(err, stopErr) {
						t.Fatalf("stop at %q: err = %v, want %v", stopAt, err, stopErr)
					}

					var out bytes.Buffer
					retryErr := Command(ctx, held, dataDir, db, "", dir, true, []string{".xs-leave-out"}, nil, &out)
					wantNone := (count == 1 && stopAt != "list") || (count == 2 && (stopAt == "leftovers" || stopAt == "index-extra"))
					if wantNone {
						if retryErr == nil || !strings.Contains(retryErr.Error(), "no sessions found") {
							t.Fatalf("retry after %q: err = %v, want no sessions found", stopAt, retryErr)
						}
						if strings.Contains(retryErr.Error(), "xs collect") || strings.Contains(retryErr.Error(), "raw session") {
							t.Fatalf("retry after %q: unexpected unindexed raw error %v", stopAt, retryErr)
						}
					} else if retryErr != nil {
						t.Fatalf("retry after %q: unexpected err = %v", stopAt, retryErr)
					}

					if err := db.Close(); err != nil {
						t.Fatalf("db.Close: %v", err)
					}
					testkit.NoSecretIn(t, dataDir, secret)

					ro, err := index.OpenRead(ctx, filepath.Join(dataDir, index.FileName))
					if err != nil {
						t.Fatalf("OpenRead: %v", err)
					}
					defer func() { _ = ro.Close() }()
					var n int
					if err := ro.SQL().QueryRow(`SELECT count(*) FROM sessions WHERE id = ?`, bystander.String()).Scan(&n); err != nil || n != 1 {
						t.Errorf("bystander session count = %d (err=%v), want 1", n, err)
					}
					if _, err := os.Stat(filepath.Join(dataDir, "raw", bystander.Source, bystanderRel)); err != nil {
						t.Errorf("bystander raw file missing: %v", err)
					}
				})
			}
		})
	}
}

func TestCommandReportsKeptByParent(t *testing.T) {
	ctx := context.Background()
	ts := time.Date(2026, 6, 7, 10, 0, 0, 0, time.UTC)

	cases := []struct {
		name     string
		children []string
		wantLine string
	}{
		{"zero", nil, ""},
		{"one", []string{"runs:a"}, "1 session names it as its parent and stays: runs:a.\n"},
		{"two", []string{"runs:a", "runs:b"}, "2 sessions name it as their parent and stay: runs:a, runs:b.\n"},
		{"five", []string{"runs:a", "runs:b", "runs:c", "runs:d", "runs:e"}, "5 sessions name it as their parent and stay: runs:a, runs:b, runs:c, runs:d, runs:e.\n"},
		{"seven", []string{"runs:a", "runs:b", "runs:c", "runs:d", "runs:e", "runs:f", "runs:g"}, "7 sessions name it as their parent and stay: runs:a, runs:b, runs:c, runs:d, runs:e and 2 more.\n"},
		{"ctrl_char_cleaned", []string{"runs:bad\x1b[31m!"}, "1 session names it as its parent and stays: runs:bad!.\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dataDir, held, db := openFixture(t)
			base := t.TempDir()
			openDir := filepath.Join(base, "open")
			markedDir := filepath.Join(base, "marked")
			customDir := filepath.Join(base, "custom")
			for _, d := range []string{openDir, markedDir, customDir} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(markedDir, ".xs-leave-out"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(customDir, ".priv"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			parentID := core.SessionID{Source: "claude", Native: "p1"}
			copyRaw(t, held, dataDir, parentID.Source, parentID.Native, ts, map[string][]byte{"p/p1.jsonl": []byte(`{"text":"p"}` + "\n")})
			if err := db.WriteSession(ctx, held, core.Session{
				ID: parentID, Engine: "claude", Cwd: openDir, Cwds: []string{openDir}, Kind: core.KindConversation,
				Turns: []core.Turn{{Seq: 1, Time: ts, Role: core.RoleUser, Text: "p"}},
			}); err != nil {
				t.Fatal(err)
			}
			for _, rawID := range tc.children {
				id, err := core.ParseSessionID(rawID)
				if err != nil {
					t.Fatalf("ParseSessionID(%q): %v", rawID, err)
				}
				if err := db.WriteSession(ctx, held, core.Session{
					ID: id, Engine: "e", Parent: parentID.String(), Cwd: openDir, Cwds: []string{openDir}, Kind: core.KindJob,
					Turns: []core.Turn{{Seq: 1, Time: ts, Role: core.RoleUser, Text: "c"}},
				}); err != nil {
					t.Fatal(err)
				}
			}
			// Left-out children (default marker, custom marker) must not be named or counted.
			for _, lo := range []struct {
				id  core.SessionID
				cwd string
			}{
				{core.SessionID{Source: "runs", Native: "zz-marked"}, markedDir},
				{core.SessionID{Source: "runs", Native: "zz-custom"}, customDir},
			} {
				if err := db.WriteSession(ctx, held, core.Session{
					ID: lo.id, Engine: "e", Parent: parentID.String(), Cwd: lo.cwd, Cwds: []string{lo.cwd}, Kind: core.KindJob,
					Turns: []core.Turn{{Seq: 1, Time: ts, Role: core.RoleUser, Text: "lo"}},
				}); err != nil {
					t.Fatal(err)
				}
			}
			var out bytes.Buffer
			if err := Command(ctx, held, dataDir, db, parentID.String(), "", false, []string{".xs-leave-out", ".priv"}, nil, &out); err != nil {
				t.Fatalf("Command: %v", err)
			}
			wantBase := "Erased 1 session.\nNot touched: the AI tools' own copies (Claude Code: ~/.claude/projects, agy: ~/.gemini/antigravity-cli, Grok: ~/.grok/sessions), a workers' drop folder, and backups of xs's data folder.\n"
			if got := out.String(); got != wantBase+tc.wantLine {
				t.Errorf("stdout =\n%q\nwant:\n%q", got, wantBase+tc.wantLine)
			}
			if strings.Contains(out.String(), "\x1b") || strings.Contains(out.String(), "zz-marked") || strings.Contains(out.String(), "zz-custom") {
				t.Errorf("stdout leaked control char or left-out id: %q", out.String())
			}
		})
	}
}
