package raw

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"xs/internal/core"
	"xs/internal/fsx"
	"xs/internal/lock"
	"xs/internal/source/fake"
	"xs/internal/testkit"
)

func zstdMagicOK(data []byte) bool {
	return len(data) >= 4 && data[0] == 0x28 && data[1] == 0xb5 && data[2] == 0x2f && data[3] == 0xfd
}

func decompressZstd(t *testing.T, data []byte) []byte {
	t.Helper()
	dec, err := zstd.NewReader(bytes.NewReader(data), zstd.WithDecoderConcurrency(1))
	if err != nil {
		t.Fatalf("zstd.NewReader: %v", err)
	}
	defer dec.Close()
	out, err := io.ReadAll(dec)
	if err != nil {
		t.Fatalf("zstd read: %v", err)
	}
	return out
}

func setupSession(t *testing.T, files map[string][]byte, ts time.Time) (string, *lock.Held, *fake.Source, core.SessionID) {
	t.Helper()
	dataDir := t.TempDir()
	held := takeTestLock(t, dataDir)
	src := fake.New("alpha", false)
	src.AddRaw("s1", ts, files)
	items, err := src.List(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatalf("src.List: %v, len=%d", err, len(items))
	}
	if _, err := Copy(context.Background(), held, dataDir, src, items[0], identityScrub); err != nil {
		t.Fatalf("Copy: %v", err)
	}
	return dataDir, held, src, items[0].ID
}

func multiFileFixture() map[string][]byte {
	return map[string][]byte{
		"proj/s1.jsonl":                []byte("{\"role\":\"user\",\"text\":\"alpha one\"}\n{\"role\":\"assistant\",\"text\":\"beta two\"}\n"),
		"proj/subagents/agent-1.jsonl": []byte("{\"role\":\"assistant\",\"text\":\"subagent line\"}\n"),
		"proj/note.txt":                []byte("side file without trailing newline"),
	}
}

func assertOpenMatches(t *testing.T, dataDir string, id core.SessionID, want map[string][]byte) {
	t.Helper()
	open := Open(dataDir, id)
	for rel, exp := range want {
		if got := readAllFromOpener(t, open, rel); !bytes.Equal(got, exp) {
			t.Errorf("Open(%s) = %q, want %q", rel, got, exp)
		}
	}
}

func assertNoLeftovers(t *testing.T, dataDir string) {
	t.Helper()
	left, err := fsx.Leftovers(dataDir)
	if err != nil {
		t.Fatalf("Leftovers: %v", err)
	}
	if len(left) != 0 {
		t.Fatalf("unexpected leftovers: %v", left)
	}
}

func assertModes(t *testing.T, dataDir string) {
	t.Helper()
	err := filepath.WalkDir(dataDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		want := os.FileMode(0o600)
		if d.IsDir() {
			want = 0o700
		}
		if fi.Mode().Perm() != want {
			t.Errorf("%s mode = %04o, want %04o", path, fi.Mode().Perm(), want)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir: %v", err)
	}
}

func assertOnlyZst(t *testing.T, dataDir string, id core.SessionID, files map[string][]byte) {
	t.Helper()
	for rel, want := range files {
		rawP := filepath.Join(dataDir, "raw", id.Source, filepath.FromSlash(rel))
		if _, err := os.Lstat(rawP); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("plain file %s still exists (err=%v)", rel, err)
		}
		zdata, err := os.ReadFile(rawP + ".zst")
		if err != nil {
			t.Errorf("read %s.zst: %v", rel, err)
			continue
		}
		if !zstdMagicOK(zdata) {
			t.Errorf("%s.zst lacks zstd magic", rel)
		}
		if got := decompressZstd(t, zdata); !bytes.Equal(got, want) {
			t.Errorf("%s.zst decompressed mismatch: got %q, want %q", rel, got, want)
		}
	}
}

func assertOnlyPlain(t *testing.T, dataDir string, id core.SessionID, files map[string][]byte) {
	t.Helper()
	for rel, want := range files {
		rawP := filepath.Join(dataDir, "raw", id.Source, filepath.FromSlash(rel))
		if _, err := os.Lstat(rawP + ".zst"); !errors.Is(err, os.ErrNotExist) {
			t.Errorf(".zst file %s.zst still exists (err=%v)", rel, err)
		}
		got, err := os.ReadFile(rawP)
		if err != nil {
			t.Errorf("read %s: %v", rel, err)
			continue
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s mismatch: got %q, want %q", rel, got, want)
		}
	}
}

func TestPackMultiFileAndIdempotent(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	ts := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	files := multiFileFixture()
	files["proj/empty.txt"] = []byte{}

	dataDir, held, _, id := setupSession(t, files, ts)
	before, err := LoadState(ctx, dataDir, id)
	if err != nil {
		t.Fatalf("LoadState before: %v", err)
	}
	if before.Packed {
		t.Fatal("expected unpacked state before Pack")
	}

	if err := Pack(ctx, held, dataDir, id); err != nil {
		t.Fatalf("Pack: %v", err)
	}
	after, err := LoadState(ctx, dataDir, id)
	if err != nil {
		t.Fatalf("LoadState after: %v", err)
	}
	if !after.Packed {
		t.Fatal("expected Packed=true after Pack")
	}
	if !after.Updated.Equal(before.Updated) || !reflect.DeepEqual(after.Files, before.Files) {
		t.Fatalf("Pack mutated state metadata:\nbefore=%+v\nafter=%+v", before, after)
	}
	assertOnlyZst(t, dataDir, id, files)
	assertOpenMatches(t, dataDir, id, files)
	assertNoLeftovers(t, dataDir)

	// Calling Pack a second time is safe and does not touch state.
	stPath := filepath.Join(dataDir, "state", stateFileName(id))
	stBytes1, _ := os.ReadFile(stPath)
	stInfo1, _ := os.Stat(stPath)
	if err := Pack(ctx, held, dataDir, id); err != nil {
		t.Fatalf("Pack second: %v", err)
	}
	stBytes2, _ := os.ReadFile(stPath)
	stInfo2, _ := os.Stat(stPath)
	if !bytes.Equal(stBytes1, stBytes2) || !stInfo1.ModTime().Equal(stInfo2.ModTime()) {
		t.Error("second Pack modified state file")
	}
	assertOnlyZst(t, dataDir, id, files)
	assertOpenMatches(t, dataDir, id, files)
	assertNoLeftovers(t, dataDir)
}

func TestPackStopAtEveryStep(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	ts := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
	baseFiles := multiFileFixture()

	// Discover every step emitted during a full pack.
	var steps []string
	dDir, dHeld, _, dID := setupSession(t, baseFiles, ts)
	if err := packSession(ctx, dHeld, dDir, dID, func(s string) error {
		steps = append(steps, s)
		return nil
	}); err != nil {
		t.Fatalf("discover pack steps: %v", err)
	}
	if len(steps) == 0 || steps[0] != "state" {
		t.Fatalf("unexpected pack steps: %v", steps)
	}

	stopErr := errors.New("stop")
	for _, stopAt := range steps {
		t.Run(stopAt, func(t *testing.T) {
			// A: Open works; B: second Pack finishes.
			dataDir, held, _, id := setupSession(t, baseFiles, ts)
			err := packSession(ctx, held, dataDir, id, func(s string) error {
				if s == stopAt {
					return stopErr
				}
				return nil
			})
			if !errors.Is(err, stopErr) {
				t.Fatalf("packSession stop at %q: err=%v, want %v", stopAt, err, stopErr)
			}
			assertOpenMatches(t, dataDir, id, baseFiles)
			assertNoLeftovers(t, dataDir)
			if err := Pack(ctx, held, dataDir, id); err != nil {
				t.Fatalf("retry Pack after %q: %v", stopAt, err)
			}
			assertOnlyZst(t, dataDir, id, baseFiles)
			assertOpenMatches(t, dataDir, id, baseFiles)
			assertNoLeftovers(t, dataDir)

			// C: instead of retry Pack, grow source and run Copy.
			gDir, gHeld, gSrc, gID := setupSession(t, baseFiles, ts)
			if err := packSession(ctx, gHeld, gDir, gID, func(s string) error {
				if s == stopAt {
					return stopErr
				}
				return nil
			}); !errors.Is(err, stopErr) {
				t.Fatalf("packSession (grow) stop at %q: %v", stopAt, err)
			}
			grown := mapsClone(baseFiles)
			grown["proj/s1.jsonl"] = append(slices.Clone(grown["proj/s1.jsonl"]), []byte("{\"role\":\"user\",\"text\":\"grew\"}\n")...)
			gSrc.AddRaw("s1", ts.Add(time.Minute), grown)
			items, _ := gSrc.List(ctx)
			if changed, err := Copy(ctx, gHeld, gDir, gSrc, items[0], identityScrub); err != nil || !changed {
				t.Fatalf("Copy grown after %q = %v, %v", stopAt, changed, err)
			}
			assertOnlyPlain(t, gDir, gID, grown)
			if st, err := LoadState(ctx, gDir, gID); err != nil || st.Packed {
				t.Fatalf("state after grown Copy (%q): packed=%v, err=%v", stopAt, st.Packed, err)
			}

			// D: instead of retry Pack, rewrite source and run Copy.
			rDir, rHeld, rSrc, rID := setupSession(t, baseFiles, ts)
			if err := packSession(ctx, rHeld, rDir, rID, func(s string) error {
				if s == stopAt {
					return stopErr
				}
				return nil
			}); !errors.Is(err, stopErr) {
				t.Fatalf("packSession (rewrite) stop at %q: %v", stopAt, err)
			}
			oldText := baseFiles["proj/s1.jsonl"]
			rewritten := mapsClone(baseFiles)
			rewritten["proj/s1.jsonl"] = []byte("{\"role\":\"user\",\"text\":\"completely new session\"}\n")
			rSrc.AddRaw("s1", ts.Add(2*time.Minute), rewritten)
			items, _ = rSrc.List(ctx)
			if changed, err := Copy(ctx, rHeld, rDir, rSrc, items[0], identityScrub); err != nil || !changed {
				t.Fatalf("Copy rewrite after %q = %v, %v", stopAt, changed, err)
			}
			wantRewrite := mapsClone(rewritten)
			wantRewrite["proj/s1.jsonl.prev-1"] = oldText
			assertOnlyPlain(t, rDir, rID, wantRewrite)
			if _, err := os.Lstat(filepath.Join(rDir, "raw", rID.Source, "proj", "s1.jsonl.prev-2")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("unexpected prev-2 after rewrite (%q): err=%v", stopAt, err)
			}
			if st, err := LoadState(ctx, rDir, rID); err != nil || st.Packed {
				t.Fatalf("state after rewrite Copy (%q): packed=%v, err=%v", stopAt, st.Packed, err)
			}
		})
	}
}

func mapsClone(in map[string][]byte) map[string][]byte {
	out := make(map[string][]byte, len(in))
	for k, v := range in {
		out[k] = slices.Clone(v)
	}
	return out
}

func TestPackDamagedZstBetweenWriteAndVerify(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	ts := time.Date(2026, 3, 3, 10, 0, 0, 0, time.UTC)

	cases := []struct {
		name    string
		rel     string
		content []byte
		damage  func(t *testing.T, path string)
	}{
		{
			name:    "corrupt_bytes",
			rel:     "proj/a.jsonl",
			content: []byte("{\"line\":\"original\"}\n"),
			damage: func(t *testing.T, path string) {
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("read zst: %v", err)
				}
				b[len(b)-1] ^= 0xff
				if err := os.WriteFile(path, b, 0o600); err != nil {
					t.Fatalf("corrupt zst: %v", err)
				}
			},
		},
		{
			name:    "valid_zst_wrong_content",
			rel:     "proj/a.jsonl",
			content: []byte("{\"line\":\"original\"}\n"),
			damage: func(t *testing.T, path string) {
				if err := os.WriteFile(path, compressZstd(t, []byte("{\"line\":\"tampered\"}\n")), 0o600); err != nil {
					t.Fatalf("replace zst: %v", err)
				}
			},
		},
		{
			name:    "truncated_empty_zst_for_empty_plain",
			rel:     "proj/a.txt",
			content: []byte{},
			damage: func(t *testing.T, path string) {
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatalf("truncate zst: %v", err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string][]byte{tc.rel: tc.content}
			dataDir, held, _, id := setupSession(t, files, ts)
			if st, err := LoadState(ctx, dataDir, id); err != nil || len(st.Files) != 1 {
				t.Fatalf("setup state: files=%v, err=%v", st.Files, err)
			}
			zstPath := filepath.Join(dataDir, "raw", id.Source, filepath.FromSlash(tc.rel)+".zst")

			err := packSession(ctx, held, dataDir, id, func(step string) error {
				if step == "write:"+tc.rel {
					tc.damage(t, zstPath)
				}
				return nil
			})
			if err == nil {
				t.Fatal("Pack succeeded with damaged .zst, want error")
			}
			assertOnlyPlain(t, dataDir, id, files)
			assertOpenMatches(t, dataDir, id, files)
			assertNoLeftovers(t, dataDir)
		})
	}
}

func TestPackCollisionWithListedZst(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	ts := time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)

	for _, order := range [][]string{
		{"proj/note.txt", "proj/note.txt.zst"},
		{"proj/note.txt.zst", "proj/note.txt"},
	} {
		t.Run(order[0]+"_first", func(t *testing.T) {
			plainBytes := []byte("plain note contents")
			zstBytes := []byte("actually a listed file ending in .zst")
			all := map[string][]byte{
				"proj/note.txt":     plainBytes,
				"proj/note.txt.zst": zstBytes,
			}
			dataDir, held, _, id := setupSession(t, all, ts)
			st, err := LoadState(ctx, dataDir, id)
			if err != nil {
				t.Fatalf("LoadState: %v", err)
			}
			var ordered []FileProgress
			for _, rel := range order {
				ordered = append(ordered, st.Files[findFile(st, rel)])
			}
			st.Files = ordered
			if err := SaveState(ctx, held, dataDir, st); err != nil {
				t.Fatalf("SaveState: %v", err)
			}

			if err := Pack(ctx, held, dataDir, id); err != nil {
				t.Fatalf("Pack: %v", err)
			}
			// note.txt must remain plain; note.txt.zst is packed as note.txt.zst.zst.
			plainPath := filepath.Join(dataDir, "raw", id.Source, "proj", "note.txt")
			gotPlain, err := os.ReadFile(plainPath)
			if err != nil || !bytes.Equal(gotPlain, plainBytes) {
				t.Fatalf("note.txt after Pack = %q, %v; want %q", gotPlain, err, plainBytes)
			}
			zstListedPath := plainPath + ".zst"
			if _, err := os.Lstat(zstListedPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("listed note.txt.zst still plain after Pack: err=%v", err)
			}
			packedListed, err := os.ReadFile(zstListedPath + ".zst")
			if err != nil || !bytes.Equal(decompressZstd(t, packedListed), zstBytes) {
				t.Fatalf("note.txt.zst.zst mismatch: err=%v", err)
			}
			assertOpenMatches(t, dataDir, id, all)

			if err := Unpack(ctx, held, dataDir, id); err != nil {
				t.Fatalf("Unpack: %v", err)
			}
			gotPlain, err = os.ReadFile(plainPath)
			if err != nil || !bytes.Equal(gotPlain, plainBytes) {
				t.Fatalf("note.txt after Unpack = %q, %v; want %q", gotPlain, err, plainBytes)
			}
			gotListed, err := os.ReadFile(zstListedPath)
			if err != nil || !bytes.Equal(gotListed, zstBytes) {
				t.Fatalf("note.txt.zst after Unpack = %q, %v; want %q", gotListed, err, zstBytes)
			}
			if _, err := os.Lstat(zstListedPath + ".zst"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("note.txt.zst.zst still exists after Unpack: err=%v", err)
			}
		})
	}
}

func TestPackLeavesWrongLengthAndMissingAlone(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	ts := time.Date(2026, 3, 5, 10, 0, 0, 0, time.UTC)

	files := map[string][]byte{
		"proj/good.jsonl":    []byte("{\"ok\":1}\n"),
		"proj/longer.jsonl":  []byte("{\"len\":1}\n"),
		"proj/missing.jsonl": []byte("{\"gone\":1}\n"),
	}
	dataDir, held, _, id := setupSession(t, files, ts)

	longerPath := filepath.Join(dataDir, "raw", id.Source, "proj", "longer.jsonl")
	longerBytes := append(slices.Clone(files["proj/longer.jsonl"]), []byte("EXTRA_TAIL\n")...)
	if err := os.WriteFile(longerPath, longerBytes, 0o600); err != nil {
		t.Fatalf("extend longer: %v", err)
	}
	if err := os.Remove(filepath.Join(dataDir, "raw", id.Source, "proj", "missing.jsonl")); err != nil {
		t.Fatalf("remove missing: %v", err)
	}

	if err := Pack(ctx, held, dataDir, id); err != nil {
		t.Fatalf("Pack: %v", err)
	}
	st, err := LoadState(ctx, dataDir, id)
	if err != nil || !st.Packed {
		t.Fatalf("state after Pack: packed=%v, err=%v", st.Packed, err)
	}
	assertOnlyZst(t, dataDir, id, map[string][]byte{"proj/good.jsonl": files["proj/good.jsonl"]})
	assertOnlyPlain(t, dataDir, id, map[string][]byte{"proj/longer.jsonl": longerBytes})
	if _, err := os.Lstat(filepath.Join(dataDir, "raw", id.Source, "proj", "missing.jsonl.zst")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing file got a .zst: err=%v", err)
	}

	// If no file can be packed, state is untouched.
	noPackFiles := map[string][]byte{"proj/only-longer.jsonl": []byte("{\"a\":1}\n")}
	dir2, held2, _, id2 := setupSession(t, noPackFiles, ts)
	p2 := filepath.Join(dir2, "raw", id2.Source, "proj", "only-longer.jsonl")
	if err := os.WriteFile(p2, []byte("{\"a\":1}\nTAIL\n"), 0o600); err != nil {
		t.Fatalf("extend only-longer: %v", err)
	}
	stPath2 := filepath.Join(dir2, "state", stateFileName(id2))
	stBefore, _ := os.ReadFile(stPath2)
	infoBefore, _ := os.Stat(stPath2)
	if err := Pack(ctx, held2, dir2, id2); err != nil {
		t.Fatalf("Pack nothing packable: %v", err)
	}
	stAfter, _ := os.ReadFile(stPath2)
	infoAfter, _ := os.Stat(stPath2)
	if !bytes.Equal(stBefore, stAfter) || !infoBefore.ModTime().Equal(infoAfter.ModTime()) {
		t.Error("Pack modified state when no file was packable")
	}
	if st2, _ := LoadState(ctx, dir2, id2); st2.Packed {
		t.Error("state became Packed=true when nothing was packed")
	}
}

func TestPackModesLeftoversAndRefusals(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	ts := time.Date(2026, 3, 6, 10, 0, 0, 0, time.UTC)

	oldMask := syscall.Umask(0)
	defer syscall.Umask(oldMask)
	dataDir, held, _, id := setupSession(t, multiFileFixture(), ts)
	if err := Pack(ctx, held, dataDir, id); err != nil {
		t.Fatalf("Pack under umask 0: %v", err)
	}
	assertModes(t, dataDir)
	assertNoLeftovers(t, dataDir)

	if err := Unpack(ctx, held, dataDir, id); err != nil {
		t.Fatalf("Unpack under umask 0: %v", err)
	}
	assertModes(t, dataDir)
	assertNoLeftovers(t, dataDir)

	// Basic argument refusals.
	if err := Pack(ctx, nil, dataDir, id); err == nil {
		t.Error("Pack accepted nil lock")
	}
	if err := Pack(ctx, held, "", id); err == nil {
		t.Error("Pack accepted empty dataDir")
	}
	if err := Pack(ctx, held, dataDir, core.SessionID{Source: "alpha", Native: "../bad"}); err == nil {
		t.Error("Pack accepted invalid SessionID")
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := Pack(cctx, held, dataDir, id); !errors.Is(err, context.Canceled) {
		t.Errorf("Pack canceled err = %v, want context.Canceled", err)
	}

	// Symlink plain file, symlink .zst target, symlink parent dir.
	for _, kind := range []string{"plain", "zst", "dir"} {
		t.Run("symlink_"+kind, func(t *testing.T) {
			d := t.TempDir()
			h := takeTestLock(t, d)
			sid := core.SessionID{Source: "alpha", Native: "s1"}
			outside := filepath.Join(t.TempDir(), "outside")
			_ = os.WriteFile(outside, []byte("secret"), 0o600)
			if err := SaveState(ctx, h, d, State{
				ID:      sid,
				Files:   []FileProgress{{Rel: "sub/a.jsonl", SourceOffset: 6, CopyLength: 6}},
				Updated: ts,
			}); err != nil {
				t.Fatalf("SaveState: %v", err)
			}
			rawDir := filepath.Join(d, "raw", "alpha")
			switch kind {
			case "plain":
				_ = os.MkdirAll(filepath.Join(rawDir, "sub"), 0o700)
				_ = os.Symlink(outside, filepath.Join(rawDir, "sub", "a.jsonl"))
			case "zst":
				_ = os.MkdirAll(filepath.Join(rawDir, "sub"), 0o700)
				_ = os.WriteFile(filepath.Join(rawDir, "sub", "a.jsonl"), []byte("secret"), 0o600)
				_ = os.Symlink(outside, filepath.Join(rawDir, "sub", "a.jsonl.zst"))
			case "dir":
				_ = os.MkdirAll(rawDir, 0o700)
				_ = os.Symlink(filepath.Dir(outside), filepath.Join(rawDir, "sub"))
			}
			if err := Pack(ctx, h, d, sid); err == nil {
				t.Errorf("Pack accepted symlink %s", kind)
			}
		})
	}
}

func TestPackFinishesPendingRewrite(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	ts := time.Date(2026, 3, 7, 10, 0, 0, 0, time.UTC)
	baseFiles := multiFileFixture()
	stopErr := errors.New("stop")

	cases := []struct {
		name          string
		unpackBetween bool
	}{
		{name: "pack_then_copy", unpackBetween: false},
		{name: "pack_unpack_then_copy", unpackBetween: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dataDir, held, src, id := setupSession(t, baseFiles, ts)
			rewritten := mapsClone(baseFiles)
			rewritten["proj/s1.jsonl"] = []byte("{\"role\":\"user\",\"text\":\"gamma rewritten\"}\n")
			src.AddRaw("s1", ts.Add(time.Minute), rewritten)
			items, err := src.List(ctx)
			if err != nil || len(items) != 1 {
				t.Fatalf("src.List: %v, len=%d", err, len(items))
			}

			_, err = copyItem(ctx, held, dataDir, src, items[0], identityScrub, func(step string) error {
				if step == "rewrite-state" {
					return stopErr
				}
				return nil
			})
			if !errors.Is(err, stopErr) {
				t.Fatalf("copyItem stop at rewrite-state: err=%v, want %v", err, stopErr)
			}

			if err := Pack(ctx, held, dataDir, id); err != nil {
				t.Fatalf("Pack: %v", err)
			}
			st, err := LoadState(ctx, dataDir, id)
			if err != nil || !st.Packed {
				t.Fatalf("state after Pack: packed=%v, err=%v", st.Packed, err)
			}
			wantAfterPack := map[string][]byte{
				"proj/s1.jsonl.prev-1":         baseFiles["proj/s1.jsonl"],
				"proj/subagents/agent-1.jsonl": baseFiles["proj/subagents/agent-1.jsonl"],
				"proj/note.txt":                baseFiles["proj/note.txt"],
			}
			assertOpenMatches(t, dataDir, id, wantAfterPack)
			assertOnlyZst(t, dataDir, id, wantAfterPack)
			rawBase := filepath.Join(dataDir, "raw", id.Source, "proj", "s1.jsonl")
			if _, err := os.Lstat(rawBase); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("plain proj/s1.jsonl still exists after Pack: err=%v", err)
			}
			if _, err := os.Lstat(rawBase + ".zst"); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("proj/s1.jsonl.zst exists after Pack: err=%v", err)
			}
			assertNoLeftovers(t, dataDir)

			if tc.unpackBetween {
				if err := Unpack(ctx, held, dataDir, id); err != nil {
					t.Fatalf("Unpack: %v", err)
				}
				st, err = LoadState(ctx, dataDir, id)
				if err != nil || st.Packed {
					t.Fatalf("state after Unpack: packed=%v, err=%v", st.Packed, err)
				}
				assertOpenMatches(t, dataDir, id, wantAfterPack)
				assertOnlyPlain(t, dataDir, id, wantAfterPack)
				assertNoLeftovers(t, dataDir)
			}

			changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub)
			if err != nil || !changed {
				t.Fatalf("Copy after Pack: changed=%v, err=%v", changed, err)
			}
			wantAfterCopy := mapsClone(rewritten)
			wantAfterCopy["proj/s1.jsonl.prev-1"] = baseFiles["proj/s1.jsonl"]
			assertOpenMatches(t, dataDir, id, wantAfterCopy)
			assertOnlyPlain(t, dataDir, id, wantAfterCopy)
			if _, err := os.Lstat(rawBase + ".prev-2"); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("unexpected prev-2 after Copy: err=%v", err)
			}
			st, err = LoadState(ctx, dataDir, id)
			if err != nil || st.Packed {
				t.Fatalf("state after Copy: packed=%v, err=%v", st.Packed, err)
			}
			assertNoLeftovers(t, dataDir)
		})
	}
}

func TestUnfinished(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	ts := time.Date(2026, 3, 8, 10, 0, 0, 0, time.UTC)
	stopErr := errors.New("stop")

	t.Run("not_marked", func(t *testing.T) {
		dataDir, _, _, id := setupSession(t, map[string][]byte{"proj/a.jsonl": []byte("{\"ok\":1}\n")}, ts)
		st, err := LoadState(ctx, dataDir, id)
		if err != nil {
			t.Fatal(err)
		}
		if st.Packed || Unfinished(dataDir, st) {
			t.Fatalf("Unfinished = true for unpacked state (packed=%v)", st.Packed)
		}
	})

	t.Run("marked_and_all_packed", func(t *testing.T) {
		dataDir, held, _, id := setupSession(t, multiFileFixture(), ts)
		if err := Pack(ctx, held, dataDir, id); err != nil {
			t.Fatal(err)
		}
		st, err := LoadState(ctx, dataDir, id)
		if err != nil {
			t.Fatal(err)
		}
		if !st.Packed || Unfinished(dataDir, st) {
			t.Fatalf("Unfinished = true for fully packed state (packed=%v)", st.Packed)
		}
	})

	t.Run("marked_with_plain_file", func(t *testing.T) {
		dataDir, held, _, id := setupSession(t, map[string][]byte{"proj/a.jsonl": []byte("{\"ok\":1}\n")}, ts)
		err := packSession(ctx, held, dataDir, id, func(step string) error {
			if step == "state" {
				return stopErr
			}
			return nil
		})
		if !errors.Is(err, stopErr) {
			t.Fatalf("packSession err = %v, want %v", err, stopErr)
		}
		st, err := LoadState(ctx, dataDir, id)
		if err != nil {
			t.Fatal(err)
		}
		if !st.Packed || !Unfinished(dataDir, st) {
			t.Fatalf("Unfinished = false for marked state with plain file (packed=%v)", st.Packed)
		}
	})

	t.Run("marked_with_plain_file_another_length", func(t *testing.T) {
		dataDir, held, _, id := setupSession(t, map[string][]byte{"proj/a.jsonl": []byte("{\"ok\":1}\n")}, ts)
		err := packSession(ctx, held, dataDir, id, func(step string) error {
			if step == "state" {
				return stopErr
			}
			return nil
		})
		if !errors.Is(err, stopErr) {
			t.Fatalf("packSession err = %v, want %v", err, stopErr)
		}
		plainPath := filepath.Join(dataDir, "raw", id.Source, "proj", "a.jsonl")
		if err := os.WriteFile(plainPath, []byte("{\"ok\":1}\nextra\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := LoadState(ctx, dataDir, id)
		if err != nil {
			t.Fatal(err)
		}
		if !st.Packed || Unfinished(dataDir, st) {
			t.Fatalf("Unfinished = true for plain file of another length (packed=%v)", st.Packed)
		}
	})

	t.Run("marked_with_two_files_one_packed_one_plain", func(t *testing.T) {
		files := map[string][]byte{
			"proj/a.jsonl": []byte("{\"one\":1}\n"),
			"proj/b.jsonl": []byte("{\"two\":2}\n"),
		}
		dataDir, held, _, id := setupSession(t, files, ts)
		err := packSession(ctx, held, dataDir, id, func(step string) error {
			if len(step) > 7 && step[:7] == "remove:" {
				return stopErr
			}
			return nil
		})
		if !errors.Is(err, stopErr) {
			t.Fatalf("packSession err = %v, want %v", err, stopErr)
		}
		st, err := LoadState(ctx, dataDir, id)
		if err != nil {
			t.Fatal(err)
		}
		if !st.Packed || !Unfinished(dataDir, st) {
			t.Fatalf("Unfinished = false for partially packed session (packed=%v)", st.Packed)
		}
	})

	t.Run("marked_with_listed_zst_collision", func(t *testing.T) {
		all := map[string][]byte{
			"proj/note.txt":     []byte("plain note contents"),
			"proj/note.txt.zst": []byte("actually a listed file ending in .zst"),
		}
		dataDir, held, _, id := setupSession(t, all, ts)
		if err := Pack(ctx, held, dataDir, id); err != nil {
			t.Fatal(err)
		}
		st, err := LoadState(ctx, dataDir, id)
		if err != nil {
			t.Fatal(err)
		}
		if !st.Packed || Unfinished(dataDir, st) {
			t.Fatalf("Unfinished = true for listed .zst collision (packed=%v)", st.Packed)
		}
	})

	t.Run("marked_with_symlink_plain", func(t *testing.T) {
		dataDir, held, _, id := setupSession(t, map[string][]byte{"proj/a.jsonl": []byte("{\"ok\":1}\n")}, ts)
		st, err := LoadState(ctx, dataDir, id)
		if err != nil {
			t.Fatal(err)
		}
		st.Packed = true
		if err := SaveState(ctx, held, dataDir, st); err != nil {
			t.Fatal(err)
		}
		plainPath := filepath.Join(dataDir, "raw", id.Source, "proj", "a.jsonl")
		target := filepath.Join(t.TempDir(), "target.jsonl")
		if err := os.WriteFile(target, []byte("{\"ok\":1}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(plainPath); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, plainPath); err != nil {
			t.Fatal(err)
		}
		if Unfinished(dataDir, st) {
			t.Fatal("Unfinished = true for symlink plain file")
		}
	})

	t.Run("empty_dir_or_invalid_id", func(t *testing.T) {
		st := State{ID: core.SessionID{Source: "alpha", Native: "s1"}, Packed: true}
		if Unfinished("", st) {
			t.Fatal("Unfinished = true for empty dataDir")
		}
		bad := State{ID: core.SessionID{Source: "alpha", Native: "../bad"}, Packed: true}
		if Unfinished(t.TempDir(), bad) {
			t.Fatal("Unfinished = true for invalid session ID")
		}
	})
}
