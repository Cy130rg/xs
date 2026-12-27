package raw

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"xs/internal/core"
	"xs/internal/lock"
	"xs/internal/source/fake"
	"xs/internal/testkit"
)

func takeTestLock(t *testing.T, dataDir string) *lock.Held {
	t.Helper()
	held, err := lock.Take(context.Background(), dataDir, time.Second)
	if err != nil {
		t.Fatalf("lock.Take: %v", err)
	}
	t.Cleanup(func() { _ = held.Release() })
	return held
}

func TestStateRoundTripAndHashName(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	dataDir := t.TempDir()
	id := core.SessionID{Source: "alpha", Native: "sess-123"}

	got, err := LoadState(ctx, dataDir, id)
	if err != nil {
		t.Fatalf("LoadState missing: %v", err)
	}
	wantEmpty := State{ID: id}
	if !reflect.DeepEqual(got, wantEmpty) {
		t.Fatalf("LoadState missing = %+v, want %+v", got, wantEmpty)
	}

	held := takeTestLock(t, dataDir)
	mod := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	want := State{
		ID: id,
		Files: []FileProgress{{
			Rel:          "proj/sess-123.jsonl",
			SourceOffset: 42,
			CopyLength:   40,
			HeadHash:     sha256Hex([]byte("hello")),
			HeadLen:      5,
		}},
		Packed:  true,
		Updated: mod,
	}
	if err := SaveState(ctx, held, dataDir, want); err != nil {
		t.Fatalf("SaveState: %v", err)
	}

	sum := sha256.Sum256([]byte(id.String()))
	wantName := hex.EncodeToString(sum[:]) + ".json"
	entries, err := os.ReadDir(filepath.Join(dataDir, "state"))
	if err != nil {
		t.Fatalf("ReadDir state: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != wantName {
		t.Fatalf("state dir entries = %v, want [%s]", entries, wantName)
	}
	if strings.Contains(entries[0].Name(), id.Native) {
		t.Fatalf("state file name %q leaks native id", entries[0].Name())
	}

	got, err = LoadState(ctx, dataDir, id)
	if err != nil {
		t.Fatalf("LoadState saved: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LoadState saved = %+v, want %+v", got, want)
	}
}

func TestStateValidation(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	dataDir := t.TempDir()
	held := takeTestLock(t, dataDir)
	validID := core.SessionID{Source: "alpha", Native: "s1"}

	if err := SaveState(ctx, nil, dataDir, State{ID: validID}); err == nil {
		t.Error("SaveState accepted nil lock")
	}
	for _, badID := range []core.SessionID{{}, {Source: "a/b", Native: "s1"}, {Source: "a", Native: ".."}} {
		if _, err := LoadState(ctx, dataDir, badID); err == nil {
			t.Errorf("LoadState accepted invalid id %+v", badID)
		}
		if err := SaveState(ctx, held, dataDir, State{ID: badID}); err == nil {
			t.Errorf("SaveState accepted invalid id %+v", badID)
		}
	}
	for _, badRel := range []string{"../x", "/abs/file.jsonl", ".", "", "a/../../b", "a/"} {
		st := State{ID: validID, Files: []FileProgress{{Rel: badRel}}}
		if err := SaveState(ctx, held, dataDir, st); err == nil {
			t.Errorf("SaveState accepted invalid rel %q", badRel)
		}
	}

	stateDir := filepath.Join(dataDir, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("mkdir state: %v", err)
	}
	other := filepath.Join(dataDir, "other.json")
	if err := os.WriteFile(other, []byte("{}"), 0o600); err != nil {
		t.Fatalf("write other: %v", err)
	}
	if err := os.Symlink(other, filepath.Join(stateDir, stateFileName(validID))); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if err := SaveState(ctx, held, dataDir, State{ID: validID}); err == nil {
		t.Error("SaveState accepted symlink state target")
	}
	if _, err := LoadState(ctx, dataDir, validID); err == nil {
		t.Error("LoadState accepted symlink state target")
	}
}

func TestLoadStateResolvesNewHash(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	dataDir := t.TempDir()
	held := takeTestLock(t, dataDir)
	id := core.SessionID{Source: "alpha", Native: "sess-rec"}
	rawDir := filepath.Join(dataDir, "raw", id.Source, "proj")
	if err := os.MkdirAll(rawDir, 0o700); err != nil {
		t.Fatalf("mkdir raw: %v", err)
	}

	shorter := []byte("short\n")
	longer := []byte("a much longer scrubbed line\n")
	withTail := []byte("short\nkilled copy tail\n")
	empty := []byte{}
	wrongLen := []byte("123456")
	wrongHash := []byte("abcdef")
	outside := filepath.Join(t.TempDir(), "outside")
	for name, b := range map[string][]byte{
		"shorter.jsonl":   shorter,
		"longer.jsonl":    longer,
		"withtail.jsonl":  withTail,
		"empty.jsonl":     empty,
		"wronglen.jsonl":  wrongLen,
		"wronghash.jsonl": wrongHash,
	} {
		if err := os.WriteFile(filepath.Join(rawDir, name), b, 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}

	saved := State{
		ID: id,
		Files: []FileProgress{
			{Rel: "proj/shorter.jsonl", SourceOffset: 10, CopyLength: 10, NewLength: int64(len(shorter)), NewHash: sha256Hex(shorter)},
			{Rel: "proj/longer.jsonl", SourceOffset: 10, CopyLength: 10, NewLength: int64(len(longer)), NewHash: sha256Hex(longer)},
			{Rel: "proj/withtail.jsonl", SourceOffset: 10, CopyLength: 10, NewLength: int64(len(shorter)), NewHash: sha256Hex(shorter)},
			{Rel: "proj/empty.jsonl", SourceOffset: 10, CopyLength: 10, NewLength: 0, NewHash: sha256Hex(empty)},
			{Rel: "proj/wronglen.jsonl", SourceOffset: 10, CopyLength: 10, NewLength: int64(len(wrongLen) + 2), NewHash: sha256Hex(wrongLen)},
			{Rel: "proj/wronghash.jsonl", SourceOffset: 10, CopyLength: 10, NewLength: int64(len(wrongHash)), NewHash: sha256Hex([]byte("zzzzzz"))},
			{Rel: "proj/missing.jsonl", SourceOffset: 10, CopyLength: 10, NewLength: 3, NewHash: sha256Hex([]byte("abc"))},
			{Rel: "proj/clean.jsonl", SourceOffset: 5, CopyLength: 5},
		},
		Updated: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC),
	}
	if err := SaveState(ctx, held, dataDir, saved); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	stPath := filepath.Join(dataDir, "state", stateFileName(id))
	stBytesBefore, err := os.ReadFile(stPath)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	stInfoBefore, err := os.Stat(stPath)
	if err != nil {
		t.Fatalf("stat state: %v", err)
	}
	inoBefore := stInfoBefore.Sys().(*syscall.Stat_t).Ino

	got, err := LoadState(ctx, dataDir, id)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	wantLen := map[string]int64{
		"proj/shorter.jsonl":   int64(len(shorter)),
		"proj/longer.jsonl":    int64(len(longer)),
		"proj/withtail.jsonl":  int64(len(shorter)),
		"proj/empty.jsonl":     0,
		"proj/wronglen.jsonl":  10,
		"proj/wronghash.jsonl": 10,
		"proj/missing.jsonl":   10,
		"proj/clean.jsonl":     5,
	}
	for _, fp := range got.Files {
		if fp.CopyLength != wantLen[fp.Rel] {
			t.Errorf("%s CopyLength = %d, want %d", fp.Rel, fp.CopyLength, wantLen[fp.Rel])
		}
		if fp.NewLength != 0 || fp.NewHash != "" {
			t.Errorf("%s kept pending fields: %+v", fp.Rel, fp)
		}
	}

	stBytesAfter, _ := os.ReadFile(stPath)
	stInfoAfter, _ := os.Stat(stPath)
	inoAfter := stInfoAfter.Sys().(*syscall.Stat_t).Ino
	if !bytes.Equal(stBytesBefore, stBytesAfter) || inoBefore != inoAfter {
		t.Fatal("LoadState modified state file on disk")
	}

	// Symlink plain file must be refused with session and file named in the error.
	if err := os.Symlink(outside, filepath.Join(rawDir, "sym.jsonl")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	saved.Files = append(saved.Files, FileProgress{Rel: "proj/sym.jsonl", CopyLength: 1, NewLength: 1, NewHash: sha256Hex([]byte("x"))})
	if err := SaveState(ctx, held, dataDir, saved); err != nil {
		t.Fatalf("SaveState symlink: %v", err)
	}
	if _, err := LoadState(ctx, dataDir, id); err == nil || !strings.Contains(err.Error(), id.String()) || !strings.Contains(err.Error(), "proj/sym.jsonl") {
		t.Fatalf("LoadState symlink err = %v, want error naming %s and proj/sym.jsonl", err, id)
	}
}

func TestNoteSetClearNoOpAndValidation(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	dataDir := t.TempDir()
	held := takeTestLock(t, dataDir)
	id := core.SessionID{Source: "alpha", Native: "sess-note"}
	stateDir := filepath.Join(dataDir, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stPath := filepath.Join(stateDir, stateFileName(id))

	// Refuses missing state file, nil lock, empty data dir, invalid id, canceled ctx.
	if err := Note(ctx, held, dataDir, id, &Placement{Cwds: []string{"/a"}}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Note missing state = %v, want os.ErrNotExist", err)
	}
	if err := Note(ctx, nil, dataDir, id, nil); err == nil {
		t.Error("Note accepted nil lock")
	}
	if err := Note(ctx, held, "", id, nil); err == nil {
		t.Error("Note accepted empty data dir")
	}
	if err := Note(ctx, held, dataDir, core.SessionID{Source: "a/b", Native: "x"}, nil); err == nil {
		t.Error("Note accepted invalid id")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := Note(canceled, held, dataDir, id, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("Note canceled = %v, want context.Canceled", err)
	}

	// Older state file without "left_out" loads with LeftOut == nil.
	oldJSON := `{"id":{"Source":"alpha","Native":"sess-note"},"files":[{"rel":"p/a.jsonl","source_offset":4,"copy_length":4}],"updated":"2026-04-01T00:00:00Z"}` + "\n"
	if err := os.WriteFile(stPath, []byte(oldJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := LoadState(ctx, dataDir, id)
	if err != nil {
		t.Fatalf("LoadState old json: %v", err)
	}
	if st.LeftOut != nil {
		t.Fatalf("LoadState old json LeftOut = %+v, want nil", st.LeftOut)
	}

	// Setting a note writes "left_out"; repeating the same note writes nothing.
	p1 := &Placement{Cwds: []string{"/alpha/dir"}}
	if err := Note(ctx, held, dataDir, id, p1); err != nil {
		t.Fatalf("Note set p1: %v", err)
	}
	st, err = LoadState(ctx, dataDir, id)
	if err != nil || !reflect.DeepEqual(st.LeftOut, p1) {
		t.Fatalf("LoadState after p1 = %+v (err=%v), want %+v", st.LeftOut, err, p1)
	}
	statState := func() (uint64, []byte) {
		t.Helper()
		fi, err := os.Stat(stPath)
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(stPath)
		if err != nil {
			t.Fatal(err)
		}
		return fi.Sys().(*syscall.Stat_t).Ino, b
	}
	ino1, bytes1 := statState()
	if !bytes.Contains(bytes1, []byte(`"left_out"`)) {
		t.Fatalf("state json missing left_out: %s", bytes1)
	}
	if err := Note(ctx, held, dataDir, id, &Placement{Cwds: []string{"/alpha/dir"}}); err != nil {
		t.Fatalf("Note noop p1: %v", err)
	}
	if ino2, bytes2 := statState(); ino2 != ino1 || !bytes.Equal(bytes2, bytes1) {
		t.Fatal("Note rewrote state file when unchanged")
	}

	// Updating to unplaced; empty slice vs nil cwds is a no-op.
	p2 := &Placement{Unplaced: true}
	if err := Note(ctx, held, dataDir, id, p2); err != nil {
		t.Fatalf("Note set p2: %v", err)
	}
	ino2, bytes2 := statState()
	if err := Note(ctx, held, dataDir, id, &Placement{Cwds: []string{}, Unplaced: true}); err != nil {
		t.Fatalf("Note noop p2: %v", err)
	}
	if ino3, bytes3 := statState(); ino3 != ino2 || !bytes.Equal(bytes3, bytes2) {
		t.Fatal("Note rewrote state file when cwds nil vs empty")
	}

	// Clearing with nil omits "left_out" from JSON; repeating nil writes nothing.
	if err := Note(ctx, held, dataDir, id, nil); err != nil {
		t.Fatalf("Note clear: %v", err)
	}
	st, err = LoadState(ctx, dataDir, id)
	if err != nil || st.LeftOut != nil {
		t.Fatalf("LoadState after clear = %+v (err=%v), want nil", st.LeftOut, err)
	}
	ino3, bytes3 := statState()
	if bytes.Contains(bytes3, []byte(`"left_out"`)) {
		t.Fatalf("state json kept left_out after clear: %s", bytes3)
	}
	if err := Note(ctx, held, dataDir, id, nil); err != nil {
		t.Fatalf("Note noop clear: %v", err)
	}
	if ino4, bytes4 := statState(); ino4 != ino3 || !bytes.Equal(bytes4, bytes3) {
		t.Fatal("Note rewrote state file when clearing already-nil note")
	}

	// Preserves pending NewHash/NewLength on disk.
	pending := State{
		ID:      id,
		Files:   []FileProgress{{Rel: "p/a.jsonl", SourceOffset: 4, CopyLength: 4, NewLength: 8, NewHash: sha256Hex([]byte("12345678"))}},
		Updated: time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC),
	}
	if err := SaveState(ctx, held, dataDir, pending); err != nil {
		t.Fatal(err)
	}
	if err := Note(ctx, held, dataDir, id, p1); err != nil {
		t.Fatalf("Note with pending: %v", err)
	}
	rawJSON, err := os.ReadFile(stPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(rawJSON, []byte(`"new_hash"`)) || !bytes.Contains(rawJSON, []byte(`"new_length": 8`)) {
		t.Fatalf("Note dropped pending rewrite fields: %s", rawJSON)
	}

	// Refuses mismatched ID and symlink state target.
	otherID := core.SessionID{Source: "alpha", Native: "other"}
	if err := Note(ctx, held, dataDir, otherID, p1); err == nil {
		t.Error("Note accepted missing other id")
	}
	mismatch := State{ID: id, Updated: time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)}
	if err := SaveState(ctx, held, dataDir, mismatch); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(stPath, filepath.Join(stateDir, stateFileName(otherID))); err != nil {
		t.Fatal(err)
	}
	if err := Note(ctx, held, dataDir, otherID, p1); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Errorf("Note mismatch err = %v, want id mismatch", err)
	}
	otherFile := filepath.Join(dataDir, "target.json")
	if err := os.WriteFile(otherFile, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(otherFile, stPath); err != nil {
		t.Fatal(err)
	}
	if err := Note(ctx, held, dataDir, id, p1); err == nil {
		t.Error("Note accepted symlink state file")
	}
}

func TestNotePreservedAcrossCopyPackUnpackRewriteAndRemoved(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	dataDir := t.TempDir()
	held := takeTestLock(t, dataDir)
	src := fake.New("alpha", false)
	t1 := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)
	src.AddRaw("s1", t1, map[string][]byte{"p/s1.jsonl": []byte("line one secretA\n")})
	items, err := src.List(ctx)
	if err != nil || len(items) != 1 {
		t.Fatalf("List: %v %v", items, err)
	}
	id := items[0].ID
	if _, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil {
		t.Fatalf("Copy 1: %v", err)
	}
	want := &Placement{Cwds: []string{"/private/folder"}}
	if err := Note(ctx, held, dataDir, id, want); err != nil {
		t.Fatalf("Note: %v", err)
	}
	check := func(step string) {
		t.Helper()
		st, err := LoadState(ctx, dataDir, id)
		if err != nil {
			t.Fatalf("%s LoadState: %v", step, err)
		}
		if !reflect.DeepEqual(st.LeftOut, want) {
			t.Fatalf("%s LeftOut = %+v, want %+v", step, st.LeftOut, want)
		}
	}

	// Copy of a longer source.
	src.AddRaw("s1", t1.Add(time.Minute), map[string][]byte{"p/s1.jsonl": []byte("line one secretA\nline two secretB\n")})
	items, _ = src.List(ctx)
	if changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil || !changed {
		t.Fatalf("Copy 2: changed=%v err=%v", changed, err)
	}
	check("Copy")

	// Pack.
	if err := Pack(ctx, held, dataDir, id); err != nil {
		t.Fatalf("Pack: %v", err)
	}
	check("Pack")

	// Rewrite while packed (unpacks, rewrites, repacks).
	scrubA := func(b []byte) ([]byte, error) { return bytes.ReplaceAll(b, []byte("secretA"), []byte("[RED]")), nil }
	if err := Rewrite(ctx, held, dataDir, id, scrubA); err != nil {
		t.Fatalf("Rewrite packed: %v", err)
	}
	check("Rewrite-packed")

	// Unpack.
	if err := Unpack(ctx, held, dataDir, id); err != nil {
		t.Fatalf("Unpack: %v", err)
	}
	check("Unpack")

	// Rewrite while plain.
	scrubB := func(b []byte) ([]byte, error) { return bytes.ReplaceAll(b, []byte("secretB"), []byte("[RED]")), nil }
	if err := Rewrite(ctx, held, dataDir, id, scrubB); err != nil {
		t.Fatalf("Rewrite plain: %v", err)
	}
	check("Rewrite-plain")

	// Remove deletes the state file and the note.
	if err := Remove(ctx, held, dataDir, id); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	st, err := LoadState(ctx, dataDir, id)
	if err != nil {
		t.Fatalf("LoadState after Remove: %v", err)
	}
	if st.LeftOut != nil || len(st.Files) != 0 {
		t.Fatalf("LoadState after Remove = %+v, want empty state", st)
	}
}

func TestStateSeenRoundTripAndValidation(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	dataDir := t.TempDir()
	held := takeTestLock(t, dataDir)
	id := core.SessionID{Source: "alpha", Native: "sess-seen"}
	stPath := filepath.Join(dataDir, "state", stateFileName(id))

	// Populated Seen round-trips and writes "seen" without file text.
	want := State{
		ID: id,
		Files: []FileProgress{{
			Rel:          "proj/sess-seen.jsonl",
			SourceOffset: 10,
			CopyLength:   10,
		}},
		Seen: map[string]int64{
			"proj/sess-seen.jsonl":                   25,
			"proj/sess-seen/subagents/agent-a.jsonl": 12,
		},
		Updated: time.Date(2026, 4, 3, 10, 0, 0, 0, time.UTC),
	}
	if err := SaveState(ctx, held, dataDir, want); err != nil {
		t.Fatalf("SaveState with Seen: %v", err)
	}
	data, err := os.ReadFile(stPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(`"seen"`)) {
		t.Fatalf("state json missing seen: %s", data)
	}
	got, err := LoadState(ctx, dataDir, id)
	if err != nil {
		t.Fatalf("LoadState with Seen: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LoadState with Seen = %+v, want %+v", got, want)
	}

	// Nil and empty Seen omit "seen" from JSON and load as nil.
	for _, tc := range []struct {
		name string
		seen map[string]int64
	}{
		{name: "nil", seen: nil},
		{name: "empty", seen: map[string]int64{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := want
			st.Seen = tc.seen
			if err := SaveState(ctx, held, dataDir, st); err != nil {
				t.Fatalf("SaveState %s: %v", tc.name, err)
			}
			b, err := os.ReadFile(stPath)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(b, []byte(`"seen"`)) {
				t.Fatalf("state json kept seen for %s: %s", tc.name, b)
			}
			loaded, err := LoadState(ctx, dataDir, id)
			if err != nil {
				t.Fatalf("LoadState %s: %v", tc.name, err)
			}
			if loaded.Seen != nil {
				t.Fatalf("LoadState %s Seen = %+v, want nil", tc.name, loaded.Seen)
			}
		})
	}

	// Legacy state JSON without "seen" loads cleanly with Seen == nil.
	legacyJSON := `{"id":{"Source":"alpha","Native":"sess-seen"},"files":[{"rel":"proj/sess-seen.jsonl","source_offset":10,"copy_length":10}],"updated":"2026-04-03T10:00:00Z"}` + "\n"
	if err := os.WriteFile(stPath, []byte(legacyJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadState(ctx, dataDir, id)
	if err != nil {
		t.Fatalf("LoadState legacy: %v", err)
	}
	if loaded.Seen != nil {
		t.Fatalf("LoadState legacy Seen = %+v, want nil", loaded.Seen)
	}

	// Invalid relative paths in Seen are rejected by SaveState and LoadState.
	for _, badRel := range []string{"../x", "/abs/file.jsonl", ".", "", "a/../../b", "a/"} {
		st := want
		st.Seen = map[string]int64{badRel: 5}
		if err := SaveState(ctx, held, dataDir, st); err == nil {
			t.Errorf("SaveState accepted invalid Seen rel %q", badRel)
		}
		badJSON := `{"id":{"Source":"alpha","Native":"sess-seen"},"files":[{"rel":"proj/sess-seen.jsonl","source_offset":10,"copy_length":10}],"seen":{"` + badRel + `":5},"updated":"2026-04-03T10:00:00Z"}` + "\n"
		if err := os.WriteFile(stPath, []byte(badJSON), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadState(ctx, dataDir, id); err == nil {
			t.Errorf("LoadState accepted invalid Seen rel %q", badRel)
		}
	}
}

func TestStateSumRoundTripAndOmitEmpty(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	dataDir := t.TempDir()
	held := takeTestLock(t, dataDir)
	id := core.SessionID{Source: "alpha", Native: "sess-sum"}
	stPath := filepath.Join(dataDir, "state", stateFileName(id))

	// When Sum is empty, "sum" is omitted from JSON.
	empty := State{
		ID:      id,
		Files:   []FileProgress{{Rel: "proj/a.jsonl", SourceOffset: 10, CopyLength: 10}},
		Updated: time.Date(2026, 4, 3, 10, 0, 0, 0, time.UTC),
	}
	if err := SaveState(ctx, held, dataDir, empty); err != nil {
		t.Fatalf("SaveState empty: %v", err)
	}
	b, err := os.ReadFile(stPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte(`"sum"`)) {
		t.Fatalf("state json kept empty sum: %s", b)
	}

	// When Sum is set, it round-trips through SaveState and LoadState.
	wantSum := sha256Hex([]byte("side-content"))
	withSum := empty
	withSum.Files = []FileProgress{{Rel: "proj/session.json", SourceOffset: 12, CopyLength: 12, Sum: wantSum}}
	if err := SaveState(ctx, held, dataDir, withSum); err != nil {
		t.Fatalf("SaveState with sum: %v", err)
	}
	got, err := LoadState(ctx, dataDir, id)
	if err != nil {
		t.Fatalf("LoadState with sum: %v", err)
	}
	if !reflect.DeepEqual(got, withSum) {
		t.Fatalf("LoadState = %+v, want %+v", got, withSum)
	}
}
