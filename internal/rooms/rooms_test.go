package rooms

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"xs/internal/config"
	"xs/internal/testkit"
)

func mustMkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	mustMkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	mustMkdir(t, filepath.Dir(link))
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink %s -> %s: %v", link, target, err)
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	env := os.Environ()
	filtered := make([]string, 0, len(env))
	for _, kv := range env {
		if len(kv) >= 4 && kv[:4] == "GIT_" {
			continue
		}
		filtered = append(filtered, kv)
	}
	cmd.Env = filtered
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
}

func TestResolve(t *testing.T) {
	home := testkit.Env(t)
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		home = resolved
	}

	// Regular git project and deep subfolder.
	proj := filepath.Join(home, "work", "proj")
	projDeep := filepath.Join(proj, "a", "b", "c")
	mustMkdir(t, filepath.Join(proj, ".git"))
	mustMkdir(t, projDeep)

	// Project inside a project.
	innerProj := filepath.Join(proj, "vendor", "inner")
	innerProjDeep := filepath.Join(innerProj, "src")
	mustMkdir(t, filepath.Join(innerProj, ".git"))
	mustMkdir(t, innerProjDeep)

	// Rule's room inside a git project.
	ruleInGitRoot := filepath.Join(proj, "spaces")
	ruleInGitRoom := filepath.Join(ruleInGitRoot, "lab")
	ruleInGitDeep := filepath.Join(ruleInGitRoom, "notes")
	mustMkdir(t, ruleInGitDeep)
	mustWrite(t, filepath.Join(ruleInGitRoom, ".room"), "")

	// Git project inside a rule's room.
	spacesRoot := filepath.Join(home, "spaces")
	spaceRoom := filepath.Join(spacesRoot, "office")
	spaceRoomPlain := filepath.Join(spaceRoom, "docs")
	spaceInnerGit := filepath.Join(spaceRoom, "tool")
	spaceInnerGitDeep := filepath.Join(spaceInnerGit, "cmd")
	mustMkdir(t, spaceRoomPlain)
	mustMkdir(t, filepath.Join(spaceInnerGit, ".git"))
	mustMkdir(t, spaceInnerGitDeep)
	mustWrite(t, filepath.Join(spaceRoom, ".room"), "")
	// Marker placed directly on root itself must NOT make root a room.
	mustWrite(t, filepath.Join(spacesRoot, ".room"), "")
	spacesPlain := filepath.Join(spacesRoot, "plain")
	mustMkdir(t, spacesPlain)

	// Sibling sharing the same prefix as spacesRoot.
	spacesSibling := filepath.Join(home, "spaces-other", "roomx")
	mustMkdir(t, spacesSibling)
	mustWrite(t, filepath.Join(spacesSibling, ".room"), "")

	// Plain folder.
	plain := filepath.Join(home, "misc", "notes")
	mustMkdir(t, plain)

	// Symlinks to project, deep folder, and rule root.
	linkToProj := filepath.Join(home, "links", "proj")
	linkToDeep := filepath.Join(home, "links", "deep")
	linkToSpaces := filepath.Join(home, "links", "spaces")
	mustSymlink(t, proj, linkToProj)
	mustSymlink(t, projDeep, linkToDeep)
	mustSymlink(t, spacesRoot, linkToSpaces)

	rules := []config.RoomRule{
		{Root: ruleInGitRoot, Marker: ".room"},
		{Root: spacesRoot, Marker: ".room"},
		{Root: "relative/ignored", Marker: ".room"},
		{Root: spacesRoot, Marker: "../bad"},
	}

	tests := []struct {
		name    string
		cwd     string
		rules   []config.RoomRule
		want    string
		wantErr bool
	}{
		{name: "deep in git project", cwd: projDeep, rules: rules, want: proj},
		{name: "project in project", cwd: innerProjDeep, rules: rules, want: innerProj},
		{name: "rule room inside git project", cwd: ruleInGitDeep, rules: rules, want: ruleInGitRoom},
		{name: "rule room plain subfolder", cwd: spaceRoomPlain, rules: rules, want: spaceRoom},
		{name: "git project inside rule room", cwd: spaceInnerGitDeep, rules: rules, want: spaceInnerGit},
		{name: "rule root itself", cwd: spacesRoot, rules: rules, want: spacesRoot},
		{name: "below rule root with marker only on root", cwd: spacesPlain, rules: rules, want: spacesPlain},
		{name: "sibling with root prefix", cwd: spacesSibling, rules: rules, want: spacesSibling},
		{name: "plain folder", cwd: plain, rules: rules, want: plain},
		{name: "gone folder below git project", cwd: filepath.Join(proj, "gone", "sub"), rules: rules, want: proj},
		{name: "gone folder below plain folder", cwd: filepath.Join(plain, "gone", "sub"), rules: rules, want: filepath.Join(plain, "gone", "sub")},
		{name: "symlink to project", cwd: linkToProj, rules: rules, want: proj},
		{name: "symlink to deep folder", cwd: linkToDeep, rules: rules, want: proj},
		{name: "symlink with gone subpath below project", cwd: filepath.Join(linkToProj, "missing", "dir"), rules: rules, want: proj},
		{name: "rule room via symlinked root", cwd: filepath.Join(linkToSpaces, "office", "docs"), rules: []config.RoomRule{{Root: linkToSpaces, Marker: ".room"}}, want: spaceRoom},
		{name: "empty cwd", cwd: "", rules: rules, wantErr: true},
		{name: "relative cwd", cwd: "relative/dir", rules: rules, wantErr: true},
		{name: "dot cwd", cwd: ".", rules: rules, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Resolve(tc.cwd, tc.rules)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("Resolve(%q) = %q, nil; want error", tc.cwd, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("Resolve(%q) unexpected error: %v", tc.cwd, err)
			}
			if got != tc.want {
				t.Errorf("Resolve(%q) = %q, want %q", tc.cwd, got, tc.want)
			}
		})
	}

	if os.Geteuid() != 0 {
		unreadable := filepath.Join(proj, "locked")
		mustMkdir(t, filepath.Join(unreadable, ".git"))
		if err := os.Chmod(unreadable, 0o000); err != nil {
			t.Fatalf("chmod 0000 %s: %v", unreadable, err)
		}
		t.Cleanup(func() { _ = os.Chmod(unreadable, 0o700) })
		t.Run("unreadable folder treated as empty", func(t *testing.T) {
			got, err := Resolve(unreadable, rules)
			if err != nil {
				t.Fatalf("Resolve(%q) unexpected error: %v", unreadable, err)
			}
			if got != proj {
				t.Errorf("Resolve(%q) = %q, want %q", unreadable, got, proj)
			}
		})
	}
}

func TestWorktreeAndMainCheckout(t *testing.T) {
	home := testkit.Env(t)
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		home = resolved
	}

	mainRepo := filepath.Join(home, "main-repo")
	wtDir := filepath.Join(home, "wt-feature")
	mustMkdir(t, mainRepo)

	runGit(t, mainRepo, "init", "-b", "main")
	runGit(t, mainRepo, "-c", "user.name=Test User", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "initial")
	runGit(t, mainRepo, "worktree", "add", wtDir, "-b", "feature")

	wtSub := filepath.Join(wtDir, "sub", "deep")
	mustMkdir(t, wtSub)

	if got := MainCheckout(wtDir); got != mainRepo {
		t.Errorf("MainCheckout(%q) = %q, want %q", wtDir, got, mainRepo)
	}
	wantSub := filepath.Join(mainRepo, "sub", "deep")
	if got := MainCheckout(wtSub); got != wantSub {
		t.Errorf("MainCheckout(%q) = %q, want %q", wtSub, got, wantSub)
	}
	gotRoom, err := Resolve(wtSub, nil)
	if err != nil {
		t.Fatalf("Resolve(%q) error: %v", wtSub, err)
	}
	if gotRoom != mainRepo {
		t.Errorf("Resolve(%q) = %q, want %q", wtSub, gotRoom, mainRepo)
	}

	// Regular git repo nested inside a worktree must stay in its own checkout.
	nested := filepath.Join(wtDir, "nested")
	mustMkdir(t, filepath.Join(nested, ".git"))
	if got := MainCheckout(nested); got != nested {
		t.Errorf("MainCheckout(nested %q) = %q, want unchanged", nested, got)
	}
	gotNested, err := Resolve(nested, nil)
	if err != nil {
		t.Fatalf("Resolve(nested %q) error: %v", nested, err)
	}
	if gotNested != nested {
		t.Errorf("Resolve(nested %q) = %q, want %q", nested, gotNested, nested)
	}

	// Regular checkout, plain folder, and invalid paths are returned unchanged.
	for _, p := range []string{mainRepo, home, "", "relative/path"} {
		if got := MainCheckout(p); got != p {
			t.Errorf("MainCheckout(%q) = %q, want unchanged", p, got)
		}
	}

	// After the worktree is removed, MainCheckout returns the path unchanged.
	if err := os.RemoveAll(wtDir); err != nil {
		t.Fatalf("remove worktree %s: %v", wtDir, err)
	}
	if got := MainCheckout(wtSub); got != wtSub {
		t.Errorf("MainCheckout(deleted %q) = %q, want unchanged", wtSub, got)
	}
	if got := MainCheckout(wtDir); got != wtDir {
		t.Errorf("MainCheckout(deleted %q) = %q, want unchanged", wtDir, got)
	}
}

func TestDamagedGitFile(t *testing.T) {
	home := testkit.Env(t)
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		home = resolved
	}

	subGitDir := filepath.Join(home, "no-common")
	mustMkdir(t, subGitDir)

	relGitDir := filepath.Join(home, "rel-case", "meta")
	mustWrite(t, filepath.Join(relGitDir, "commondir"), "../does-not-exist/.git\n")

	tests := []struct {
		name    string
		dir     string
		content string
	}{
		{name: "empty", dir: filepath.Join(home, "empty"), content: ""},
		{name: "garbage", dir: filepath.Join(home, "garbage"), content: "not a gitdir\n"},
		{name: "empty gitdir", dir: filepath.Join(home, "empty-gitdir"), content: "gitdir:   \n"},
		{name: "multiline", dir: filepath.Join(home, "multiline"), content: "gitdir: /nowhere\nextra line\n"},
		{name: "missing gitdir", dir: filepath.Join(home, "missing"), content: "gitdir: " + filepath.Join(home, "gone-gitdir") + "\n"},
		{name: "no commondir", dir: filepath.Join(home, "submodule"), content: "gitdir: " + subGitDir + "\n"},
		{name: "relative gitdir missing common", dir: filepath.Join(home, "rel-case"), content: "gitdir: meta\n"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mustWrite(t, filepath.Join(tc.dir, ".git"), tc.content)
			sub := filepath.Join(tc.dir, "sub")
			mustMkdir(t, sub)
			if got := MainCheckout(tc.dir); got != tc.dir {
				t.Errorf("MainCheckout(%q) = %q, want unchanged", tc.dir, got)
			}
			if got := MainCheckout(sub); got != sub {
				t.Errorf("MainCheckout(%q) = %q, want unchanged", sub, got)
			}
			got, err := Resolve(sub, nil)
			if err != nil {
				t.Fatalf("Resolve(%q) error: %v", sub, err)
			}
			if got != tc.dir {
				t.Errorf("Resolve(%q) = %q, want %q", sub, got, tc.dir)
			}
		})
	}
}

func TestMatch(t *testing.T) {
	baseKnown := []string{
		"/home/sam/office/pmo",
		"/home/sam/lab/alpha",
		"/home/sam/lab/beta",
		"/home/sam/docs/Roadmap",
		"acme/widget",
		"acme/widget-cli",
	}

	tests := []struct {
		name    string
		query   string
		known   []string
		want    string
		wantSug []string
		wantErr bool
	}{
		{
			name:  "step1 exact path",
			query: "/home/sam/office/pmo",
			known: baseKnown,
			want:  "/home/sam/office/pmo",
		},
		{
			name:  "step1 exact beats lowercase",
			query: "acme/Widget",
			known: []string{"acme/widget", "acme/Widget"},
			want:  "acme/Widget",
		},
		{
			name:  "step1 exact worker name",
			query: "acme/widget",
			known: baseKnown,
			want:  "acme/widget",
		},
		{
			name:  "step2 lowercase exact path",
			query: "/home/sam/docs/roadmap",
			known: baseKnown,
			want:  "/home/sam/docs/Roadmap",
		},
		{
			name:  "step2 lowercase exact worker name",
			query: "ACME/WIDGET",
			known: baseKnown,
			want:  "acme/widget",
		},
		{
			name:    "step2 ambiguous case-insensitive",
			query:   "acme/widget",
			known:   []string{"Acme/Widget", "ACME/widget"},
			wantSug: []string{"ACME/widget", "Acme/Widget"},
		},
		{
			name:  "step3 single last part",
			query: "pmo",
			known: baseKnown,
			want:  "/home/sam/office/pmo",
		},
		{
			name:  "step3 multiple last parts",
			query: "office/pmo",
			known: baseKnown,
			want:  "/home/sam/office/pmo",
		},
		{
			name:  "step3 capitals",
			query: "ROADMAP",
			known: baseKnown,
			want:  "/home/sam/docs/Roadmap",
		},
		{
			name:  "step3 worker project tail",
			query: "widget",
			known: baseKnown,
			want:  "acme/widget",
		},
		{
			name:    "step3 two rooms same last part",
			query:   "pmo",
			known:   []string{"/home/sam/north/pmo", "/home/sam/office/pmo"},
			wantSug: []string{"/home/sam/north/pmo", "/home/sam/office/pmo"},
		},
		{
			name:  "step3 disambiguate with parent",
			query: "office/pmo",
			known: []string{"/home/sam/north/pmo", "/home/sam/office/pmo"},
			want:  "/home/sam/office/pmo",
		},
		{
			name:  "step3 more than five ambiguous all returned sorted",
			query: "app",
			known: []string{"g/app", "a/app", "f/app", "b/app", "e/app", "c/app", "d/app"},
			wantSug: []string{
				"a/app", "b/app", "c/app", "d/app", "e/app", "f/app", "g/app",
			},
		},
		{
			name:  "step3 leading slash matches trailing parts",
			query: "/office/pmo",
			known: []string{"/home/sam/office/pmo"},
			want:  "/home/sam/office/pmo",
		},
		{
			name:    "partial tail does not match step3, falls back to contains",
			query:   "mo",
			known:   baseKnown,
			wantSug: []string{"/home/sam/office/pmo"},
		},
		{
			name:  "one letter wrong",
			query: "pno",
			known: baseKnown,
		},
		{
			name:    "contains suggestions sorted and capped at five",
			query:   "cat",
			known:   []string{"/r/wildcat", "/r/scatter", "/r/catalog", "/r/bobcat", "/r/caterpillar", "/r/concat", "/r/dogs"},
			wantSug: []string{"/r/bobcat", "/r/catalog", "/r/caterpillar", "/r/concat", "/r/scatter"},
		},
		{
			name:  "no close suggestion",
			query: "zzzzzz",
			known: baseKnown,
		},
		{
			name:  "duplicate known entries do not conflict",
			query: "pmo",
			known: []string{"/home/sam/office/pmo", "/home/sam/office/pmo"},
			want:  "/home/sam/office/pmo",
		},
		{
			name:    "empty query",
			query:   "",
			known:   baseKnown,
			wantErr: true,
		},
		{
			name:    "whitespace query",
			query:   "   ",
			known:   baseKnown,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, sug, err := Match(tc.query, tc.known)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("Match(%q) unexpected nil error", tc.query)
				}
				return
			}
			if err != nil {
				t.Fatalf("Match(%q) unexpected error: %v", tc.query, err)
			}
			if got != tc.want {
				t.Errorf("Match(%q) match = %q, want %q", tc.query, got, tc.want)
			}
			if !reflect.DeepEqual(sug, tc.wantSug) {
				t.Errorf("Match(%q) suggestions = %v, want %v", tc.query, sug, tc.wantSug)
			}
		})
	}
}

func TestMatchOrderIndependent(t *testing.T) {
	base := []string{
		"/home/sam/north/pmo",
		"/home/sam/office/pmo",
		"/home/sam/lab/bobcat",
		"/home/sam/lab/catalog",
		"/home/sam/lab/caterpillar",
		"/home/sam/lab/concat",
		"/home/sam/lab/scatter",
		"/home/sam/lab/wildcat",
		"/home/sam/lab/alpha",
		"acme/widget",
	}
	reversed := make([]string, len(base))
	for i := range base {
		reversed[i] = base[len(base)-1-i]
	}
	rotated := append(append([]string{}, base[4:]...), base[:4]...)
	orders := [][]string{base, reversed, rotated}

	for _, q := range []string{"office/pmo", "pmo", "cat", "pno", "widget"} {
		wantMatch, wantSug, wantErr := Match(q, orders[0])
		for i, order := range orders[1:] {
			gotMatch, gotSug, gotErr := Match(q, order)
			if (gotErr != nil) != (wantErr != nil) {
				t.Fatalf("query %q order %d err = %v, want %v", q, i+1, gotErr, wantErr)
			}
			if gotMatch != wantMatch || !reflect.DeepEqual(gotSug, wantSug) {
				t.Errorf("query %q order %d = (%q, %v), want (%q, %v)", q, i+1, gotMatch, gotSug, wantMatch, wantSug)
			}
		}
	}
}

func TestFind(t *testing.T) {
	home := testkit.Env(t)
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		home = resolved
	}

	// Regular git repository and subfolder.
	repo := filepath.Join(home, "repo")
	repoSub := filepath.Join(repo, "sub")
	mustMkdir(t, repoSub)
	runGit(t, repo, "init", "-b", "main")
	runGit(t, repo, "-c", "user.name=Test User", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "initial")

	// Linked git worktree and subfolder.
	wt := filepath.Join(home, "wt-feature")
	wtSub := filepath.Join(wt, "deep")
	runGit(t, repo, "worktree", "add", wt, "-b", "feature")
	mustMkdir(t, wtSub)

	// Folder matching a folder_markers rule and subfolder.
	spacesRoot := filepath.Join(home, "spaces")
	marked := filepath.Join(spacesRoot, "desk")
	markedSub := filepath.Join(marked, "notes")
	mustMkdir(t, markedSub)
	mustWrite(t, filepath.Join(marked, "PROJECT.md"), "ok\n")
	// Marker directly on root must not match root itself.
	mustWrite(t, filepath.Join(spacesRoot, "PROJECT.md"), "no\n")

	// Plain folder.
	plain := filepath.Join(home, "plain")
	mustMkdir(t, plain)

	rules := []config.RoomRule{{Root: spacesRoot, Marker: "PROJECT.md"}}

	tests := []struct {
		name      string
		cwd       string
		wantRoom  string
		wantFound bool
		wantErr   bool
	}{
		{name: "repo", cwd: repo, wantRoom: repo, wantFound: true},
		{name: "repo subfolder", cwd: repoSub, wantRoom: repo, wantFound: true},
		{name: "linked worktree", cwd: wt, wantRoom: repo, wantFound: true},
		{name: "linked worktree subfolder", cwd: wtSub, wantRoom: repo, wantFound: true},
		{name: "marked folder", cwd: marked, wantRoom: marked, wantFound: true},
		{name: "marked subfolder", cwd: markedSub, wantRoom: marked, wantFound: true},
		{name: "plain folder", cwd: plain, wantRoom: plain, wantFound: false},
		{name: "marker root itself", cwd: spacesRoot, wantRoom: spacesRoot, wantFound: false},
		{name: "empty cwd", cwd: "", wantErr: true},
		{name: "relative cwd", cwd: "rel/dir", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotRoom, gotFound, err := Find(tc.cwd, rules)
			resolvedRoom, resolvedErr := Resolve(tc.cwd, rules)
			if tc.wantErr {
				if err == nil || resolvedErr == nil {
					t.Fatalf("Find=%v Resolve=%v, want both errors", err, resolvedErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Find(%q) error: %v", tc.cwd, err)
			}
			if resolvedErr != nil {
				t.Fatalf("Resolve(%q) error: %v", tc.cwd, resolvedErr)
			}
			if gotFound != tc.wantFound {
				t.Errorf("Find(%q) found = %v, want %v", tc.cwd, gotFound, tc.wantFound)
			}
			if gotRoom != tc.wantRoom {
				t.Errorf("Find(%q) room = %q, want %q", tc.cwd, gotRoom, tc.wantRoom)
			}
			if resolvedRoom != gotRoom {
				t.Errorf("Resolve(%q) = %q, Find returned %q", tc.cwd, resolvedRoom, gotRoom)
			}
		})
	}
}
