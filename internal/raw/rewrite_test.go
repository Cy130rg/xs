package raw

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"xs/internal/core"
	"xs/internal/lock"
	"xs/internal/source/fake"
	"xs/internal/testkit"
)

const testSecretKey = "MADEUP_KEY_778899"

func replaceScrub(old, repl string) ScrubFunc {
	o, r := []byte(old), []byte(repl)
	return func(data []byte) ([]byte, error) {
		return bytes.ReplaceAll(data, o, r), nil
	}
}

func setupRewriteFixture(t *testing.T, packed bool, key string) (string, *lock.Held, *fake.Source, core.SessionID, map[string][]byte) {
	t.Helper()
	ctx := context.Background()
	ts := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	prevLine := fmt.Sprintf("{\"role\":\"user\",\"text\":\"old %s line\"}\n", key)
	curLines := fmt.Sprintf("{\"role\":\"user\",\"text\":\"cur %s one\"}\n{\"role\":\"assistant\",\"text\":\"cur two\"}\n", key)
	side := []byte(fmt.Sprintf("note with %s inside", key))

	dataDir, held, src, id := setupSession(t, map[string][]byte{
		"proj/s1.jsonl": []byte(prevLine),
		"proj/note.txt": side,
	}, ts)
	// Rewrite source s1.jsonl so Copy creates proj/s1.jsonl.prev-1.
	src.AddRaw("s1", ts.Add(time.Minute), map[string][]byte{
		"proj/s1.jsonl": []byte(curLines),
		"proj/note.txt": side,
	})
	items, err := src.List(ctx)
	if err != nil {
		t.Fatalf("src.List: %v", err)
	}
	if _, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil {
		t.Fatalf("Copy rewrite: %v", err)
	}
	if packed {
		if err := Pack(ctx, held, dataDir, id); err != nil {
			t.Fatalf("Pack: %v", err)
		}
	}
	want := map[string][]byte{
		"proj/s1.jsonl":        []byte(curLines),
		"proj/s1.jsonl.prev-1": []byte(prevLine),
		"proj/note.txt":        side,
	}
	return dataDir, held, src, id, want
}

func unpackAllZstForScan(t *testing.T, dataDir string) string {
	t.Helper()
	dst := t.TempDir()
	err := filepath.WalkDir(dataDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".zst") {
			return err
		}
		zdata, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dataDir, path)
		if err != nil {
			return err
		}
		outPath := filepath.Join(dst, strings.TrimSuffix(rel, ".zst"))
		if err := os.MkdirAll(filepath.Dir(outPath), 0o700); err != nil {
			return err
		}
		return os.WriteFile(outPath, decompressZstd(t, zdata), 0o600)
	})
	if err != nil {
		t.Fatalf("unpackAllZstForScan: %v", err)
	}
	return dst
}

func scrubbedMap(in map[string][]byte, scrub ScrubFunc) map[string][]byte {
	out := make(map[string][]byte, len(in))
	for k, v := range in {
		b, err := scrub(slices.Clone(v))
		if err != nil {
			return nil
		}
		out[k] = b
	}
	return out
}

type fileSnap struct {
	ino  uint64
	data []byte
}

func snapshotDir(t *testing.T, dir string) map[string]fileSnap {
	t.Helper()
	snaps := map[string]fileSnap{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		snaps[rel] = fileSnap{ino: info.Sys().(*syscall.Stat_t).Ino, data: data}
		return nil
	})
	if err != nil {
		t.Fatalf("snapshotDir: %v", err)
	}
	return snaps
}

func TestRewritePlainAndPacked(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	scrub := replaceScrub(testSecretKey, "[R]")

	for _, packed := range []bool{false, true} {
		name := "plain"
		if packed {
			name = "packed"
		}
		t.Run(name, func(t *testing.T) {
			oldMask := syscall.Umask(0)
			defer syscall.Umask(oldMask)
			dataDir, held, _, id, orig := setupRewriteFixture(t, packed, testSecretKey)
			before, err := LoadState(ctx, dataDir, id)
			if err != nil {
				t.Fatalf("LoadState before: %v", err)
			}

			if err := Rewrite(ctx, held, dataDir, id, scrub); err != nil {
				t.Fatalf("Rewrite: %v", err)
			}
			after, err := LoadState(ctx, dataDir, id)
			if err != nil {
				t.Fatalf("LoadState after: %v", err)
			}
			if !after.Updated.Equal(before.Updated) || after.Packed != packed {
				t.Fatalf("state metadata changed: updated %v->%v, packed %v->%v", before.Updated, after.Updated, packed, after.Packed)
			}
			for _, bf := range before.Files {
				af := after.Files[findFile(after, bf.Rel)]
				if af.SourceOffset != bf.SourceOffset || af.HeadHash != bf.HeadHash || af.HeadLen != bf.HeadLen {
					t.Errorf("%s source metadata changed: %+v -> %+v", bf.Rel, bf, af)
				}
				if af.NewLength != 0 || af.NewHash != "" {
					t.Errorf("%s pending fields left behind: %+v", bf.Rel, af)
				}
			}

			want := scrubbedMap(orig, scrub)
			assertOpenMatches(t, dataDir, id, want)
			if packed {
				assertOnlyZst(t, dataDir, id, want)
				unpackedDir := unpackAllZstForScan(t, dataDir)
				testkit.NoSecretIn(t, unpackedDir, testSecretKey)
			} else {
				assertOnlyPlain(t, dataDir, id, want)
			}
			testkit.NoSecretIn(t, dataDir, testSecretKey)
			assertModes(t, dataDir)
			assertNoLeftovers(t, dataDir)
		})
	}
}

func TestRewriteUnchangedSameInode(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	scrub := replaceScrub(testSecretKey, "[R]")

	for _, packed := range []bool{false, true} {
		name := "plain"
		if packed {
			name = "packed"
		}
		t.Run(name, func(t *testing.T) {
			dataDir, held, _, id, orig := setupRewriteFixture(t, packed, "NO_MATCH_TOKEN")
			before := snapshotDir(t, dataDir)

			if err := Rewrite(ctx, held, dataDir, id, scrub); err != nil {
				t.Fatalf("Rewrite: %v", err)
			}
			after := snapshotDir(t, dataDir)
			if len(before) != len(after) {
				t.Fatalf("file count changed: %d -> %d", len(before), len(after))
			}
			for rel, b := range before {
				a, ok := after[rel]
				if !ok {
					t.Fatalf("file disappeared: %s", rel)
				}
				if (!packed && a.ino != b.ino) || !bytes.Equal(a.data, b.data) {
					t.Errorf("%s changed: ino %d->%d, bytesEqual=%v", rel, b.ino, a.ino, bytes.Equal(a.data, b.data))
				}
			}
			assertOpenMatches(t, dataDir, id, orig)
		})
	}
}

func TestRewriteScrubBehaviors(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()

	t.Run("shorter_and_longer", func(t *testing.T) {
		for _, tc := range []struct{ name, repl string }{
			{"shorter", "X"},
			{"longer", "LONG_REDACTED_REPLACEMENT_0123456789"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				scrub := replaceScrub(testSecretKey, tc.repl)
				dataDir, held, _, id, orig := setupRewriteFixture(t, false, testSecretKey)
				if err := Rewrite(ctx, held, dataDir, id, scrub); err != nil {
					t.Fatalf("Rewrite: %v", err)
				}
				want := scrubbedMap(orig, scrub)
				assertOpenMatches(t, dataDir, id, want)
				testkit.NoSecretIn(t, dataDir, testSecretKey)
				st, _ := LoadState(ctx, dataDir, id)
				for rel, b := range want {
					if got := st.Files[findFile(st, rel)].CopyLength; got != int64(len(b)) {
						t.Errorf("%s CopyLength = %d, want %d", rel, got, len(b))
					}
				}
			})
		}
	})

	t.Run("failing_scrub_plain_and_packed", func(t *testing.T) {
		for _, packed := range []bool{false, true} {
			name := "plain"
			if packed {
				name = "packed"
			}
			t.Run(name, func(t *testing.T) {
				dataDir, held, _, id, orig := setupRewriteFixture(t, packed, testSecretKey)
				before, _ := LoadState(ctx, dataDir, id)
				failErr := errors.New("boom")
				err := Rewrite(ctx, held, dataDir, id, func(b []byte) ([]byte, error) {
					if bytes.Contains(b, []byte("cur two")) {
						return nil, failErr
					}
					return bytes.ReplaceAll(b, []byte(testSecretKey), []byte("OK")), nil
				})
				if !errors.Is(err, failErr) || !strings.Contains(err.Error(), id.String()) || !strings.Contains(err.Error(), "proj/s1.jsonl") {
					t.Fatalf("Rewrite err = %v, want boom naming %s and proj/s1.jsonl", err, id)
				}
				if strings.Contains(err.Error(), testSecretKey) {
					t.Fatalf("error leaked secret: %v", err)
				}
				// Failing file kept old bytes and length; other files were rewritten.
				want := scrubbedMap(orig, replaceScrub(testSecretKey, "OK"))
				want["proj/s1.jsonl"] = orig["proj/s1.jsonl"]
				assertOpenMatches(t, dataDir, id, want)
				after, _ := LoadState(ctx, dataDir, id)
				if got, wantLen := after.Files[findFile(after, "proj/s1.jsonl")].CopyLength, before.Files[findFile(before, "proj/s1.jsonl")].CopyLength; got != wantLen {
					t.Errorf("failing file CopyLength = %d, want %d", got, wantLen)
				}
				if after.Packed != packed {
					t.Errorf("packed = %v, want %v", after.Packed, packed)
				}
				assertNoLeftovers(t, dataDir)
			})
		}
	})

	t.Run("nondeterministic_scrub", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			repl func(int64) string
		}{
			{"different_length", func(n int64) string { return strings.Repeat("Z", int(n)+1) }},
			{"same_length_different_bytes", func(n int64) string {
				if n == 1 {
					return "AAAAAAAAAAAAAAAAA"
				}
				return "BBBBBBBBBBBBBBBBB"
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ts := time.Date(2026, 5, 2, 10, 0, 0, 0, time.UTC)
				orig := map[string][]byte{"proj/s1.jsonl": []byte("{\"k\":\"" + testSecretKey + "\"}\n")}
				dataDir, held, _, id := setupSession(t, orig, ts)
				before, _ := LoadState(ctx, dataDir, id)
				var calls atomic.Int64
				err := Rewrite(ctx, held, dataDir, id, func(b []byte) ([]byte, error) {
					n := calls.Add(1)
					return bytes.ReplaceAll(b, []byte(testSecretKey), []byte(tc.repl(n))), nil
				})
				if err == nil || !strings.Contains(err.Error(), id.String()) || !strings.Contains(err.Error(), "proj/s1.jsonl") {
					t.Fatalf("Rewrite err = %v, want error naming %s and proj/s1.jsonl", err, id)
				}
				if strings.Contains(err.Error(), testSecretKey) {
					t.Fatalf("error leaked secret: %v", err)
				}
				assertOnlyPlain(t, dataDir, id, orig)
				after, _ := LoadState(ctx, dataDir, id)
				if !reflect.DeepEqual(after.Files, before.Files) {
					t.Fatalf("state files changed:\nbefore=%+v\nafter=%+v", before.Files, after.Files)
				}
				assertNoLeftovers(t, dataDir)
			})
		}
	})
}

func TestRewriteStopAtEveryStep(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	stopErr := errors.New("stop")

	for _, packed := range []bool{false, true} {
		for _, tc := range []struct{ name, repl string }{
			{"shorter", "R"},
			{"longer", "LONGER_REDACTED_VALUE_1234567890"},
		} {
			mode := "plain"
			if packed {
				mode = "packed"
			}
			t.Run(mode+"_"+tc.name, func(t *testing.T) {
				scrub := replaceScrub(testSecretKey, tc.repl)

				var steps []string
				dDir, dHeld, _, dID, _ := setupRewriteFixture(t, packed, testSecretKey)
				if err := rewriteSession(ctx, dHeld, dDir, dID, scrub, func(s string) error {
					steps = append(steps, s)
					return nil
				}); err != nil {
					t.Fatalf("discover rewrite steps: %v", err)
				}
				if len(steps) == 0 {
					t.Fatal("no steps recorded")
				}

				for _, stopAt := range steps {
					t.Run(stopAt, func(t *testing.T) {
						// A: stop, then run Rewrite again.
						dataDir, held, _, id, orig := setupRewriteFixture(t, packed, testSecretKey)
						err := rewriteSession(ctx, held, dataDir, id, scrub, func(s string) error {
							if s == stopAt {
								return stopErr
							}
							return nil
						})
						if !errors.Is(err, stopErr) {
							t.Fatalf("stop at %q: err=%v, want %v", stopAt, err, stopErr)
						}
						if err := Rewrite(ctx, held, dataDir, id, scrub); err != nil {
							t.Fatalf("second Rewrite after %q: %v", stopAt, err)
						}
						want := scrubbedMap(orig, scrub)
						assertOpenMatches(t, dataDir, id, want)
						if packed && stopAt == "pack" {
							assertOnlyZst(t, dataDir, id, want)
							testkit.NoSecretIn(t, unpackAllZstForScan(t, dataDir), testSecretKey)
						} else if st, err := LoadState(ctx, dataDir, id); err != nil {
							t.Fatalf("LoadState after second Rewrite: %v", err)
						} else if st.Packed {
							assertOnlyZst(t, dataDir, id, want)
							testkit.NoSecretIn(t, unpackAllZstForScan(t, dataDir), testSecretKey)
						} else {
							assertOnlyPlain(t, dataDir, id, want)
						}
						testkit.NoSecretIn(t, dataDir, testSecretKey)
						assertNoLeftovers(t, dataDir)
						rawState, err := os.ReadFile(filepath.Join(dataDir, "state", stateFileName(id)))
						if err != nil {
							t.Fatalf("read state: %v", err)
						}
						if bytes.Contains(rawState, []byte("new_hash")) {
							t.Fatalf("stale new_hash left in state after %q: %s", stopAt, rawState)
						}

						// B: stop, then grow source and run Copy with the new scrub.
						gDir, gHeld, gSrc, gID, gOrig := setupRewriteFixture(t, packed, testSecretKey)
						if err := rewriteSession(ctx, gHeld, gDir, gID, scrub, func(s string) error {
							if s == stopAt {
								return stopErr
							}
							return nil
						}); !errors.Is(err, stopErr) {
							t.Fatalf("stop (grow) at %q: %v", stopAt, err)
						}
						extra := fmt.Sprintf("{\"role\":\"user\",\"text\":\"grew %s\"}\n", testSecretKey)
						extraScrubbed, _ := scrub([]byte(extra))
						gSrc.AddRaw("s1", time.Date(2026, 5, 1, 13, 0, 0, 0, time.UTC), map[string][]byte{
							"proj/s1.jsonl": append(slices.Clone(gOrig["proj/s1.jsonl"]), []byte(extra)...),
							"proj/note.txt": gOrig["proj/note.txt"],
						})
						items, _ := gSrc.List(ctx)
						if changed, err := Copy(ctx, gHeld, gDir, gSrc, items[0], scrub); err != nil || !changed {
							t.Fatalf("Copy grown after %q = %v, %v", stopAt, changed, err)
						}
						got := readAllFromOpener(t, Open(gDir, gID), "proj/s1.jsonl")
						optOld := append(slices.Clone(gOrig["proj/s1.jsonl"]), extraScrubbed...)
						optNew := append(slices.Clone(want["proj/s1.jsonl"]), extraScrubbed...)
						if !bytes.Equal(got, optOld) && !bytes.Equal(got, optNew) {
							t.Fatalf("after stop %q + Copy:\ngot:     %q\nwantOld: %q\nwantNew: %q", stopAt, got, optOld, optNew)
						}
						assertNoLeftovers(t, gDir)
					})
				}
			})
		}
	}
}

func TestRewriteAfterInterruptedCopy(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	scrub := replaceScrub(testSecretKey, "[R]")
	stopErr := errors.New("stop")
	ts := time.Date(2026, 5, 3, 10, 0, 0, 0, time.UTC)

	t.Run("after_rewrite_state", func(t *testing.T) {
		oldText := []byte("{\"n\":1,\"k\":\"" + testSecretKey + "\"}\n")
		newText := []byte("{\"n\":9,\"k\":\"" + testSecretKey + "\"}\n")
		dataDir, held, src, id := setupSession(t, map[string][]byte{"proj/s1.jsonl": oldText}, ts)
		src.AddRaw("s1", ts.Add(time.Minute), map[string][]byte{"proj/s1.jsonl": newText})
		items, _ := src.List(ctx)
		if _, err := copyItem(ctx, held, dataDir, src, items[0], identityScrub, func(s string) error {
			if s == "rewrite-state" {
				return stopErr
			}
			return nil
		}); !errors.Is(err, stopErr) {
			t.Fatalf("copyItem stop: %v", err)
		}
		if err := Rewrite(ctx, held, dataDir, id, scrub); err != nil {
			t.Fatalf("Rewrite: %v", err)
		}
		wantPrev, _ := scrub(oldText)
		if got := readAllFromOpener(t, Open(dataDir, id), "proj/s1.jsonl.prev-1"); !bytes.Equal(got, wantPrev) {
			t.Fatalf("prev-1 = %q, want %q", got, wantPrev)
		}
		testkit.NoSecretIn(t, dataDir, testSecretKey)
		assertNoLeftovers(t, dataDir)
	})

	t.Run("after_write_jsonl_initial_and_append", func(t *testing.T) {
		line1 := []byte("{\"n\":1,\"k\":\"" + testSecretKey + "\"}\n")
		line2 := []byte("{\"n\":2,\"k\":\"" + testSecretKey + "\"}\n")
		for _, appendCase := range []bool{false, true} {
			name := "initial"
			if appendCase {
				name = "append"
			}
			t.Run(name, func(t *testing.T) {
				dataDir := t.TempDir()
				held := takeTestLock(t, dataDir)
				src := fake.New("alpha", false)
				full := line1
				if appendCase {
					src.AddRaw("s1", ts, map[string][]byte{"proj/s1.jsonl": line1})
					items, _ := src.List(ctx)
					if _, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil {
						t.Fatalf("Copy initial: %v", err)
					}
					full = append(slices.Clone(line1), line2...)
				}
				src.AddRaw("s1", ts.Add(time.Minute), map[string][]byte{"proj/s1.jsonl": full})
				items, _ := src.List(ctx)
				if _, err := copyItem(ctx, held, dataDir, src, items[0], identityScrub, func(s string) error {
					if s == "write" {
						return stopErr
					}
					return nil
				}); !errors.Is(err, stopErr) {
					t.Fatalf("copyItem stop: %v", err)
				}
				if err := Rewrite(ctx, held, dataDir, items[0].ID, scrub); err != nil {
					t.Fatalf("Rewrite: %v", err)
				}
				testkit.NoSecretIn(t, dataDir, testSecretKey)
				if changed, err := Copy(ctx, held, dataDir, src, items[0], scrub); err != nil || !changed {
					t.Fatalf("Copy resume = %v, %v", changed, err)
				}
				want, _ := scrub(full)
				if got := readAllFromOpener(t, Open(dataDir, items[0].ID), "proj/s1.jsonl"); !bytes.Equal(got, want) {
					t.Fatalf("s1.jsonl = %q, want %q", got, want)
				}
				testkit.NoSecretIn(t, dataDir, testSecretKey)
			})
		}
	})

	t.Run("after_write_side_initial_and_update", func(t *testing.T) {
		v1 := []byte("side v1 " + testSecretKey)
		v2 := []byte("side v2 updated " + testSecretKey)
		for _, update := range []bool{false, true} {
			name := "initial"
			if update {
				name = "update"
			}
			t.Run(name, func(t *testing.T) {
				dataDir := t.TempDir()
				held := takeTestLock(t, dataDir)
				src := fake.New("alpha", false)
				target := v1
				if update {
					src.AddRaw("s1", ts, map[string][]byte{"proj/side.txt": v1})
					items, _ := src.List(ctx)
					if _, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil {
						t.Fatalf("Copy initial: %v", err)
					}
					target = v2
				}
				src.AddRaw("s1", ts.Add(time.Minute), map[string][]byte{"proj/side.txt": target})
				items, _ := src.List(ctx)
				if _, err := copyItem(ctx, held, dataDir, src, items[0], identityScrub, func(s string) error {
					if s == "write" {
						return stopErr
					}
					return nil
				}); !errors.Is(err, stopErr) {
					t.Fatalf("copyItem stop: %v", err)
				}
				if err := Rewrite(ctx, held, dataDir, items[0].ID, scrub); err != nil {
					t.Fatalf("Rewrite: %v", err)
				}
				testkit.NoSecretIn(t, dataDir, testSecretKey)
				want, _ := scrub(target)
				if got := readAllFromOpener(t, Open(dataDir, items[0].ID), "proj/side.txt"); !bytes.Equal(got, want) {
					t.Fatalf("side.txt after Rewrite = %q, want %q", got, want)
				}
				if _, err := Copy(ctx, held, dataDir, src, items[0], scrub); err != nil {
					t.Fatalf("Copy resume: %v", err)
				}
				if got := readAllFromOpener(t, Open(dataDir, items[0].ID), "proj/side.txt"); !bytes.Equal(got, want) {
					t.Fatalf("side.txt after Copy = %q, want %q", got, want)
				}
			})
		}
	})
}

func TestRewriteErrorsAndNoLoss(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	scrub := replaceScrub(testSecretKey, "[R]")
	ts := time.Date(2026, 5, 4, 10, 0, 0, 0, time.UTC)

	t.Run("missing_and_short_files", func(t *testing.T) {
		orig := map[string][]byte{
			"proj/ok.jsonl":      []byte("{\"k\":\"" + testSecretKey + "\"}\n"),
			"proj/missing.jsonl": []byte("{\"m\":1}\n"),
			"proj/short.jsonl":   []byte("{\"s\":\"0123456789\"}\n"),
		}
		dataDir, held, _, id := setupSession(t, orig, ts)
		st, _ := LoadState(ctx, dataDir, id)
		st.Files = append(st.Files, FileProgress{Rel: "proj/skip.jsonl", CopyLength: 0})
		if err := SaveState(ctx, held, dataDir, st); err != nil {
			t.Fatalf("SaveState: %v", err)
		}
		if err := os.Remove(filepath.Join(dataDir, "raw", id.Source, "proj", "missing.jsonl")); err != nil {
			t.Fatalf("remove missing: %v", err)
		}
		shortData := []byte("{\"s\":1}\n")
		if err := os.WriteFile(filepath.Join(dataDir, "raw", id.Source, "proj", "short.jsonl"), shortData, 0o600); err != nil {
			t.Fatalf("shorten: %v", err)
		}

		err := Rewrite(ctx, held, dataDir, id, scrub)
		if err == nil || !strings.Contains(err.Error(), "proj/missing.jsonl") || !strings.Contains(err.Error(), "proj/short.jsonl") {
			t.Fatalf("Rewrite err = %v, want missing and short files named", err)
		}
		if strings.Contains(err.Error(), "proj/skip.jsonl") {
			t.Fatalf("skip.jsonl with CopyLength 0 should not error: %v", err)
		}
		wantOK, _ := scrub(orig["proj/ok.jsonl"])
		assertOnlyPlain(t, dataDir, id, map[string][]byte{
			"proj/ok.jsonl":    wantOK,
			"proj/short.jsonl": shortData,
		})
	})

	t.Run("damaged_zst", func(t *testing.T) {
		for _, kind := range []string{"corrupt", "empty", "wrong_len"} {
			t.Run(kind, func(t *testing.T) {
				orig := map[string][]byte{
					"proj/bad.jsonl": []byte("{\"k\":\"" + testSecretKey + "\"}\n"),
					"proj/ok.txt":    []byte("good side file"),
				}
				dataDir, held, _, id := setupSession(t, orig, ts)
				if err := Pack(ctx, held, dataDir, id); err != nil {
					t.Fatalf("Pack: %v", err)
				}
				zstPath := filepath.Join(dataDir, "raw", id.Source, "proj", "bad.jsonl.zst")
				switch kind {
				case "corrupt":
					b, _ := os.ReadFile(zstPath)
					b[len(b)-1] ^= 0xff
					_ = os.WriteFile(zstPath, b, 0o600)
				case "empty":
					_ = os.WriteFile(zstPath, nil, 0o600)
				case "wrong_len":
					_ = os.WriteFile(zstPath, compressZstd(t, []byte("different")), 0o600)
				}
				err := Rewrite(ctx, held, dataDir, id, scrub)
				if err == nil || !strings.Contains(err.Error(), "proj/bad.jsonl.zst") {
					t.Fatalf("Rewrite err = %v, want error naming proj/bad.jsonl.zst", err)
				}
				if _, statErr := os.Lstat(zstPath); statErr != nil {
					t.Fatalf("damaged .zst deleted: %v", statErr)
				}
				if got := readAllFromOpener(t, Open(dataDir, id), "proj/ok.txt"); !bytes.Equal(got, orig["proj/ok.txt"]) {
					t.Fatalf("ok.txt lost: %q", got)
				}
			})
		}
	})

	t.Run("refusals_and_no_state", func(t *testing.T) {
		dataDir := t.TempDir()
		held := takeTestLock(t, dataDir)
		id := core.SessionID{Source: "alpha", Native: "s1"}

		if err := Rewrite(ctx, nil, dataDir, id, identityScrub); err == nil {
			t.Error("accepted nil lock")
		}
		if err := Rewrite(ctx, held, dataDir, id, nil); err == nil {
			t.Error("accepted nil scrub")
		}
		if err := Rewrite(ctx, held, "", id, identityScrub); err == nil {
			t.Error("accepted empty dataDir")
		}
		if err := Rewrite(ctx, held, dataDir, core.SessionID{Source: "alpha", Native: "../bad"}, identityScrub); err == nil {
			t.Error("accepted invalid id")
		}
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		if err := Rewrite(cctx, held, dataDir, id, identityScrub); !errors.Is(err, context.Canceled) {
			t.Errorf("canceled err = %v, want context.Canceled", err)
		}
		if err := Rewrite(ctx, held, dataDir, id, identityScrub); err != nil {
			t.Errorf("missing state err = %v, want nil", err)
		}
		if _, err := os.Lstat(filepath.Join(dataDir, "state")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("missing state created state dir: %v", err)
		}

		// Symlink plain file refused.
		outside := filepath.Join(t.TempDir(), "outside")
		_ = os.WriteFile(outside, []byte("secret"), 0o600)
		_ = os.MkdirAll(filepath.Join(dataDir, "raw", id.Source, "proj"), 0o700)
		_ = os.Symlink(outside, filepath.Join(dataDir, "raw", id.Source, "proj", "sym.jsonl"))
		if err := SaveState(ctx, held, dataDir, State{ID: id, Files: []FileProgress{{Rel: "proj/sym.jsonl", CopyLength: 6}}, Updated: ts}); err != nil {
			t.Fatalf("SaveState: %v", err)
		}
		if err := Rewrite(ctx, held, dataDir, id, scrub); err == nil || !strings.Contains(err.Error(), "proj/sym.jsonl") {
			t.Errorf("symlink err = %v, want error naming proj/sym.jsonl", err)
		}
	})
}

func TestRewriteChunking(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	ts := time.Date(2026, 5, 5, 10, 0, 0, 0, time.UTC)

	line := strings.Repeat("a", 1023) + "\n"
	big := []byte(strings.Repeat(line, 9000)) // ~9.2 MB (> 8 MB chunkSize)
	side := bytes.Repeat([]byte("s"), 50000)
	dataDir, held, src, id := setupSession(t, map[string][]byte{
		"proj/s1.jsonl": big,
		"proj/side.txt": side,
	}, ts)
	src.AddRaw("s1", ts.Add(time.Minute), map[string][]byte{
		"proj/s1.jsonl": big,
		"proj/side.txt": side,
	})
	// Force a prev-1 by altering head bytes of s1.jsonl.
	big2 := slices.Clone(big)
	big2[0] = 'b'
	src.AddRaw("s1", ts.Add(2*time.Minute), map[string][]byte{
		"proj/s1.jsonl": big2,
		"proj/side.txt": side,
	})
	items, _ := src.List(ctx)
	if _, err := Copy(ctx, held, dataDir, src, items[0], identityScrub); err != nil {
		t.Fatalf("Copy rewrite: %v", err)
	}

	var calls [][]byte
	err := Rewrite(ctx, held, dataDir, id, func(b []byte) ([]byte, error) {
		calls = append(calls, slices.Clone(b))
		return b, nil
	})
	if err != nil {
		t.Fatalf("Rewrite: %v", err)
	}
	jsonlCalls, sideCalls := 0, 0
	for _, c := range calls {
		if bytes.Equal(c, side) {
			sideCalls++
			continue
		}
		jsonlCalls++
		if len(c) == 0 || c[len(c)-1] != '\n' {
			t.Fatalf("jsonl chunk not whole-line terminated (len=%d)", len(c))
		}
	}
	if jsonlCalls < 4 {
		t.Fatalf("expected >=4 jsonl chunks across s1.jsonl and prev-1, got %d", jsonlCalls)
	}
	if sideCalls != 1 {
		t.Fatalf("expected 1 side file call, got %d", sideCalls)
	}
}

func TestRewriteThenCopyTwoStops(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	stopErr := errors.New("stop")
	ts := time.Date(2026, 5, 1, 14, 0, 0, 0, time.UTC)

	for _, tc := range []struct{ name, repl string }{
		{"shorter", "R"},
		{"longer", "LONGER_REDACTED_VALUE_1234567890"},
	} {
		for _, withRewrite := range []bool{false, true} {
			recovery := "copy"
			if withRewrite {
				recovery = "rewrite_then_copy"
			}
			t.Run(tc.name+"_"+recovery, func(t *testing.T) {
				scrub := replaceScrub(testSecretKey, tc.repl)
				dataDir, held, src, id, orig := setupRewriteFixture(t, false, testSecretKey)

				if err := rewriteSession(ctx, held, dataDir, id, scrub, func(s string) error {
					if s == "write:proj/s1.jsonl" {
						return stopErr
					}
					return nil
				}); !errors.Is(err, stopErr) {
					t.Fatalf("rewriteSession stop: err = %v, want %v", err, stopErr)
				}

				extra := fmt.Sprintf("{\"role\":\"user\",\"text\":\"grew one %s\"}\n{\"role\":\"assistant\",\"text\":\"grew two\"}\n", testSecretKey)
				full := append(slices.Clone(orig["proj/s1.jsonl"]), []byte(extra)...)
				src.AddRaw("s1", ts, map[string][]byte{
					"proj/s1.jsonl": full,
					"proj/note.txt": orig["proj/note.txt"],
				})
				items, err := src.List(ctx)
				if err != nil {
					t.Fatalf("src.List: %v", err)
				}

				if _, err := copyItem(ctx, held, dataDir, src, items[0], scrub, func(s string) error {
					if s == "write" {
						return stopErr
					}
					return nil
				}); !errors.Is(err, stopErr) {
					t.Fatalf("copyItem stop: err = %v, want %v", err, stopErr)
				}

				if withRewrite {
					if err := Rewrite(ctx, held, dataDir, id, scrub); err != nil {
						t.Fatalf("Rewrite: %v", err)
					}
				}
				if changed, err := Copy(ctx, held, dataDir, src, items[0], scrub); err != nil || !changed {
					t.Fatalf("Copy recovery = %v, %v, want true, nil", changed, err)
				}

				want := scrubbedMap(orig, scrub)
				want["proj/s1.jsonl"], err = scrub(full)
				if err != nil {
					t.Fatalf("scrub full: %v", err)
				}
				if got := readAllFromOpener(t, Open(dataDir, id), "proj/s1.jsonl"); !bytes.Equal(got, want["proj/s1.jsonl"]) {
					t.Fatalf("s1.jsonl mismatch:\ngot:  %q\nwant: %q", got, want["proj/s1.jsonl"])
				}
				assertOnlyPlain(t, dataDir, id, want)
				testkit.NoSecretIn(t, dataDir, testSecretKey)

				st, err := LoadState(ctx, dataDir, id)
				if err != nil {
					t.Fatalf("LoadState: %v", err)
				}
				if got := st.Files[findFile(st, "proj/s1.jsonl")].CopyLength; got != int64(len(want["proj/s1.jsonl"])) {
					t.Fatalf("s1.jsonl CopyLength = %d, want %d", got, len(want["proj/s1.jsonl"]))
				}
				rawState, err := os.ReadFile(filepath.Join(dataDir, "state", stateFileName(id)))
				if err != nil {
					t.Fatalf("read state: %v", err)
				}
				if bytes.Contains(rawState, []byte("new_hash")) {
					t.Fatalf("stale new_hash left in state: %s", rawState)
				}
				assertNoLeftovers(t, dataDir)
			})
		}
	}
}
