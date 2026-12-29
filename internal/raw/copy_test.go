package raw

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"xs/internal/core"
	"xs/internal/source"
	"xs/internal/source/fake"
	"xs/internal/testkit"
)

func readRawFile(t *testing.T, dataDir, srcName, rel string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dataDir, "raw", srcName, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read raw %s: %v", rel, err)
	}
	return b
}

func TestCopyGrowUnchangedAndSeeker(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	dataDir := t.TempDir()
	held := takeTestLock(t, dataDir)
	src := fake.New("alpha", false)
	t1 := time.Date(2026, 2, 1, 9, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)

	part1 := "{\"n\":1}\n{\"n\":2}\n"
	src.AddRaw("s1", t1, map[string][]byte{"p/s1.jsonl": []byte(part1), "p/gone.jsonl": []byte("{\"g\":1}\n")})
	items, _ := src.List(ctx)
	changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub)
	if err != nil || !changed {
		t.Fatalf("Copy 1 = %v, %v; want true, nil", changed, err)
	}
	if got := string(readRawFile(t, dataDir, "alpha", "p/s1.jsonl")); got != part1 {
		t.Fatalf("raw 1 = %q, want %q", got, part1)
	}

	// Grow s1.jsonl and drop gone.jsonl from the source item; gone copy must remain.
	part2 := part1 + "{\"n\":3}\n"
	src.AddRaw("s1", t2, map[string][]byte{"p/s1.jsonl": []byte(part2)})
	items, _ = src.List(ctx)
	changed, err = Copy(ctx, held, dataDir, src, items[0], identityScrub)
	if err != nil || !changed {
		t.Fatalf("Copy 2 = %v, %v; want true, nil", changed, err)
	}
	if got := string(readRawFile(t, dataDir, "alpha", "p/s1.jsonl")); got != part2 {
		t.Fatalf("raw 2 = %q, want %q", got, part2)
	}
	if got := string(readRawFile(t, dataDir, "alpha", "p/gone.jsonl")); got != "{\"g\":1}\n" {
		t.Fatalf("gone copy = %q, want preserved", got)
	}
	st, err := LoadState(ctx, dataDir, items[0].ID)
	if err != nil || findFile(st, "p/gone.jsonl") < 0 {
		t.Fatalf("gone file missing from state: %+v, %v", st, err)
	}

	// Third run with nothing new returns changed=false and writes nothing.
	rawPath := filepath.Join(dataDir, "raw", "alpha", "p", "s1.jsonl")
	stPath := filepath.Join(dataDir, "state", stateFileName(items[0].ID))
	rawBefore, _ := os.Stat(rawPath)
	stBefore, _ := os.Stat(stPath)
	stBytesBefore, _ := os.ReadFile(stPath)
	changed, err = Copy(ctx, held, dataDir, src, items[0], identityScrub)
	if err != nil || changed {
		t.Fatalf("Copy 3 = %v, %v; want false, nil", changed, err)
	}
	rawAfter, _ := os.Stat(rawPath)
	stAfter, _ := os.Stat(stPath)
	stBytesAfter, _ := os.ReadFile(stPath)
	if !rawAfter.ModTime().Equal(rawBefore.ModTime()) || !stAfter.ModTime().Equal(stBefore.ModTime()) || !bytes.Equal(stBytesBefore, stBytesAfter) {
		t.Errorf("third unchanged run modified files or state")
	}

	// Seeker source path.
	seekSrc := &seekerSource{name: "alpha", data: map[string][]byte{"p/s1.jsonl": []byte(part2 + "{\"n\":4}\n")}}
	it := source.Item{ID: core.SessionID{Source: "alpha", Native: "s1"}, Files: []source.File{{Rel: "p/s1.jsonl", Size: int64(len(seekSrc.data["p/s1.jsonl"]))}}, Modified: t2}
	changed, err = Copy(ctx, held, dataDir, seekSrc, it, identityScrub)
	if err != nil || !changed {
		t.Fatalf("Copy seeker = %v, %v; want true, nil", changed, err)
	}
	if !bytes.Equal(readRawFile(t, dataDir, "alpha", "p/s1.jsonl"), seekSrc.data["p/s1.jsonl"]) {
		t.Errorf("seeker copy mismatch")
	}
}

type seekerSource struct {
	name string
	data map[string][]byte
}

func (s *seekerSource) Name() string                                { return s.name }
func (s *seekerSource) List(context.Context) ([]source.Item, error) { return nil, nil }
func (s *seekerSource) Open(_ context.Context, _ source.Item, f source.File) (io.ReadCloser, error) {
	return struct {
		*bytes.Reader
		io.Closer
	}{bytes.NewReader(s.data[f.Rel]), io.NopCloser(nil)}, nil
}
func (s *seekerSource) Cwds(context.Context, source.Item, source.Opener) ([]string, source.Placement, error) {
	return nil, source.Unplaced, nil
}
func (s *seekerSource) Parse(context.Context, source.Item, source.Opener) ([]core.Session, error) {
	return nil, nil
}

func TestCopyCutOffLineAndExtraTailRepair(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	dataDir := t.TempDir()
	held := takeTestLock(t, dataDir)
	src := fake.New("alpha", false)
	ts := time.Date(2026, 2, 2, 9, 0, 0, 0, time.UTC)

	line1 := "{\"n\":1}\n"
	half := "{\"n\":2,"
	src.AddRaw("s1", ts, map[string][]byte{"s1.jsonl": []byte(line1 + half)})
	items, _ := src.List(ctx)
	if _, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil {
		t.Fatalf("Copy half: %v", err)
	}
	if got := string(readRawFile(t, dataDir, "alpha", "s1.jsonl")); got != line1 {
		t.Fatalf("after cut-off copy = %q, want %q", got, line1)
	}

	// Simulate killed run that appended garbage past CopyLength without saving state.
	rawPath := filepath.Join(dataDir, "raw", "alpha", "s1.jsonl")
	f, err := os.OpenFile(rawPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open raw: %v", err)
	}
	_, _ = f.Write([]byte("GARBAGE\n"))
	_ = f.Close()

	// Once the source completes the line, the next Copy truncates the garbage and picks it up once.
	full := line1 + half + "\"ok\":true}\n"
	src.AddRaw("s1", ts.Add(time.Minute), map[string][]byte{"s1.jsonl": []byte(full)})
	items, _ = src.List(ctx)
	changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub)
	if err != nil || !changed {
		t.Fatalf("Copy complete = %v, %v; want true, nil", changed, err)
	}
	if got := string(readRawFile(t, dataDir, "alpha", "s1.jsonl")); got != full {
		t.Fatalf("final = %q, want %q", got, full)
	}
}

func TestCopyScrubShorterLongerAndFailure(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	dataDir := t.TempDir()
	held := takeTestLock(t, dataDir)
	src := fake.New("alpha", false)
	ts := time.Date(2026, 2, 3, 9, 0, 0, 0, time.UTC)

	// Shorter scrub.
	shorter := func(b []byte) ([]byte, error) { return bytes.ReplaceAll(b, []byte("SECRET_KEY"), []byte("X")), nil }
	// Longer scrub.
	longer := func(b []byte) ([]byte, error) {
		return bytes.ReplaceAll(b, []byte("TOK"), []byte("REDACTED_VALUE")), nil
	}
	boom := errors.New("scrub boom")
	fail := func([]byte) ([]byte, error) { return nil, boom }

	src.AddRaw("s1", ts, map[string][]byte{"a.jsonl": []byte("k=SECRET_KEY\n")})
	items, _ := src.List(ctx)
	if _, err := Copy(ctx, held, dataDir, src, items[0], nil); err == nil {
		t.Error("Copy accepted nil scrub")
	}
	if _, err := Copy(ctx, nil, dataDir, src, items[0], shorter); err == nil {
		t.Error("Copy accepted nil lock")
	}
	if _, err := Copy(ctx, held, dataDir, src, items[0], shorter); err != nil {
		t.Fatalf("Copy shorter: %v", err)
	}
	if got := string(readRawFile(t, dataDir, "alpha", "a.jsonl")); got != "k=X\n" {
		t.Fatalf("shorter = %q, want %q", got, "k=X\n")
	}

	src.AddRaw("s1", ts.Add(time.Minute), map[string][]byte{"a.jsonl": []byte("k=SECRET_KEY\nt=TOK\n")})
	items, _ = src.List(ctx)
	if _, err := Copy(ctx, held, dataDir, src, items[0], longer); err != nil {
		t.Fatalf("Copy longer: %v", err)
	}
	want := "k=X\nt=REDACTED_VALUE\n"
	if got := string(readRawFile(t, dataDir, "alpha", "a.jsonl")); got != want {
		t.Fatalf("longer = %q, want %q", got, want)
	}

	// Snapshot raw and state bytes; failing scrub on growth must leave both untouched.
	rawPath := filepath.Join(dataDir, "raw", "alpha", "a.jsonl")
	stPath := filepath.Join(dataDir, "state", stateFileName(items[0].ID))
	rawBefore, _ := os.ReadFile(rawPath)
	stBefore, _ := os.ReadFile(stPath)

	src.AddRaw("s1", ts.Add(2*time.Minute), map[string][]byte{"a.jsonl": []byte("k=SECRET_KEY\nt=TOK\nmore\n")})
	items, _ = src.List(ctx)
	changed, err := Copy(ctx, held, dataDir, src, items[0], fail)
	if !errors.Is(err, boom) || changed {
		t.Fatalf("Copy fail growth = %v, %v; want false, boom", changed, err)
	}
	rawAfter, _ := os.ReadFile(rawPath)
	stAfter, _ := os.ReadFile(stPath)
	if !bytes.Equal(rawBefore, rawAfter) || !bytes.Equal(stBefore, stAfter) {
		t.Fatalf("failed scrub mutated copy or state on growth")
	}

	// Side file scrub failure must leave existing side copy and state byte-for-byte untouched.
	src.AddRaw("s2", ts, map[string][]byte{"note.txt": []byte("side-v1")})
	items, _ = src.List(ctx)
	var s2 source.Item
	for _, it := range items {
		if it.ID.Native == "s2" {
			s2 = it
		}
	}
	if _, err := Copy(ctx, held, dataDir, src, s2, identityScrub); err != nil {
		t.Fatalf("Copy side initial: %v", err)
	}
	sidePath := filepath.Join(dataDir, "raw", "alpha", "note.txt")
	sideStPath := filepath.Join(dataDir, "state", stateFileName(s2.ID))
	sideBefore, _ := os.ReadFile(sidePath)
	sideStBefore, _ := os.ReadFile(sideStPath)

	src.AddRaw("s2", ts.Add(time.Minute), map[string][]byte{"note.txt": []byte("side-v2-changed")})
	items, _ = src.List(ctx)
	for _, it := range items {
		if it.ID.Native == "s2" {
			s2 = it
		}
	}
	changed, err = Copy(ctx, held, dataDir, src, s2, fail)
	if !errors.Is(err, boom) || changed {
		t.Fatalf("Copy side fail = %v, %v; want false, boom", changed, err)
	}
	sideAfter, _ := os.ReadFile(sidePath)
	sideStAfter, _ := os.ReadFile(sideStPath)
	if !bytes.Equal(sideBefore, sideAfter) || !bytes.Equal(sideStBefore, sideStAfter) {
		t.Fatalf("failed scrub mutated side copy or state")
	}
}

func TestCopyRewriteShorterAndChangedHead(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	dataDir := t.TempDir()
	held := takeTestLock(t, dataDir)
	src := fake.New("alpha", false)
	ts := time.Date(2026, 2, 4, 9, 0, 0, 0, time.UTC)

	v1 := "{\"v\":1}\n{\"pad\":\"long-line-to-exceed-v2\"}\n"
	v2 := "{\"v\":1}\n" // shorter than v1, same head prefix
	v3 := "{\"v\":3}\n" // changed beginning
	src.AddRaw("s1", ts, map[string][]byte{"a.jsonl": []byte(v1)})
	items, _ := src.List(ctx)
	if _, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil {
		t.Fatalf("Copy v1: %v", err)
	}

	src.AddRaw("s1", ts.Add(time.Minute), map[string][]byte{"a.jsonl": []byte(v2)})
	items, _ = src.List(ctx)
	if changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil || !changed {
		t.Fatalf("Copy v2 = %v, %v", changed, err)
	}
	if got := string(readRawFile(t, dataDir, "alpha", "a.jsonl.prev-1")); got != v1 {
		t.Errorf("prev-1 = %q, want %q", got, v1)
	}
	if got := string(readRawFile(t, dataDir, "alpha", "a.jsonl")); got != v2 {
		t.Errorf("a.jsonl after v2 = %q, want %q", got, v2)
	}

	src.AddRaw("s1", ts.Add(2*time.Minute), map[string][]byte{"a.jsonl": []byte(v3)})
	items, _ = src.List(ctx)
	if changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil || !changed {
		t.Fatalf("Copy v3 = %v, %v", changed, err)
	}
	if got := string(readRawFile(t, dataDir, "alpha", "a.jsonl.prev-2")); got != v2 {
		t.Errorf("prev-2 = %q, want %q", got, v2)
	}
	if got := string(readRawFile(t, dataDir, "alpha", "a.jsonl")); got != v3 {
		t.Errorf("a.jsonl after v3 = %q, want %q", got, v3)
	}
}

func TestCopyStopAfterEveryStep(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	ts := time.Date(2026, 2, 5, 9, 0, 0, 0, time.UTC)
	stopErr := errors.New("stop")

	assertAllRawInState := func(t *testing.T, dataDir string, id core.SessionID) {
		t.Helper()
		st, err := LoadState(ctx, dataDir, id)
		if err != nil {
			t.Fatalf("LoadState: %v", err)
		}
		named := map[string]bool{}
		for _, fp := range st.Files {
			named[fp.Rel] = true
		}
		rawRoot := filepath.Join(dataDir, "raw", id.Source)
		if _, err := os.Stat(rawRoot); errors.Is(err, os.ErrNotExist) {
			return
		}
		if err := filepath.WalkDir(rawRoot, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, err := filepath.Rel(rawRoot, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if !named[rel] {
				t.Errorf("raw file %q is not named in state %+v", rel, st.Files)
			}
			return nil
		}); err != nil {
			t.Fatalf("walk raw: %v", err)
		}
	}

	// New file stopped at each step.
	for _, stopAt := range []string{"reserve", "write", "commit"} {
		t.Run("new_"+stopAt, func(t *testing.T) {
			dataDir := t.TempDir()
			held := takeTestLock(t, dataDir)
			src := fake.New("alpha", false)
			want := "{\"line\":1}\n{\"line\":2}\n"
			src.AddRaw("s1", ts, map[string][]byte{"a.jsonl": []byte(want)})
			items, _ := src.List(ctx)

			_, err := copyItem(ctx, held, dataDir, src, items[0], identityScrub, func(step string) error {
				if step == stopAt {
					return stopErr
				}
				return nil
			})
			if !errors.Is(err, stopErr) {
				t.Fatalf("copyItem stop=%s err = %v, want stop", stopAt, err)
			}
			assertAllRawInState(t, dataDir, items[0].ID)

			if _, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil {
				t.Fatalf("resume Copy: %v", err)
			}
			if got := string(readRawFile(t, dataDir, "alpha", "a.jsonl")); got != want {
				t.Fatalf("resumed = %q, want %q", got, want)
			}
		})
	}

	// Rewritten file stopped at each step.
	for _, stopAt := range []string{"rewrite-state", "rewrite-rename", "write", "commit"} {
		t.Run("rewrite_"+stopAt, func(t *testing.T) {
			dataDir := t.TempDir()
			held := takeTestLock(t, dataDir)
			src := fake.New("alpha", false)
			oldText := "{\"v\":1}\n{\"old\":true}\n"
			newText := "{\"v\":2}\n"
			src.AddRaw("s1", ts, map[string][]byte{"a.jsonl": []byte(oldText)})
			items, _ := src.List(ctx)
			if _, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil {
				t.Fatalf("initial Copy: %v", err)
			}

			src.AddRaw("s1", ts.Add(time.Minute), map[string][]byte{"a.jsonl": []byte(newText)})
			items, _ = src.List(ctx)
			_, err := copyItem(ctx, held, dataDir, src, items[0], identityScrub, func(step string) error {
				if step == stopAt {
					return stopErr
				}
				return nil
			})
			if !errors.Is(err, stopErr) {
				t.Fatalf("copyItem rewrite stop=%s err = %v, want stop", stopAt, err)
			}
			assertAllRawInState(t, dataDir, items[0].ID)

			if _, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil {
				t.Fatalf("resume Copy: %v", err)
			}
			if got := string(readRawFile(t, dataDir, "alpha", "a.jsonl.prev-1")); got != oldText {
				t.Errorf("prev-1 = %q, want %q", got, oldText)
			}
			if got := string(readRawFile(t, dataDir, "alpha", "a.jsonl")); got != newText {
				t.Errorf("new = %q, want %q", got, newText)
			}
			if _, err := os.Lstat(filepath.Join(dataDir, "raw", "alpha", "a.jsonl.prev-2")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("unexpected second prev-2 file: err=%v", err)
			}
		})
	}
}

func TestCopySideFileAndPackedAndModesAndRefusals(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	ts := time.Date(2026, 2, 6, 9, 0, 0, 0, time.UTC)

	// Side file without trailing newline copied whole and re-copied on change.
	dataDir := t.TempDir()
	held := takeTestLock(t, dataDir)
	src := fake.New("alpha", false)
	side1 := "no-newline-data"
	src.AddRaw("s1", ts, map[string][]byte{"note.txt": []byte(side1)})
	items, _ := src.List(ctx)
	if changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil || !changed {
		t.Fatalf("side Copy 1 = %v, %v", changed, err)
	}
	if got := string(readRawFile(t, dataDir, "alpha", "note.txt")); got != side1 {
		t.Fatalf("side 1 = %q, want %q", got, side1)
	}
	if changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil || changed {
		t.Fatalf("side Copy unchanged = %v, %v; want false, nil", changed, err)
	}
	side2 := "NO-NEWLINE-DATA" // same size, different beginning
	src.AddRaw("s1", ts.Add(time.Minute), map[string][]byte{"note.txt": []byte(side2)})
	items, _ = src.List(ctx)
	if changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil || !changed {
		t.Fatalf("side Copy 2 = %v, %v", changed, err)
	}
	if got := string(readRawFile(t, dataDir, "alpha", "note.txt")); got != side2 {
		t.Fatalf("side 2 = %q, want %q", got, side2)
	}
	side3 := side2 + "-longer" // different size, same beginning
	src.AddRaw("s1", ts.Add(90*time.Second), map[string][]byte{"note.txt": []byte(side3)})
	items, _ = src.List(ctx)
	if changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil || !changed {
		t.Fatalf("side Copy 3 = %v, %v", changed, err)
	}
	if got := string(readRawFile(t, dataDir, "alpha", "note.txt")); got != side3 {
		t.Fatalf("side 3 = %q, want %q", got, side3)
	}

	// Packed session: unchanged leaves packed; new data unpacks and copies.
	if err := Pack(ctx, held, dataDir, items[0].ID); err != nil {
		t.Fatalf("Pack: %v", err)
	}
	if changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil || changed {
		t.Fatalf("packed unchanged = %v, %v; want false, nil", changed, err)
	}
	if st, err := LoadState(ctx, dataDir, items[0].ID); err != nil || !st.Packed {
		t.Fatalf("packed unchanged state: packed=%v, err=%v", st.Packed, err)
	}
	src.AddRaw("s1", ts.Add(2*time.Minute), map[string][]byte{"note.txt": []byte("changed-packed")})
	items, _ = src.List(ctx)
	if changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil || !changed {
		t.Fatalf("packed changed = %v, %v; want true, nil", changed, err)
	}
	if st, err := LoadState(ctx, dataDir, items[0].ID); err != nil || st.Packed {
		t.Fatalf("packed changed state: packed=%v, err=%v", st.Packed, err)
	}
	if got := string(readRawFile(t, dataDir, "alpha", "note.txt")); got != "changed-packed" {
		t.Fatalf("packed changed raw = %q, want %q", got, "changed-packed")
	}
	if _, err := os.Lstat(filepath.Join(dataDir, "raw", "alpha", "note.txt.zst")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("packed changed left .zst file: err=%v", err)
	}

	// Modes under umask 0 and 0077.
	for _, mask := range []int{0o000, 0o077} {
		t.Run("umask", func(t *testing.T) {
			oldMask := syscall.Umask(mask)
			defer syscall.Umask(oldMask)
			dir := filepath.Join(t.TempDir(), "data")
			h := takeTestLock(t, dir)
			s := fake.New("alpha", false)
			s.AddRaw("s1", ts, map[string][]byte{"sub/a.jsonl": []byte("{\"ok\":1}\n")})
			its, _ := s.List(ctx)
			if _, err := Copy(ctx, h, dir, s, its[0], identityScrub); err != nil {
				t.Fatalf("Copy under umask %o: %v", mask, err)
			}
			_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					t.Errorf("walk %s: %v", path, err)
					return nil
				}
				fi, err := d.Info()
				if err != nil {
					t.Errorf("info %s: %v", path, err)
					return nil
				}
				want := os.FileMode(0o600)
				if d.IsDir() {
					want = 0o700
				}
				if fi.Mode().Perm() != want {
					t.Errorf("umask %04o: %s mode = %04o, want %04o", mask, path, fi.Mode().Perm(), want)
				}
				return nil
			})
		})
	}

	// Refusals: traversal, absolute Rel, invalid id, symlink in raw folder.
	badDir := t.TempDir()
	badHeld := takeTestLock(t, badDir)
	for _, badRel := range []string{"../x", "/abs/a.jsonl"} {
		it := source.Item{ID: core.SessionID{Source: "alpha", Native: "s1"}, Files: []source.File{{Rel: badRel}}}
		if _, err := Copy(ctx, badHeld, badDir, src, it, identityScrub); err == nil {
			t.Errorf("Copy accepted bad rel %q", badRel)
		}
	}
	if err := os.MkdirAll(filepath.Join(badDir, "raw", "alpha"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	outside := filepath.Join(t.TempDir(), "outside.jsonl")
	_ = os.WriteFile(outside, []byte("x\n"), 0o600)
	if err := os.Symlink(outside, filepath.Join(badDir, "raw", "alpha", "sym.jsonl")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	symSrc := fake.New("alpha", false)
	symSrc.AddRaw("s1", ts, map[string][]byte{"sym.jsonl": []byte("new\n")})
	symItems, _ := symSrc.List(ctx)
	if _, err := Copy(ctx, badHeld, badDir, symSrc, symItems[0], identityScrub); err == nil {
		t.Error("Copy accepted symlink in raw folder")
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(badDir, "raw", "alpha", "symdir")); err != nil {
		t.Fatalf("symlink dir: %v", err)
	}
	symSrc.AddRaw("s2", ts, map[string][]byte{"symdir/a.jsonl": []byte("new\n")})
	symItems, _ = symSrc.List(ctx)
	for _, it := range symItems {
		if it.ID.Native == "s2" {
			if _, err := Copy(ctx, badHeld, badDir, symSrc, it, identityScrub); err == nil {
				t.Error("Copy accepted symlink parent dir in raw folder")
			}
		}
	}
}

type reopenFailSource struct {
	name      string
	data      []byte
	opens     int
	reopenErr error
}

func (s *reopenFailSource) Name() string                                { return s.name }
func (s *reopenFailSource) List(context.Context) ([]source.Item, error) { return nil, nil }
func (s *reopenFailSource) Open(context.Context, source.Item, source.File) (io.ReadCloser, error) {
	s.opens++
	if s.opens == 2 {
		return nil, s.reopenErr
	}
	return io.NopCloser(bytes.NewReader(s.data)), nil
}
func (s *reopenFailSource) Cwds(context.Context, source.Item, source.Opener) ([]string, source.Placement, error) {
	return nil, source.Unplaced, nil
}
func (s *reopenFailSource) Parse(context.Context, source.Item, source.Opener) ([]core.Session, error) {
	return nil, nil
}

func TestCopyReopenFailureOnNonSeekableRewrite(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	dataDir := t.TempDir()
	held := takeTestLock(t, dataDir)
	ts := time.Date(2026, 2, 7, 9, 0, 0, 0, time.UTC)

	src := fake.New("alpha", false)
	src.AddRaw("s1", ts, map[string][]byte{"a.jsonl": []byte("{\"v\":1}\n")})
	items, _ := src.List(ctx)
	if _, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil {
		t.Fatalf("initial Copy: %v", err)
	}

	reopenErr := errors.New("reopen failed")
	rfSrc := &reopenFailSource{name: "alpha", data: []byte("{\"v\":2}\n"), reopenErr: reopenErr}
	it := source.Item{
		ID:       items[0].ID,
		Files:    []source.File{{Rel: "a.jsonl", Size: int64(len(rfSrc.data))}},
		Modified: ts.Add(time.Minute),
	}
	_, err := Copy(ctx, held, dataDir, rfSrc, it, identityScrub)
	if !errors.Is(err, reopenErr) {
		t.Fatalf("Copy err = %v, want %v", err, reopenErr)
	}
}

func TestCopyBeyondHeadSizeSeekerAndNonSeeker(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	ts := time.Date(2026, 2, 8, 9, 0, 0, 0, time.UTC)

	line := bytes.Repeat([]byte("a"), 95)
	line = append([]byte("{\"d\":\""), line...)
	line = append(line, []byte("\"}\n")...)
	v1 := bytes.Repeat(line, 50) // > 4096 bytes
	v2 := append(append([]byte{}, v1...), bytes.Repeat(line, 10)...)
	if len(v1) <= headSize || len(v2) <= len(v1) {
		t.Fatalf("unexpected fixture sizes: v1=%d v2=%d", len(v1), len(v2))
	}

	for _, seekable := range []bool{false, true} {
		name := "nonseeker"
		if seekable {
			name = "seeker"
		}
		t.Run(name, func(t *testing.T) {
			dataDir := t.TempDir()
			held := takeTestLock(t, dataDir)
			id := core.SessionID{Source: "alpha", Native: "s1"}

			makeSrc := func(b []byte) (source.Source, source.Item) {
				it := source.Item{
					ID:       id,
					Files:    []source.File{{Rel: "big.jsonl", Size: int64(len(b))}},
					Modified: ts,
				}
				if seekable {
					return &seekerSource{name: "alpha", data: map[string][]byte{"big.jsonl": b}}, it
				}
				f := fake.New("alpha", false)
				f.AddRaw("s1", ts, map[string][]byte{"big.jsonl": b})
				items, _ := f.List(ctx)
				return f, items[0]
			}

			s, it := makeSrc(v1)
			if changed, err := Copy(ctx, held, dataDir, s, it, identityScrub); err != nil || !changed {
				t.Fatalf("Copy v1 = %v, %v", changed, err)
			}
			st, err := LoadState(ctx, dataDir, id)
			if err != nil {
				t.Fatalf("LoadState: %v", err)
			}
			if idx := findFile(st, "big.jsonl"); idx < 0 || st.Files[idx].HeadLen != headSize {
				t.Fatalf("expected HeadLen=%d in %+v", headSize, st.Files)
			}
			if got := readRawFile(t, dataDir, "alpha", "big.jsonl"); !bytes.Equal(got, v1) {
				t.Fatalf("v1 copy mismatch: len %d vs %d", len(got), len(v1))
			}

			// Grow beyond 4096 bytes.
			s, it = makeSrc(v2)
			it.Modified = ts.Add(time.Minute)
			if changed, err := Copy(ctx, held, dataDir, s, it, identityScrub); err != nil || !changed {
				t.Fatalf("Copy v2 grow = %v, %v", changed, err)
			}
			if got := readRawFile(t, dataDir, "alpha", "big.jsonl"); !bytes.Equal(got, v2) {
				t.Fatalf("v2 copy mismatch: len %d vs %d", len(got), len(v2))
			}
			if _, err := os.Lstat(filepath.Join(dataDir, "raw", "alpha", "big.jsonl.prev-1")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected prev-1 after growth: %v", err)
			}

			// Cut short to a length still > 4096 bytes with the exact same first 4096 bytes.
			s, it = makeSrc(v1)
			it.Modified = ts.Add(2 * time.Minute)
			if changed, err := Copy(ctx, held, dataDir, s, it, identityScrub); err != nil || !changed {
				t.Fatalf("Copy v1 truncate = %v, %v", changed, err)
			}
			if got := readRawFile(t, dataDir, "alpha", "big.jsonl.prev-1"); !bytes.Equal(got, v2) {
				t.Fatalf("prev-1 mismatch: len %d vs %d", len(got), len(v2))
			}
			if got := readRawFile(t, dataDir, "alpha", "big.jsonl"); !bytes.Equal(got, v1) {
				t.Fatalf("truncated copy mismatch: len %d vs %d", len(got), len(v1))
			}
		})
	}
}

func TestCopyMultiChunkAndLongLineAndRewriteHalfwayFail(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	ts := time.Date(2026, 2, 9, 9, 0, 0, 0, time.UTC)

	t.Run("multi_chunk", func(t *testing.T) {
		dataDir := t.TempDir()
		held := takeTestLock(t, dataDir)
		unit := append(bytes.Repeat([]byte("x"), 1014), []byte("SECRET_00\n")...)
		raw := bytes.Repeat(unit, 18*1024) // ~18 MB
		want := bytes.ReplaceAll(raw, []byte("SECRET_00"), []byte("CLEAN"))

		src := fake.New("alpha", false)
		src.AddRaw("s1", ts, map[string][]byte{"multi.jsonl": raw})
		items, _ := src.List(ctx)

		calls := 0
		scrub := func(b []byte) ([]byte, error) {
			calls++
			if len(b) == 0 || b[len(b)-1] != '\n' {
				return nil, errors.New("scrub input did not end with newline")
			}
			return bytes.ReplaceAll(b, []byte("SECRET_00"), []byte("CLEAN")), nil
		}
		if changed, err := Copy(ctx, held, dataDir, src, items[0], scrub); err != nil || !changed {
			t.Fatalf("Copy multi = %v, %v", changed, err)
		}
		if calls < 2 {
			t.Fatalf("scrub calls = %d, want >= 2", calls)
		}
		if got := readRawFile(t, dataDir, "alpha", "multi.jsonl"); !bytes.Equal(got, want) {
			t.Fatalf("multi copy mismatch: len %d vs %d", len(got), len(want))
		}
	})

	t.Run("single_line_over_8mb", func(t *testing.T) {
		dataDir := t.TempDir()
		held := takeTestLock(t, dataDir)
		longLine := append(bytes.Repeat([]byte("L"), chunkSize+1024), '\n')
		tailLine := []byte("{\"end\":true}\n")
		raw := append(longLine, tailLine...)

		src := fake.New("alpha", false)
		src.AddRaw("s1", ts, map[string][]byte{"long.jsonl": raw})
		items, _ := src.List(ctx)
		if changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil || !changed {
			t.Fatalf("Copy long line = %v, %v", changed, err)
		}
		if got := readRawFile(t, dataDir, "alpha", "long.jsonl"); !bytes.Equal(got, raw) {
			t.Fatalf("long line copy mismatch: len %d vs %d", len(got), len(raw))
		}
	})

	t.Run("rewrite_over_8mb_fail_second_piece", func(t *testing.T) {
		dataDir := t.TempDir()
		held := takeTestLock(t, dataDir)
		oldText := []byte("{\"v\":1}\n")
		unit := append(bytes.Repeat([]byte("r"), 1023), '\n')
		newText := bytes.Repeat(unit, 10*1024) // ~10 MB, 2+ pieces

		src := fake.New("alpha", false)
		src.AddRaw("s1", ts, map[string][]byte{"a.jsonl": oldText})
		items, _ := src.List(ctx)
		if _, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil {
			t.Fatalf("initial Copy: %v", err)
		}

		src.AddRaw("s1", ts.Add(time.Minute), map[string][]byte{"a.jsonl": newText})
		items, _ = src.List(ctx)
		boom := errors.New("second piece boom")
		calls := 0
		failSecond := func(b []byte) ([]byte, error) {
			calls++
			if calls == 2 {
				return nil, boom
			}
			return identityScrub(b)
		}
		if _, err := Copy(ctx, held, dataDir, src, items[0], failSecond); !errors.Is(err, boom) {
			t.Fatalf("Copy fail second piece err = %v, want %v", err, boom)
		}
		if got := readRawFile(t, dataDir, "alpha", "a.jsonl.prev-1"); !bytes.Equal(got, oldText) {
			t.Fatalf("prev-1 after halfway fail = %q, want %q", got, oldText)
		}
		st, err := LoadState(ctx, dataDir, items[0].ID)
		if err != nil {
			t.Fatalf("LoadState: %v", err)
		}
		prevIdx := findFile(st, "a.jsonl.prev-1")
		curIdx := findFile(st, "a.jsonl")
		if prevIdx < 0 || st.Files[prevIdx].SourceOffset != int64(len(oldText)) || st.Files[prevIdx].CopyLength != int64(len(oldText)) {
			t.Fatalf("bad prev-1 state: %+v", st.Files)
		}
		if curIdx < 0 || st.Files[curIdx].SourceOffset != 0 || st.Files[curIdx].CopyLength != 0 {
			t.Fatalf("bad current state after halfway fail: %+v", st.Files)
		}

		// Retry succeeds, completes new text, keeps old text in prev-1, and creates no prev-2.
		if changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil || !changed {
			t.Fatalf("retry Copy = %v, %v; want true, nil", changed, err)
		}
		if got := readRawFile(t, dataDir, "alpha", "a.jsonl.prev-1"); !bytes.Equal(got, oldText) {
			t.Fatalf("prev-1 after retry = %q, want %q", got, oldText)
		}
		if got := readRawFile(t, dataDir, "alpha", "a.jsonl"); !bytes.Equal(got, newText) {
			t.Fatalf("new copy mismatch after retry: len %d vs %d", len(got), len(newText))
		}
		if _, err := os.Lstat(filepath.Join(dataDir, "raw", "alpha", "a.jsonl.prev-2")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected prev-2 after retry: %v", err)
		}
	})
}

func TestCopyPackedJSONLAndPendingRewriteSymlinks(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	ts := time.Date(2026, 2, 10, 9, 0, 0, 0, time.UTC)

	t.Run("packed_jsonl", func(t *testing.T) {
		dataDir := t.TempDir()
		held := takeTestLock(t, dataDir)
		src := fake.New("alpha", false)
		v1 := "{\"n\":1}\n"
		src.AddRaw("s1", ts, map[string][]byte{"a.jsonl": []byte(v1)})
		items, _ := src.List(ctx)
		if _, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil {
			t.Fatalf("initial Copy: %v", err)
		}
		if err := Pack(ctx, held, dataDir, items[0].ID); err != nil {
			t.Fatalf("Pack: %v", err)
		}
		if changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil || changed {
			t.Fatalf("packed unchanged = %v, %v; want false, nil", changed, err)
		}
		if st, err := LoadState(ctx, dataDir, items[0].ID); err != nil || !st.Packed {
			t.Fatalf("packed unchanged state: packed=%v, err=%v", st.Packed, err)
		}
		want := v1 + "{\"n\":2}\n"
		src.AddRaw("s1", ts.Add(time.Minute), map[string][]byte{"a.jsonl": []byte(want)})
		items, _ = src.List(ctx)
		if changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil || !changed {
			t.Fatalf("packed grown = %v, %v; want true, nil", changed, err)
		}
		if st, err := LoadState(ctx, dataDir, items[0].ID); err != nil || st.Packed {
			t.Fatalf("packed grown state: packed=%v, err=%v", st.Packed, err)
		}
		if got := string(readRawFile(t, dataDir, "alpha", "a.jsonl")); got != want {
			t.Fatalf("packed grown raw = %q, want %q", got, want)
		}
		if _, err := os.Lstat(filepath.Join(dataDir, "raw", "alpha", "a.jsonl.zst")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("packed grown left .zst file: err=%v", err)
		}
	})

	t.Run("pending_rewrite_symlink_dir", func(t *testing.T) {
		dataDir := t.TempDir()
		held := takeTestLock(t, dataDir)
		id := core.SessionID{Source: "alpha", Native: "s1"}
		st := State{
			ID: id,
			Files: []FileProgress{
				{Rel: "sub/a.jsonl.prev-1", SourceOffset: 8, CopyLength: 8},
				{Rel: "sub/a.jsonl"},
			},
			Updated: ts,
		}
		if err := SaveState(ctx, held, dataDir, st); err != nil {
			t.Fatalf("SaveState: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(dataDir, "raw", "alpha"), 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		outside := t.TempDir()
		_ = os.WriteFile(filepath.Join(outside, "a.jsonl"), []byte("outside\n"), 0o600)
		if err := os.Symlink(outside, filepath.Join(dataDir, "raw", "alpha", "sub")); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		src := fake.New("alpha", false)
		src.AddRaw("s1", ts, map[string][]byte{"sub/a.jsonl": []byte("{\"n\":1}\n")})
		items, _ := src.List(ctx)
		if _, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err == nil {
			t.Fatal("Copy accepted symlink directory during pending rewrite recovery")
		}
	})

	t.Run("pending_rewrite_symlink_file", func(t *testing.T) {
		dataDir := t.TempDir()
		held := takeTestLock(t, dataDir)
		id := core.SessionID{Source: "alpha", Native: "s1"}
		st := State{
			ID: id,
			Files: []FileProgress{
				{Rel: "a.jsonl.prev-1", SourceOffset: 8, CopyLength: 8},
				{Rel: "a.jsonl"},
			},
			Updated: ts,
		}
		if err := SaveState(ctx, held, dataDir, st); err != nil {
			t.Fatalf("SaveState: %v", err)
		}
		rawDir := filepath.Join(dataDir, "raw", "alpha")
		if err := os.MkdirAll(rawDir, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		outside := filepath.Join(t.TempDir(), "outside.jsonl")
		_ = os.WriteFile(outside, []byte("outside\n"), 0o600)
		if err := os.Symlink(outside, filepath.Join(rawDir, "a.jsonl")); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		src := fake.New("alpha", false)
		src.AddRaw("s1", ts, map[string][]byte{"a.jsonl": []byte("{\"n\":1}\n")})
		items, _ := src.List(ctx)
		if _, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err == nil {
			t.Fatal("Copy accepted symlink base file during pending rewrite recovery")
		}
	})
}

type failFileSource struct {
	*fake.Source
	failRel string
	err     error
}

func (s *failFileSource) Open(ctx context.Context, it source.Item, f source.File) (io.ReadCloser, error) {
	if f.Rel == s.failRel {
		return nil, s.err
	}
	return s.Source.Open(ctx, it, f)
}

func TestCopyNewDateSameBytes(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	t1 := time.Date(2026, 2, 11, 9, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)

	t.Run("jsonl_and_side", func(t *testing.T) {
		dataDir := t.TempDir()
		held := takeTestLock(t, dataDir)
		src := fake.New("alpha", false)
		jsonlData := []byte("{\"n\":1}\n{\"n\":2}\n")
		sideData := []byte("side note bytes")
		src.AddRaw("s1", t1, map[string][]byte{"a.jsonl": jsonlData, "note.txt": sideData})
		items, _ := src.List(ctx)
		changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub)
		if err != nil || !changed {
			t.Fatalf("Copy 1 = %v, %v; want true, nil", changed, err)
		}

		// Same bytes, new Modified date.
		src.AddRaw("s1", t2, map[string][]byte{"a.jsonl": jsonlData, "note.txt": sideData})
		items, _ = src.List(ctx)
		changed, err = Copy(ctx, held, dataDir, src, items[0], identityScrub)
		if err != nil || changed {
			t.Fatalf("Copy 2 = %v, %v; want false, nil", changed, err)
		}
		st, err := LoadState(ctx, dataDir, items[0].ID)
		if err != nil {
			t.Fatalf("LoadState: %v", err)
		}
		if !st.Updated.Equal(t2) {
			t.Fatalf("state Updated = %v, want %v", st.Updated, t2)
		}
		if got := readRawFile(t, dataDir, "alpha", "a.jsonl"); !bytes.Equal(got, jsonlData) {
			t.Fatalf("a.jsonl bytes changed: got %q, want %q", got, jsonlData)
		}
		if got := readRawFile(t, dataDir, "alpha", "note.txt"); !bytes.Equal(got, sideData) {
			t.Fatalf("note.txt bytes changed: got %q, want %q", got, sideData)
		}
	})

	t.Run("packed", func(t *testing.T) {
		dataDir := t.TempDir()
		held := takeTestLock(t, dataDir)
		src := fake.New("alpha", false)
		jsonlData := []byte("{\"n\":1}\n")
		src.AddRaw("s1", t1, map[string][]byte{"a.jsonl": jsonlData})
		items, _ := src.List(ctx)
		if changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil || !changed {
			t.Fatalf("Copy 1 = %v, %v; want true, nil", changed, err)
		}
		if err := Pack(ctx, held, dataDir, items[0].ID); err != nil {
			t.Fatalf("Pack: %v", err)
		}

		src.AddRaw("s1", t2, map[string][]byte{"a.jsonl": jsonlData})
		items, _ = src.List(ctx)
		changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub)
		if err != nil || changed {
			t.Fatalf("Copy packed = %v, %v; want false, nil", changed, err)
		}
		st, err := LoadState(ctx, dataDir, items[0].ID)
		if err != nil {
			t.Fatalf("LoadState: %v", err)
		}
		if !st.Updated.Equal(t2) {
			t.Fatalf("state Updated = %v, want %v", st.Updated, t2)
		}
		if !st.Packed {
			t.Fatalf("state Packed = false, want true")
		}
		rc, err := Open(dataDir, items[0].ID)(ctx, source.File{Rel: "a.jsonl", Size: int64(len(jsonlData))})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		got, readErr := io.ReadAll(rc)
		_ = rc.Close()
		if readErr != nil || !bytes.Equal(got, jsonlData) {
			t.Fatalf("Open bytes = %q, err = %v; want %q, nil", got, readErr, jsonlData)
		}
	})

	t.Run("uncommitted_new_item_no_state", func(t *testing.T) {
		dataDir := t.TempDir()
		held := takeTestLock(t, dataDir)
		src := fake.New("alpha", false)
		src.AddRaw("s1", t1, map[string][]byte{"a.jsonl": []byte("{\"partial\":1")})
		items, _ := src.List(ctx)
		changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub)
		if err != nil || changed {
			t.Fatalf("Copy uncommitted = %v, %v; want false, nil", changed, err)
		}
		stPath := filepath.Join(dataDir, "state", stateFileName(items[0].ID))
		if _, err := os.Lstat(stPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected state file for uncommitted item: err=%v", err)
		}
	})
}

func TestCopyNewDateUnreadableFileKeepsOldDate(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	dataDir := t.TempDir()
	held := takeTestLock(t, dataDir)
	t1 := time.Date(2026, 2, 12, 9, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)

	src := fake.New("alpha", false)
	aData := []byte("{\"a\":1}\n")
	bData := []byte("{\"b\":1}\n")
	src.AddRaw("s1", t1, map[string][]byte{"a.jsonl": aData, "b.jsonl": bData})
	items, _ := src.List(ctx)
	changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub)
	if err != nil || !changed {
		t.Fatalf("Copy 1 = %v, %v; want true, nil", changed, err)
	}
	st, err := LoadState(ctx, dataDir, items[0].ID)
	if err != nil || !st.Updated.Equal(t1) {
		t.Fatalf("initial state Updated = %v (err=%v), want %v", st.Updated, err, t1)
	}

	src.AddRaw("s1", t2, map[string][]byte{"a.jsonl": aData, "b.jsonl": bData})
	items, _ = src.List(ctx)
	readErr := errors.New("unreadable file")
	failSrc := &failFileSource{Source: src, failRel: "b.jsonl", err: readErr}
	changed, err = Copy(ctx, held, dataDir, failSrc, items[0], identityScrub)
	if !errors.Is(err, readErr) || changed {
		t.Fatalf("Copy with unreadable file = %v, %v; want false, %v", changed, err, readErr)
	}
	st, err = LoadState(ctx, dataDir, items[0].ID)
	if err != nil {
		t.Fatalf("LoadState after failure: %v", err)
	}
	if !st.Updated.Equal(t1) {
		t.Fatalf("state Updated after failure = %v, want old date %v", st.Updated, t1)
	}
}

func TestCopySeenHalfLinesAndPacked(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	ts := time.Date(2026, 2, 13, 9, 0, 0, 0, time.UTC)

	t.Run("trailing_half_line", func(t *testing.T) {
		dataDir := t.TempDir()
		held := takeTestLock(t, dataDir)
		src := fake.New("alpha", false)

		line1 := "{\"n\":1}\n"
		half := "{\"n\":2,"
		content := line1 + half
		src.AddRaw("s1", ts, map[string][]byte{"s1.jsonl": []byte(content)})
		items, _ := src.List(ctx)
		id := items[0].ID

		changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub)
		if err != nil || !changed {
			t.Fatalf("Copy 1 = %v, %v; want true, nil", changed, err)
		}
		st, err := LoadState(ctx, dataDir, id)
		if err != nil {
			t.Fatal(err)
		}
		if got := st.Files[0].SourceOffset; got != int64(len(line1)) {
			t.Fatalf("SourceOffset = %d, want %d", got, len(line1))
		}
		if wantSeen := map[string]int64{"s1.jsonl": int64(len(content))}; !maps.Equal(st.Seen, wantSeen) {
			t.Fatalf("Seen = %v, want %v", st.Seen, wantSeen)
		}

		// Unchanged Copy does not rewrite the state file.
		stPath := filepath.Join(dataDir, "state", stateFileName(id))
		infoBefore, err := os.Stat(stPath)
		if err != nil {
			t.Fatal(err)
		}
		inoBefore := infoBefore.Sys().(*syscall.Stat_t).Ino
		changed, err = Copy(ctx, held, dataDir, src, items[0], identityScrub)
		if err != nil || changed {
			t.Fatalf("Copy 2 = %v, %v; want false, nil", changed, err)
		}
		infoAfter, err := os.Stat(stPath)
		if err != nil {
			t.Fatal(err)
		}
		if inoAfter := infoAfter.Sys().(*syscall.Stat_t).Ino; inoAfter != inoBefore {
			t.Fatalf("unchanged Copy rewrote state file")
		}

		// Finishing the line copies it and clears Seen.
		full := content + "\"ok\":true}\n"
		src.AddRaw("s1", ts.Add(time.Minute), map[string][]byte{"s1.jsonl": []byte(full)})
		items, _ = src.List(ctx)
		changed, err = Copy(ctx, held, dataDir, src, items[0], identityScrub)
		if err != nil || !changed {
			t.Fatalf("Copy 3 = %v, %v; want true, nil", changed, err)
		}
		st, err = LoadState(ctx, dataDir, id)
		if err != nil {
			t.Fatal(err)
		}
		if st.Seen != nil {
			t.Fatalf("Seen after complete line = %v, want nil", st.Seen)
		}
		stBytes, err := os.ReadFile(stPath)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(stBytes, []byte(`"seen"`)) {
			t.Fatalf("state json kept seen after complete line: %s", stBytes)
		}
		if got := string(readRawFile(t, dataDir, "alpha", "s1.jsonl")); got != full {
			t.Fatalf("raw = %q, want %q", got, full)
		}
	})

	t.Run("half_line_only_second_file", func(t *testing.T) {
		dataDir := t.TempDir()
		held := takeTestLock(t, dataDir)
		src := fake.New("alpha", false)

		mainLine := "{\"m\":1}\n"
		subHalf := "{\"sub\":1,"
		src.AddRaw("s1", ts, map[string][]byte{
			"s1.jsonl":  []byte(mainLine),
			"sub.jsonl": []byte(subHalf),
		})
		items, _ := src.List(ctx)
		id := items[0].ID

		changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub)
		if err != nil || !changed {
			t.Fatalf("Copy 1 = %v, %v; want true, nil", changed, err)
		}
		st, err := LoadState(ctx, dataDir, id)
		if err != nil {
			t.Fatal(err)
		}
		if findFile(st, "sub.jsonl") >= 0 {
			t.Fatalf("half-line-only file entered st.Files: %+v", st.Files)
		}
		if _, err := os.Lstat(filepath.Join(dataDir, "raw", "alpha", "sub.jsonl")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("half-line-only file created raw copy (err=%v)", err)
		}
		if wantSeen := map[string]int64{"sub.jsonl": int64(len(subHalf))}; !maps.Equal(st.Seen, wantSeen) {
			t.Fatalf("Seen = %v, want %v", st.Seen, wantSeen)
		}

		// Finishing the line adds sub.jsonl to Files and clears Seen.
		subFull := subHalf + "\"ok\":true}\n"
		src.AddRaw("s1", ts.Add(time.Minute), map[string][]byte{
			"s1.jsonl":  []byte(mainLine),
			"sub.jsonl": []byte(subFull),
		})
		items, _ = src.List(ctx)
		changed, err = Copy(ctx, held, dataDir, src, items[0], identityScrub)
		if err != nil || !changed {
			t.Fatalf("Copy 2 = %v, %v; want true, nil", changed, err)
		}
		st, err = LoadState(ctx, dataDir, id)
		if err != nil {
			t.Fatal(err)
		}
		if idx := findFile(st, "sub.jsonl"); idx < 0 || st.Files[idx].SourceOffset != int64(len(subFull)) {
			t.Fatalf("sub.jsonl not recorded properly after finish: %+v", st.Files)
		}
		if st.Seen != nil {
			t.Fatalf("Seen after finish = %v, want nil", st.Seen)
		}
	})

	t.Run("only_half_line_session_no_state_file", func(t *testing.T) {
		dataDir := t.TempDir()
		held := takeTestLock(t, dataDir)
		src := fake.New("alpha", false)
		src.AddRaw("s1", ts, map[string][]byte{"s1.jsonl": []byte("{\"partial\":")})
		items, _ := src.List(ctx)
		id := items[0].ID

		changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub)
		if err != nil || changed {
			t.Fatalf("Copy = %v, %v; want false, nil", changed, err)
		}
		if _, err := os.Lstat(filepath.Join(dataDir, "state", stateFileName(id))); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("state file created for session without any complete file (err=%v)", err)
		}
	})

	t.Run("packed_only_seen_changed_stays_packed", func(t *testing.T) {
		dataDir := t.TempDir()
		held := takeTestLock(t, dataDir)
		src := fake.New("alpha", false)

		line1 := "{\"n\":1}\n"
		half := "{\"n\":2,"
		content := line1 + half
		src.AddRaw("s1", ts, map[string][]byte{"s1.jsonl": []byte(content)})
		items, _ := src.List(ctx)
		id := items[0].ID

		if _, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil {
			t.Fatalf("Copy 1: %v", err)
		}
		if err := Pack(ctx, held, dataDir, id); err != nil {
			t.Fatalf("Pack: %v", err)
		}
		// Strip Seen from the packed session's state.
		st, err := LoadState(ctx, dataDir, id)
		if err != nil {
			t.Fatal(err)
		}
		st.Seen = nil
		if err := SaveState(ctx, held, dataDir, st); err != nil {
			t.Fatal(err)
		}

		// Re-copying with only Seen missing keeps the session packed.
		changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub)
		if err != nil || changed {
			t.Fatalf("Copy packed seen-only = %v, %v; want false, nil", changed, err)
		}
		st, err = LoadState(ctx, dataDir, id)
		if err != nil {
			t.Fatal(err)
		}
		if !st.Packed {
			t.Fatalf("packed session was unpacked when only Seen changed")
		}
		if wantSeen := map[string]int64{"s1.jsonl": int64(len(content))}; !maps.Equal(st.Seen, wantSeen) {
			t.Fatalf("Seen = %v, want %v", st.Seen, wantSeen)
		}
		plainPath := filepath.Join(dataDir, "raw", "alpha", "s1.jsonl")
		if _, err := os.Lstat(plainPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("plain file reappeared (err=%v)", err)
		}
		if _, err := os.Lstat(plainPath + ".zst"); err != nil {
			t.Fatalf(".zst file missing: %v", err)
		}

		// Adding a new half-line-only file also leaves the session packed.
		subHalf := "{\"sub\":1,"
		src.AddRaw("s1", ts, map[string][]byte{
			"s1.jsonl":  []byte(content),
			"sub.jsonl": []byte(subHalf),
		})
		items, _ = src.List(ctx)
		changed, err = Copy(ctx, held, dataDir, src, items[0], identityScrub)
		if err != nil || changed {
			t.Fatalf("Copy packed new half-only = %v, %v; want false, nil", changed, err)
		}
		st, err = LoadState(ctx, dataDir, id)
		if err != nil {
			t.Fatal(err)
		}
		if !st.Packed {
			t.Fatalf("packed session was unpacked for new half-only file")
		}
		wantSeen := map[string]int64{"s1.jsonl": int64(len(content)), "sub.jsonl": int64(len(subHalf))}
		if !maps.Equal(st.Seen, wantSeen) {
			t.Fatalf("Seen = %v, want %v", st.Seen, wantSeen)
		}
	})

	t.Run("packed_grow_unpacks_mid_loop_and_keeps_seen", func(t *testing.T) {
		dataDir := t.TempDir()
		held := takeTestLock(t, dataDir)
		src := fake.New("alpha", false)

		subLine := "{\"sub\":1}\n"
		subHalf := "{\"sub\":2,"
		a1 := "{\"a\":1}\n"
		a2 := "{\"a\":1}\n{\"a\":2}\n"
		src.AddRaw("s1", ts, map[string][]byte{
			"a.jsonl":   []byte(a1),
			"sub.jsonl": []byte(subLine + subHalf),
		})
		items, _ := src.List(ctx)
		id := items[0].ID

		if _, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil {
			t.Fatalf("Copy 1: %v", err)
		}
		if err := Pack(ctx, held, dataDir, id); err != nil {
			t.Fatalf("Pack: %v", err)
		}
		// Strip Seen and grow a.jsonl so unpackIfNeeded reloads st mid-loop.
		st, err := LoadState(ctx, dataDir, id)
		if err != nil {
			t.Fatal(err)
		}
		st.Seen = nil
		if err := SaveState(ctx, held, dataDir, st); err != nil {
			t.Fatal(err)
		}
		subContent := subLine + subHalf
		src.AddRaw("s1", ts.Add(time.Minute), map[string][]byte{
			"a.jsonl":   []byte(a2),
			"sub.jsonl": []byte(subContent),
		})
		items, _ = src.List(ctx)

		changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub)
		if err != nil || !changed {
			t.Fatalf("Copy grow = %v, %v; want true, nil", changed, err)
		}
		st, err = LoadState(ctx, dataDir, id)
		if err != nil {
			t.Fatal(err)
		}
		if st.Packed {
			t.Fatalf("expected unpacked state after file grew")
		}
		wantSeen := map[string]int64{"sub.jsonl": int64(len(subContent))}
		if !maps.Equal(st.Seen, wantSeen) {
			t.Fatalf("Seen after mid-loop unpack = %v, want %v", st.Seen, wantSeen)
		}
	})
}

func TestCopySideWholeFileSumAndPreScrub(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	dataDir := t.TempDir()
	held := takeTestLock(t, dataDir)
	src := fake.New("alpha", false)
	ts := time.Date(2026, 2, 7, 9, 0, 0, 0, time.UTC)

	// Scrubbing changes length so we confirm Sum is over pre-scrub source bytes.
	scrub := func(b []byte) ([]byte, error) {
		return bytes.ReplaceAll(b, []byte("SECRET"), []byte("[REDACTED:S]")), nil
	}
	prefix := bytes.Repeat([]byte("a"), 5000)
	v1 := append(append([]byte{}, prefix...), []byte("SECRET-tail-1")...)
	v2 := append(append([]byte{}, prefix...), []byte("SECRET-tail-2")...)
	if len(v1) != len(v2) || !bytes.Equal(v1[:headSize], v2[:headSize]) {
		t.Fatalf("test setup error: v1 and v2 must match length and head")
	}

	jsonl := []byte("{\"ok\":1}\n")
	src.AddRaw("s1", ts, map[string][]byte{"a.jsonl": jsonl, "session.json": v1})
	items, _ := src.List(ctx)
	changed, err := Copy(ctx, held, dataDir, src, items[0], scrub)
	if err != nil || !changed {
		t.Fatalf("Copy v1 = %v, %v; want true, nil", changed, err)
	}
	st, err := LoadState(ctx, dataDir, items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if idx := findFile(st, "a.jsonl"); idx < 0 || st.Files[idx].Sum != "" {
		t.Fatalf("jsonl file must leave Sum empty: %+v", st.Files)
	}
	sIdx := findFile(st, "session.json")
	if sIdx < 0 {
		t.Fatalf("session.json missing from state: %+v", st.Files)
	}
	if got, want := st.Files[sIdx].Sum, sha256Hex(v1); got != want {
		t.Fatalf("session.json Sum = %q, want pre-scrub %q", got, want)
	}
	if st.Files[sIdx].CopyLength == st.Files[sIdx].SourceOffset {
		t.Fatalf("expected scrub to alter length: %+v", st.Files[sIdx])
	}

	// Unchanged v1 returns changed=false.
	if changed, err := Copy(ctx, held, dataDir, src, items[0], scrub); err != nil || changed {
		t.Fatalf("Copy v1 unchanged = %v, %v; want false, nil", changed, err)
	}

	// v2 matches length and first 4,096 bytes, differs only at the tail: must re-copy.
	src.AddRaw("s1", ts, map[string][]byte{"a.jsonl": jsonl, "session.json": v2})
	items, _ = src.List(ctx)
	if changed, err := Copy(ctx, held, dataDir, src, items[0], scrub); err != nil || !changed {
		t.Fatalf("Copy v2 tail change = %v, %v; want true, nil", changed, err)
	}
	wantScrubbedV2, _ := scrub(v2)
	if got := readRawFile(t, dataDir, "alpha", "session.json"); !bytes.Equal(got, wantScrubbedV2) {
		t.Fatalf("raw session.json did not update to v2")
	}
	st, err = LoadState(ctx, dataDir, items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := st.Files[findFile(st, "session.json")].Sum, sha256Hex(v2); got != want {
		t.Fatalf("session.json Sum after v2 = %q, want %q", got, want)
	}

	// Saved state without Sum (with matching HeadHash/HeadLen/SourceOffset) counts as changed once.
	sIdx = findFile(st, "session.json")
	st.Files[sIdx].Sum = ""
	if err := SaveState(ctx, held, dataDir, st); err != nil {
		t.Fatal(err)
	}
	if changed, err := Copy(ctx, held, dataDir, src, items[0], scrub); err != nil || !changed {
		t.Fatalf("Copy with empty Sum = %v, %v; want true, nil", changed, err)
	}
	if changed, err := Copy(ctx, held, dataDir, src, items[0], scrub); err != nil || changed {
		t.Fatalf("Copy after Sum repopulated = %v, %v; want false, nil", changed, err)
	}
}
