package collect

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xs/internal/config"
	"xs/internal/index"
	"xs/internal/leaveout"
	"xs/internal/lock"
	"xs/internal/source"
	"xs/internal/source/claude"
	"xs/internal/testkit"
)

const probeSID, probeKey = "3f2b8c1d-1a1b-4c2d-8e3f-9a4b5c5d6e7f", "made-up-key-word"

func probeLine(ts, cwd, text string) string {
	return fmt.Sprintf(`{"type":"user","sessionId":%q,"timestamp":%q,"cwd":%q,"message":{"role":"user","content":[{"type":"text","text":%q}]}}`+"\n", probeSID, ts, cwd, text)
}

// probeHold lists the files under dir whose path (below dir) or bytes hold word.
func probeHold(t *testing.T, dir, word string) []string {
	t.Helper()
	var hits []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		b, err := os.ReadFile(p)
		if strings.Contains(string(b), word) {
			hits = append(hits, "in "+rel)
		}
		if strings.Contains(rel, word) {
			hits = append(hits, "name "+rel)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return hits
}

type probeHome struct {
	t                      *testing.T
	base, data, proj, file string
	cfg                    config.Config
	held                   *lock.Held
	src                    source.Source
}

func probeNew(t *testing.T) *probeHome {
	testkit.Env(t)
	b := t.TempDir()
	h := &probeHome{t: t, base: b, data: filepath.Join(b, "data"), proj: filepath.Join(b, "proj")}
	h.file = filepath.Join(h.proj, "-some-project", probeSID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(h.file), 0o700); err != nil {
		t.Fatal(err)
	}
	h.cfg = config.Config{DataDir: h.data, PackAfterDays: 7}
	h.src = claude.New("claude", h.proj, false)
	held, err := lock.Take(context.Background(), h.data, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	h.held = held
	t.Cleanup(func() { _ = held.Release() })
	return h
}

func (h *probeHome) add(line string) {
	h.t.Helper()
	f, err := os.OpenFile(h.file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = f.WriteString(line)
	}
	if err == nil {
		err = f.Close()
	}
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *probeHome) collect() {
	h.t.Helper()
	rep, err := Run(context.Background(), h.held, h.cfg, []source.Source{h.src}, time.Now())
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Logf("run: done %v failed %v", rep.Done, rep.Failed)
}

func (h *probeHome) dir(name string) string {
	h.t.Helper()
	d := filepath.Join(h.base, name)
	if err := os.MkdirAll(d, 0o700); err != nil {
		h.t.Fatal(err)
	}
	return d
}

// The folder's name holds a key and is left out by hand. Later the key joins the secrets, and in that same run the copy
// of the session's subagent file can't be read. The session must stay left out, also once the copy is repaired.
func TestLeftOutStaysWhenACopyIsDamaged(t *testing.T) {
	h := probeNew(t)
	a := h.dir("p" + probeKey)
	h.add(probeLine("2026-04-01T10:00:00Z", a, "zebraquux"))
	sub := filepath.Join(strings.TrimSuffix(h.file, ".jsonl"), "subagents", "agent-abc123.jsonl")
	if err := os.MkdirAll(filepath.Dir(sub), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sub, []byte(probeLine("2026-04-01T10:01:00Z", h.dir("other"), "subword")), 0o600); err != nil {
		t.Fatal(err)
	}
	h.collect()
	if err := leaveout.Add(context.Background(), h.held, h.data, a); err != nil {
		t.Fatal(err)
	}
	h.collect()
	var copied string
	for _, x := range probeHold(t, h.data, "subword") {
		if strings.HasPrefix(x, "in raw") {
			copied = filepath.Join(h.data, strings.TrimPrefix(x, "in "))
		}
	}
	if copied == "" {
		t.Fatal("no copy of the subagent file: the probe proves nothing")
	}
	sf := filepath.Join(h.base, "secret")
	if err := os.WriteFile(sf, []byte(probeKey), 0o600); err != nil {
		t.Fatal(err)
	}
	h.cfg.SecretFiles = []string{sf}
	if err := os.Chmod(copied, 0); err != nil {
		t.Fatal(err)
	}
	h.collect()
	if err := os.Chmod(copied, 0o600); err != nil {
		t.Fatal(err)
	}
	h.collect()
	db, err := index.Open(context.Background(), filepath.Join(h.data, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.SQL().Query(`SELECT cwd FROM session_cwds`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var cwds []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		cwds = append(cwds, c)
	}
	out, err := leaveout.Judge(context.Background(), h.data, cwds, source.Placed, leaveout.Markers(nil))
	t.Logf("folders in the index: %d; left out: %v (%v); word stands in %v; key in %v", len(cwds), out, err, probeHold(t, h.data, "zebraquux"), probeHold(t, h.data, probeKey))
	if !out {
		t.Error("the left-out session is shown after the repair")
	}
}
