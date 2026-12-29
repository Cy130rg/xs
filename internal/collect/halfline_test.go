package collect

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"xs/internal/config"
	"xs/internal/core"
	"xs/internal/index"
	"xs/internal/leaveout"
	"xs/internal/raw"
	"xs/internal/search"
	"xs/internal/source"
	"xs/internal/source/claude"
	"xs/internal/testkit"
)

func assertPackedFiles(t *testing.T, dataDir string, id core.SessionID, st raw.State) {
	t.Helper()
	if !st.Packed {
		t.Fatalf("expected Packed=true, got false")
	}
	for _, fp := range st.Files {
		p := filepath.Join(dataDir, "raw", id.Source, filepath.FromSlash(fp.Rel))
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("plain file %s still exists (err=%v)", fp.Rel, err)
		}
		if _, err := os.Lstat(p + ".zst"); err != nil {
			t.Errorf("packed file %s.zst missing: %v", fp.Rel, err)
		}
	}
}

func TestHalfLineSubagent(t *testing.T) {
	baseTime := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	const (
		sid      = "s1"
		subRel   = "-proj/s1/subagents/agent-a.jsonl"
		findWord = "quartzfinishedline"
	)
	s1ID := core.SessionID{Source: "claude", Native: sid}

	cases := []struct {
		name     string
		onlyHalf bool
		pack     bool
	}{
		{name: "trailing_half_unpacked", onlyHalf: false, pack: false},
		{name: "only_half_unpacked", onlyHalf: true, pack: false},
		{name: "trailing_half_packed", onlyHalf: false, pack: true},
		{name: "only_half_packed", onlyHalf: true, pack: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			testkit.Env(t)
			fastPBKDF2(t)
			ctx := context.Background()
			root := t.TempDir()
			dataDir := filepath.Join(root, "data")
			projRoot := filepath.Join(root, "projects")
			workDir := filepath.Join(root, "work")
			if err := os.MkdirAll(workDir, 0o700); err != nil {
				t.Fatal(err)
			}

			mainPath := filepath.Join(projRoot, "-proj", sid+".jsonl")
			subPath := filepath.Join(projRoot, filepath.FromSlash(subRel))
			writeFileAt(t, mainPath, claudeTestLine(sid, "2026-05-01T12:00:00Z", workDir, "user", "main session text"), baseTime)

			subLine1 := claudeTestLine(sid, "2026-05-01T12:00:01Z", workDir, "assistant", "subagent first complete line")
			subLine2 := claudeTestLine(sid, "2026-05-01T12:00:02Z", workDir, "assistant", "subagent "+findWord)
			half := subLine2[:len(subLine2)/2]

			var initialSub, fullSub string
			if tc.onlyHalf {
				initialSub = half
				fullSub = subLine2
			} else {
				initialSub = subLine1 + half
				fullSub = subLine1 + subLine2
			}
			writeFileAt(t, subPath, initialSub, baseTime)

			src := &countingSource{Source: claude.New("claude", projRoot, false)}
			cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
			held := takeLock(t, dataDir)
			now := baseTime
			if tc.pack {
				now = baseTime.Add(10 * 24 * time.Hour)
			}

			// Run 1: parses once and records Seen.
			rep1, err := Run(ctx, held, cfg, []source.Source{src}, now)
			if err != nil || len(rep1.Failed) != 0 {
				t.Fatalf("Run 1: err=%v failed=%v", err, rep1.Failed)
			}
			if src.parses != 1 {
				t.Fatalf("Run 1 parses = %d, want 1", src.parses)
			}
			st, err := raw.LoadState(ctx, dataDir, s1ID)
			if err != nil {
				t.Fatal(err)
			}
			if got := st.Seen[subRel]; got != int64(len(initialSub)) {
				t.Fatalf("Run 1 Seen[%q] = %d, want %d (Seen=%v)", subRel, got, len(initialSub), st.Seen)
			}
			if tc.onlyHalf {
				if slices.ContainsFunc(st.Files, func(fp raw.FileProgress) bool { return fp.Rel == subRel }) {
					t.Fatalf("only-half file entered st.Files: %+v", st.Files)
				}
				rawSub := filepath.Join(dataDir, "raw", "claude", filepath.FromSlash(subRel))
				for _, p := range []string{rawSub, rawSub + ".zst"} {
					if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("only-half raw file %s exists (err=%v)", p, err)
					}
				}
			}
			if tc.pack {
				assertPackedFiles(t, dataDir, s1ID, st)
			}

			// Runs 2 and 3: do not parse again and leave packed sessions packed.
			for runNum := 2; runNum <= 3; runNum++ {
				rep, err := Run(ctx, held, cfg, []source.Source{src}, now)
				if err != nil || len(rep.Failed) != 0 || len(rep.Done) != 0 {
					t.Fatalf("Run %d: err=%v rep=%+v, want nothing done", runNum, err, rep)
				}
				if src.parses != 1 {
					t.Fatalf("Run %d parses = %d, want 1", runNum, src.parses)
				}
				if tc.pack {
					st, err = raw.LoadState(ctx, dataDir, s1ID)
					if err != nil {
						t.Fatal(err)
					}
					assertPackedFiles(t, dataDir, s1ID, st)
				}
			}

			// Finish the half line and bump mtime.
			writeFileAt(t, subPath, fullSub, baseTime.Add(time.Minute))

			// Run 4: parses once more, indexes the finished line, and clears Seen.
			rep4, err := Run(ctx, held, cfg, []source.Source{src}, now)
			if err != nil || len(rep4.Failed) != 0 {
				t.Fatalf("Run 4: err=%v failed=%v", err, rep4.Failed)
			}
			if src.parses != 2 {
				t.Fatalf("Run 4 parses = %d, want 2", src.parses)
			}
			db, err := index.OpenRead(ctx, filepath.Join(dataDir, index.FileName))
			if err != nil {
				t.Fatal(err)
			}
			res, err := search.Find(ctx, db, dataDir, findWord, (search.Filter{AllRooms: true}).WithSources([]config.Source{{Name: "claude"}}), 10, leaveout.Markers(nil))
			_ = db.Close()
			if err != nil {
				t.Fatalf("search.Find: %v", err)
			}
			if res.Total < 1 || len(res.Hits) < 1 {
				t.Fatalf("search.Find(%q) = total %d hits %d, want >= 1", findWord, res.Total, len(res.Hits))
			}
			st, err = raw.LoadState(ctx, dataDir, s1ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(st.Seen) != 0 {
				t.Fatalf("Run 4 Seen = %v, want empty", st.Seen)
			}
			if !slices.ContainsFunc(st.Files, func(fp raw.FileProgress) bool {
				return fp.Rel == subRel && fp.SourceOffset == int64(len(fullSub))
			}) {
				t.Fatalf("Run 4 st.Files missing finished %s at size %d: %+v", subRel, len(fullSub), st.Files)
			}

			// Run 5: parses nothing.
			rep5, err := Run(ctx, held, cfg, []source.Source{src}, now)
			if err != nil || len(rep5.Failed) != 0 || len(rep5.Done) != 0 {
				t.Fatalf("Run 5: err=%v rep=%+v, want nothing done", err, rep5)
			}
			if src.parses != 2 {
				t.Fatalf("Run 5 parses = %d, want 2", src.parses)
			}
		})
	}
}

func TestHalfLineStoppedAfterCopy(t *testing.T) {
	testkit.Env(t)
	fastPBKDF2(t)
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	projRoot := filepath.Join(root, "projects")
	workDir := filepath.Join(root, "work")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}

	baseTime := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	const (
		sid    = "s1"
		subRel = "-proj/s1/subagents/agent-a.jsonl"
	)
	s1ID := core.SessionID{Source: "claude", Native: sid}
	mainPath := filepath.Join(projRoot, "-proj", sid+".jsonl")
	subPath := filepath.Join(projRoot, filepath.FromSlash(subRel))
	writeFileAt(t, mainPath, claudeTestLine(sid, "2026-05-01T12:00:00Z", workDir, "user", "main session text"), baseTime)

	subLine1 := claudeTestLine(sid, "2026-05-01T12:00:01Z", workDir, "assistant", "subagent complete line")
	subLine2 := claudeTestLine(sid, "2026-05-01T12:00:02Z", workDir, "assistant", "subagent cut off line")
	initialSub := subLine1 + subLine2[:len(subLine2)/2]
	writeFileAt(t, subPath, initialSub, baseTime)

	src := &countingSource{Source: claude.New("claude", projRoot, false)}
	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
	held := takeLock(t, dataDir)

	stopErr := errors.New("stopped after copy")
	r := &run{held: held, cfg: cfg, sources: []source.Source{src}, after: func(stage string) error {
		if stage == "copy" {
			return stopErr
		}
		return nil
	}}
	if _, err := r.all(ctx, baseTime); !errors.Is(err, stopErr) {
		t.Fatalf("r.all err = %v, want %v", err, stopErr)
	}
	if src.parses != 0 {
		t.Fatalf("parses after stop = %d, want 0", src.parses)
	}
	if ids := recentIDs(t, dataDir); len(ids) != 0 {
		t.Fatalf("Recent after stop = %v, want empty", ids)
	}
	st, err := raw.LoadState(ctx, dataDir, s1ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Seen[subRel]; got != int64(len(initialSub)) {
		t.Fatalf("Seen[%q] after stop = %d, want %d", subRel, got, len(initialSub))
	}

	// Next run still indexes the session even though Seen was already saved.
	rep2, err := Run(ctx, held, cfg, []source.Source{src}, baseTime)
	if err != nil || len(rep2.Failed) != 0 {
		t.Fatalf("Run 2: err=%v failed=%v", err, rep2.Failed)
	}
	if src.parses != 1 {
		t.Fatalf("Run 2 parses = %d, want 1", src.parses)
	}
	ids := recentIDs(t, dataDir)
	if !slices.Contains(ids, "claude:s1") || !slices.Contains(ids, "claude:s1.agent-a") {
		t.Fatalf("Run 2 Recent = %v, want claude:s1 and claude:s1.agent-a", ids)
	}

	// Follow-up run parses nothing.
	rep3, err := Run(ctx, held, cfg, []source.Source{src}, baseTime)
	if err != nil || len(rep3.Failed) != 0 || len(rep3.Done) != 0 {
		t.Fatalf("Run 3: err=%v rep=%+v, want nothing done", err, rep3)
	}
	if src.parses != 1 {
		t.Fatalf("Run 3 parses = %d, want 1", src.parses)
	}
}

func TestHalfLineLegacyStateWithoutSeen(t *testing.T) {
	testkit.Env(t)
	fastPBKDF2(t)
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	projRoot := filepath.Join(root, "projects")
	workDir := filepath.Join(root, "work")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}

	baseTime := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	quietNow := baseTime.Add(10 * 24 * time.Hour)
	const (
		sid    = "s1"
		subRel = "-proj/s1/subagents/agent-a.jsonl"
	)
	s1ID := core.SessionID{Source: "claude", Native: sid}
	mainPath := filepath.Join(projRoot, "-proj", sid+".jsonl")
	subPath := filepath.Join(projRoot, filepath.FromSlash(subRel))
	writeFileAt(t, mainPath, claudeTestLine(sid, "2026-05-01T12:00:00Z", workDir, "user", "main session text"), baseTime)

	subLine1 := claudeTestLine(sid, "2026-05-01T12:00:01Z", workDir, "assistant", "subagent complete line")
	subLine2 := claudeTestLine(sid, "2026-05-01T12:00:02Z", workDir, "assistant", "subagent cut off legacy")
	initialSub := subLine1 + subLine2[:len(subLine2)/2]
	writeFileAt(t, subPath, initialSub, baseTime)

	src := &countingSource{Source: claude.New("claude", projRoot, false)}
	cfg := config.Config{DataDir: dataDir, PackAfterDays: 7}
	held := takeLock(t, dataDir)

	// Run 1 copies, indexes, and packs the session.
	rep1, err := Run(ctx, held, cfg, []source.Source{src}, quietNow)
	if err != nil || len(rep1.Failed) != 0 {
		t.Fatalf("Run 1: err=%v failed=%v", err, rep1.Failed)
	}
	if src.parses != 1 {
		t.Fatalf("Run 1 parses = %d, want 1", src.parses)
	}
	st, err := raw.LoadState(ctx, dataDir, s1ID)
	if err != nil {
		t.Fatal(err)
	}
	assertPackedFiles(t, dataDir, s1ID, st)

	// Rewrite state without "seen" to simulate a state file written before this change.
	st.Seen = nil
	if err := raw.SaveState(ctx, held, dataDir, st); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(dataDir, "state"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("ReadDir state: entries=%v err=%v", entries, err)
	}
	stBytes, err := os.ReadFile(filepath.Join(dataDir, "state", entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(stBytes, []byte(`"seen"`)) {
		t.Fatalf("legacy state file still contains seen: %s", stBytes)
	}
	loaded, err := raw.LoadState(ctx, dataDir, s1ID)
	if err != nil || loaded.Seen != nil {
		t.Fatalf("LoadState legacy = %+v (err=%v), want Seen=nil", loaded.Seen, err)
	}

	// Run 2 loads the legacy state, parses once more, saves Seen, and stays packed.
	src.parses = 0
	rep2, err := Run(ctx, held, cfg, []source.Source{src}, quietNow)
	if err != nil || len(rep2.Failed) != 0 {
		t.Fatalf("Run 2: err=%v failed=%v", err, rep2.Failed)
	}
	if src.parses != 1 {
		t.Fatalf("Run 2 parses = %d, want 1", src.parses)
	}
	st, err = raw.LoadState(ctx, dataDir, s1ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Seen[subRel]; got != int64(len(initialSub)) {
		t.Fatalf("Run 2 Seen[%q] = %d, want %d", subRel, got, len(initialSub))
	}
	assertPackedFiles(t, dataDir, s1ID, st)

	// Run 3 parses nothing.
	rep3, err := Run(ctx, held, cfg, []source.Source{src}, quietNow)
	if err != nil || len(rep3.Failed) != 0 || len(rep3.Done) != 0 {
		t.Fatalf("Run 3: err=%v rep=%+v, want nothing done", err, rep3)
	}
	if src.parses != 1 {
		t.Fatalf("Run 3 parses = %d, want 1", src.parses)
	}
}
