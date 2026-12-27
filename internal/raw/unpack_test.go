package raw

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"xs/internal/core"
	"xs/internal/lock"
	"xs/internal/source/fake"
	"xs/internal/testkit"
)

func setupPackedSession(t *testing.T, files map[string][]byte, ts time.Time) (string, *lock.Held, *fake.Source, core.SessionID) {
	t.Helper()
	dataDir, held, src, id := setupSession(t, files, ts)
	if err := Pack(context.Background(), held, dataDir, id); err != nil {
		t.Fatalf("Pack: %v", err)
	}
	return dataDir, held, src, id
}

func TestUnpackRoundTripAndIdempotent(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	ts := time.Date(2026, 3, 10, 10, 0, 0, 0, time.UTC)
	files := multiFileFixture()
	files["proj/empty.txt"] = []byte{}

	dataDir, held, _, id := setupPackedSession(t, files, ts)
	before, err := LoadState(ctx, dataDir, id)
	if err != nil || !before.Packed {
		t.Fatalf("LoadState before Unpack: packed=%v, err=%v", before.Packed, err)
	}

	if err := Unpack(ctx, held, dataDir, id); err != nil {
		t.Fatalf("Unpack: %v", err)
	}
	after, err := LoadState(ctx, dataDir, id)
	if err != nil {
		t.Fatalf("LoadState after Unpack: %v", err)
	}
	if after.Packed {
		t.Fatal("expected Packed=false after Unpack")
	}
	if !after.Updated.Equal(before.Updated) || !reflect.DeepEqual(after.Files, before.Files) {
		t.Fatalf("Unpack mutated state metadata:\nbefore=%+v\nafter=%+v", before, after)
	}
	assertOnlyPlain(t, dataDir, id, files)
	assertOpenMatches(t, dataDir, id, files)
	assertNoLeftovers(t, dataDir)

	// Second Unpack is safe and does not rewrite state.
	stPath := filepath.Join(dataDir, "state", stateFileName(id))
	stBytes1, _ := os.ReadFile(stPath)
	info1, _ := os.Stat(stPath)
	if err := Unpack(ctx, held, dataDir, id); err != nil {
		t.Fatalf("Unpack second: %v", err)
	}
	stBytes2, _ := os.ReadFile(stPath)
	info2, _ := os.Stat(stPath)
	if !bytes.Equal(stBytes1, stBytes2) || !info1.ModTime().Equal(info2.ModTime()) {
		t.Error("second Unpack modified state file")
	}

	// Unpack on a session with no state file returns nil and creates nothing.
	missingDir := t.TempDir()
	missingHeld := takeTestLock(t, missingDir)
	missingID := core.SessionID{Source: "alpha", Native: "none"}
	if err := Unpack(ctx, missingHeld, missingDir, missingID); err != nil {
		t.Fatalf("Unpack missing state: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(missingDir, "state", stateFileName(missingID))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Unpack created state file for missing session: err=%v", err)
	}
}

func TestUnpackStopAtEveryStep(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	ts := time.Date(2026, 3, 11, 10, 0, 0, 0, time.UTC)
	baseFiles := multiFileFixture()

	var steps []string
	dDir, dHeld, _, dID := setupPackedSession(t, baseFiles, ts)
	if err := unpackSession(ctx, dHeld, dDir, dID, func(s string) error {
		steps = append(steps, s)
		return nil
	}); err != nil {
		t.Fatalf("discover unpack steps: %v", err)
	}
	if len(steps) == 0 || steps[len(steps)-1] != "state" {
		t.Fatalf("unexpected unpack steps: %v", steps)
	}

	stopErr := errors.New("stop")
	for _, stopAt := range steps {
		t.Run(stopAt, func(t *testing.T) {
			// A: Open works; B: second Unpack finishes.
			dataDir, held, _, id := setupPackedSession(t, baseFiles, ts)
			err := unpackSession(ctx, held, dataDir, id, func(s string) error {
				if s == stopAt {
					return stopErr
				}
				return nil
			})
			if !errors.Is(err, stopErr) {
				t.Fatalf("unpackSession stop at %q: err=%v, want %v", stopAt, err, stopErr)
			}
			assertOpenMatches(t, dataDir, id, baseFiles)
			assertNoLeftovers(t, dataDir)
			if err := Unpack(ctx, held, dataDir, id); err != nil {
				t.Fatalf("retry Unpack after %q: %v", stopAt, err)
			}
			assertOnlyPlain(t, dataDir, id, baseFiles)
			assertOpenMatches(t, dataDir, id, baseFiles)
			assertNoLeftovers(t, dataDir)

			// C: instead of retry Unpack, grow source and run Copy.
			gDir, gHeld, gSrc, gID := setupPackedSession(t, baseFiles, ts)
			if err := unpackSession(ctx, gHeld, gDir, gID, func(s string) error {
				if s == stopAt {
					return stopErr
				}
				return nil
			}); !errors.Is(err, stopErr) {
				t.Fatalf("unpackSession (grow) stop at %q: %v", stopAt, err)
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

			// D: instead of retry Unpack, rewrite source and run Copy.
			rDir, rHeld, rSrc, rID := setupPackedSession(t, baseFiles, ts)
			if err := unpackSession(ctx, rHeld, rDir, rID, func(s string) error {
				if s == stopAt {
					return stopErr
				}
				return nil
			}); !errors.Is(err, stopErr) {
				t.Fatalf("unpackSession (rewrite) stop at %q: %v", stopAt, err)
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

func TestUnpackDamagedZstKeepsFileAndNamesIt(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	ts := time.Date(2026, 3, 12, 10, 0, 0, 0, time.UTC)
	orig := []byte("{\"role\":\"user\",\"text\":\"hello world\"}\n")

	cases := []struct {
		name    string
		replace func(t *testing.T, existing []byte) []byte
	}{
		{
			name: "corrupt_bytes",
			replace: func(_ *testing.T, b []byte) []byte {
				out := slices.Clone(b)
				out[len(out)-1] ^= 0xff
				return out
			},
		},
		{
			name: "empty_zst",
			replace: func(_ *testing.T, _ []byte) []byte {
				return nil
			},
		},
		{
			name: "too_short",
			replace: func(t *testing.T, _ []byte) []byte {
				return compressZstd(t, []byte("short"))
			},
		},
		{
			name: "too_long",
			replace: func(t *testing.T, _ []byte) []byte {
				return compressZstd(t, append(slices.Clone(orig), []byte("extra")...))
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dataDir, held, _, id := setupPackedSession(t, map[string][]byte{"proj/s1.jsonl": orig}, ts)
			zstPath := filepath.Join(dataDir, "raw", id.Source, "proj", "s1.jsonl.zst")
			plainPath := filepath.Join(dataDir, "raw", id.Source, "proj", "s1.jsonl")
			existing, err := os.ReadFile(zstPath)
			if err != nil {
				t.Fatalf("read zst: %v", err)
			}
			damaged := tc.replace(t, existing)
			if err := os.WriteFile(zstPath, damaged, 0o600); err != nil {
				t.Fatalf("write damaged zst: %v", err)
			}

			err = Unpack(ctx, held, dataDir, id)
			if err == nil {
				t.Fatal("Unpack succeeded on damaged .zst, want error")
			}
			if !strings.Contains(err.Error(), "proj/s1.jsonl.zst") {
				t.Errorf("error %q does not name proj/s1.jsonl.zst", err.Error())
			}
			gotZst, rerr := os.ReadFile(zstPath)
			if rerr != nil || !bytes.Equal(gotZst, damaged) {
				t.Fatalf("damaged .zst was altered or deleted: err=%v", rerr)
			}
			if _, serr := os.Lstat(plainPath); !errors.Is(serr, os.ErrNotExist) {
				t.Errorf("unexpected plain file created on failure: err=%v", serr)
			}
			if st, _ := LoadState(ctx, dataDir, id); !st.Packed {
				t.Error("expected Packed to stay true on damaged .zst")
			}
			assertNoLeftovers(t, dataDir)
		})
	}
}

func TestCopyOnPackedSessionGrownAndUnchanged(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	ts := time.Date(2026, 3, 13, 10, 0, 0, 0, time.UTC)
	files := map[string][]byte{
		"proj/s1.jsonl": []byte("{\"n\":1}\n"),
		"proj/note.txt": []byte("side"),
	}
	dataDir, held, src, id := setupPackedSession(t, files, ts)

	// Nothing new: stays packed.
	items, _ := src.List(ctx)
	changed, err := Copy(ctx, held, dataDir, src, items[0], identityScrub)
	if err != nil || changed {
		t.Fatalf("Copy unchanged packed = %v, %v; want false, nil", changed, err)
	}
	if st, _ := LoadState(ctx, dataDir, id); !st.Packed {
		t.Fatal("unchanged Copy unpacked session")
	}
	assertOnlyZst(t, dataDir, id, files)

	// Source grows: unpacked and complete.
	grown := mapsClone(files)
	grown["proj/s1.jsonl"] = []byte("{\"n\":1}\n{\"n\":2}\n")
	src.AddRaw("s1", ts.Add(time.Minute), grown)
	items, _ = src.List(ctx)
	changed, err = Copy(ctx, held, dataDir, src, items[0], identityScrub)
	if err != nil || !changed {
		t.Fatalf("Copy grown packed = %v, %v; want true, nil", changed, err)
	}
	if st, _ := LoadState(ctx, dataDir, id); st.Packed {
		t.Fatal("grown Copy left Packed=true")
	}
	assertOnlyPlain(t, dataDir, id, grown)
	assertNoLeftovers(t, dataDir)
}

func TestUnpackEdgeStatesAndRefusals(t *testing.T) {
	testkit.Env(t)
	ctx := context.Background()
	ts := time.Date(2026, 3, 14, 10, 0, 0, 0, time.UTC)

	t.Run("plain_matches_and_zst_present", func(t *testing.T) {
		orig := []byte("{\"ok\":1}\n")
		dataDir, held, _, id := setupSession(t, map[string][]byte{"proj/a.jsonl": orig}, ts)
		st, _ := LoadState(ctx, dataDir, id)
		st.Packed = true
		_ = SaveState(ctx, held, dataDir, st)
		zstPath := filepath.Join(dataDir, "raw", id.Source, "proj", "a.jsonl.zst")
		_ = os.WriteFile(zstPath, compressZstd(t, []byte("STALE_ZST")), 0o600)

		if err := Unpack(ctx, held, dataDir, id); err != nil {
			t.Fatalf("Unpack: %v", err)
		}
		assertOnlyPlain(t, dataDir, id, map[string][]byte{"proj/a.jsonl": orig})
		if st, _ := LoadState(ctx, dataDir, id); st.Packed {
			t.Error("expected Packed=false")
		}
	})

	t.Run("plain_wrong_length_replaced_by_valid_zst", func(t *testing.T) {
		orig := []byte("{\"ok\":1}\n")
		dataDir, held, _, id := setupPackedSession(t, map[string][]byte{"proj/a.jsonl": orig}, ts)
		plainPath := filepath.Join(dataDir, "raw", id.Source, "proj", "a.jsonl")
		_ = os.WriteFile(plainPath, []byte("BAD"), 0o600)

		if err := Unpack(ctx, held, dataDir, id); err != nil {
			t.Fatalf("Unpack: %v", err)
		}
		assertOnlyPlain(t, dataDir, id, map[string][]byte{"proj/a.jsonl": orig})
	})

	t.Run("only_wrong_length_plain_and_missing_left_alone", func(t *testing.T) {
		files := map[string][]byte{
			"proj/wrong.jsonl":   []byte("{\"a\":1}\n"),
			"proj/missing.jsonl": []byte("{\"b\":2}\n"),
		}
		dataDir, held, _, id := setupSession(t, files, ts)
		st, _ := LoadState(ctx, dataDir, id)
		st.Packed = true
		_ = SaveState(ctx, held, dataDir, st)
		wrongPath := filepath.Join(dataDir, "raw", id.Source, "proj", "wrong.jsonl")
		_ = os.WriteFile(wrongPath, []byte("WRONG_LENGTH_DATA"), 0o600)
		_ = os.Remove(filepath.Join(dataDir, "raw", id.Source, "proj", "missing.jsonl"))

		if err := Unpack(ctx, held, dataDir, id); err != nil {
			t.Fatalf("Unpack: %v", err)
		}
		got, _ := os.ReadFile(wrongPath)
		if string(got) != "WRONG_LENGTH_DATA" {
			t.Errorf("wrong-length plain changed: %q", got)
		}
		if st, _ := LoadState(ctx, dataDir, id); st.Packed {
			t.Error("expected Packed=false")
		}
	})

	t.Run("umask_and_refusals", func(t *testing.T) {
		oldMask := syscall.Umask(0)
		defer syscall.Umask(oldMask)
		dataDir, held, _, id := setupPackedSession(t, multiFileFixture(), ts)
		if err := Unpack(ctx, held, dataDir, id); err != nil {
			t.Fatalf("Unpack umask 0: %v", err)
		}
		assertModes(t, dataDir)
		assertNoLeftovers(t, dataDir)

		if err := Unpack(ctx, nil, dataDir, id); err == nil {
			t.Error("Unpack accepted nil lock")
		}
		if err := Unpack(ctx, held, "", id); err == nil {
			t.Error("Unpack accepted empty dataDir")
		}
		if err := Unpack(ctx, held, dataDir, core.SessionID{Source: "alpha", Native: "../bad"}); err == nil {
			t.Error("Unpack accepted invalid SessionID")
		}
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		if err := Unpack(cctx, held, dataDir, id); !errors.Is(err, context.Canceled) {
			t.Errorf("Unpack canceled err = %v, want context.Canceled", err)
		}

		for _, kind := range []string{"plain", "zst"} {
			d := t.TempDir()
			h := takeTestLock(t, d)
			sid := core.SessionID{Source: "alpha", Native: "s1"}
			outside := filepath.Join(t.TempDir(), "outside")
			_ = os.WriteFile(outside, compressZstd(t, []byte("secret")), 0o600)
			_ = SaveState(ctx, h, d, State{
				ID:      sid,
				Files:   []FileProgress{{Rel: "a.jsonl", SourceOffset: 6, CopyLength: 6}},
				Packed:  true,
				Updated: ts,
			})
			rawDir := filepath.Join(d, "raw", "alpha")
			_ = os.MkdirAll(rawDir, 0o700)
			if kind == "plain" {
				_ = os.Symlink(outside, filepath.Join(rawDir, "a.jsonl"))
				_ = os.WriteFile(filepath.Join(rawDir, "a.jsonl.zst"), compressZstd(t, []byte("secret")), 0o600)
			} else {
				_ = os.Symlink(outside, filepath.Join(rawDir, "a.jsonl.zst"))
			}
			if err := Unpack(ctx, h, d, sid); err == nil {
				t.Errorf("Unpack accepted symlink %s", kind)
			}
		}
	})
}
