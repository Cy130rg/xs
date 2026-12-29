package rooms

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"xs/internal/config"
)

const maxSuggestions = 5

// Resolve returns the room path for cwd as an absolute, cleaned path.
// It resolves symlinks as far as cwd exists, maps linked git worktrees to
// their main checkout, and walks upward for the nearest directory holding a
// .git entry or lying strictly below a rule's root with its marker file.
// If no rule or .git entry matches, it returns the resolved cwd itself.
func Resolve(cwd string, rules []config.RoomRule) (string, error) {
	room, _, err := Find(cwd, rules)
	return room, err
}

// Find works like Resolve and also reports whether the walk upward found a
// .git entry or a directory matching a rule.
func Find(cwd string, rules []config.RoomRule) (string, bool, error) {
	if cwd == "" || !filepath.IsAbs(cwd) {
		return "", false, fmt.Errorf("rooms resolve: cwd must be an absolute path: %q", cwd)
	}
	start := filepath.Clean(MainCheckout(ResolveLinks(cwd)))
	var norm []config.RoomRule
	for _, r := range rules {
		if r.Root == "" || !filepath.IsAbs(r.Root) {
			continue
		}
		if r.Marker == "" || r.Marker == "." || r.Marker == ".." || strings.ContainsAny(r.Marker, `/\`) {
			continue
		}
		norm = append(norm, config.RoomRule{Root: ResolveLinks(r.Root), Marker: r.Marker})
	}
	for dir := start; ; {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir, true, nil
		}
		for _, r := range norm {
			if isStrictlyBelow(dir, r.Root) && hasMarkerFile(filepath.Join(dir, r.Marker)) {
				return dir, true, nil
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return start, false, nil
		}
		dir = parent
	}
}

// MainCheckout maps path inside a linked git worktree to the corresponding
// path inside its main checkout. For any other path (including regular
// checkouts, damaged .git files, or missing worktrees), it returns path
// unchanged.
func MainCheckout(path string) string {
	if path == "" || !filepath.IsAbs(path) {
		return path
	}
	resolved := ResolveLinks(path)
	for dir := resolved; ; {
		gitPath := filepath.Join(dir, ".git")
		if info, err := os.Stat(gitPath); err == nil {
			if info.IsDir() {
				return path
			}
			mainRoot := worktreeMainRoot(dir, gitPath)
			if mainRoot == "" {
				return path
			}
			rel, err := filepath.Rel(dir, resolved)
			if err != nil {
				return path
			}
			return filepath.Join(mainRoot, rel)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return path
		}
		dir = parent
	}
}

// Match resolves query against known room paths and bare names such as
// "owner/project". Steps run in order (exact, lowercase, trailing path
// segments) and the first step with any hit decides: one hit sets match, and
// multiple hits are returned sorted in suggestions. With no hit, suggestions
// holds up to five sorted entries whose last part contains query.
func Match(query string, known []string) (match string, suggestions []string, err error) {
	if strings.TrimSpace(query) == "" {
		return "", nil, fmt.Errorf("rooms match: empty query")
	}
	uniq := uniqueSorted(known)
	qLower := strings.ToLower(query)
	qParts := pathParts(qLower)

	checks := []func(string) bool{
		func(k string) bool { return k == query },
		func(k string) bool { return strings.ToLower(k) == qLower },
		func(k string) bool { return partsMatch(pathParts(strings.ToLower(k)), qParts) },
	}
	for _, fn := range checks {
		var hits []string
		for _, k := range uniq {
			if fn(k) {
				hits = append(hits, k)
			}
		}
		if len(hits) == 1 {
			return hits[0], nil, nil
		}
		if len(hits) > 1 {
			return "", hits, nil
		}
	}
	return "", closeSuggestions(qLower, uniq), nil
}

func closeSuggestions(qLower string, uniq []string) []string {
	var out []string
	for _, k := range uniq {
		parts := pathParts(k)
		if len(parts) == 0 {
			continue
		}
		if strings.Contains(strings.ToLower(parts[len(parts)-1]), qLower) {
			out = append(out, k)
			if len(out) == maxSuggestions {
				break
			}
		}
	}
	return out
}

// ResolveLinks cleans path and resolves symlinks for its existing prefix.
func ResolveLinks(path string) string {
	clean := filepath.Clean(path)
	var tail []string
	for cur := clean; ; {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			slices.Reverse(tail)
			return filepath.Clean(filepath.Join(append([]string{resolved}, tail...)...))
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func isStrictlyBelow(dir, root string) bool {
	rel, err := filepath.Rel(root, dir)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func hasMarkerFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func worktreeMainRoot(wtDir, gitFile string) string {
	line := readSingleLine(gitFile)
	gitdir, ok := strings.CutPrefix(line, "gitdir:")
	if !ok {
		return ""
	}
	if gitdir = strings.TrimSpace(gitdir); gitdir == "" {
		return ""
	}
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(wtDir, gitdir)
	}
	gitdir = filepath.Clean(gitdir)
	if info, err := os.Stat(gitdir); err != nil || !info.IsDir() {
		return ""
	}
	common := readSingleLine(filepath.Join(gitdir, "commondir"))
	if common == "" {
		return ""
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(gitdir, common)
	}
	common = ResolveLinks(common)
	if info, err := os.Stat(common); err != nil || !info.IsDir() || filepath.Base(common) != ".git" {
		return ""
	}
	return filepath.Dir(common)
}

func readSingleLine(path string) string {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func uniqueSorted(items []string) []string {
	out := make([]string, 0, len(items))
	for _, s := range items {
		if s != "" {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func pathParts(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == '/' })
}

func partsMatch(kParts, qParts []string) bool {
	if len(qParts) == 0 || len(kParts) < len(qParts) {
		return false
	}
	return slices.Equal(kParts[len(kParts)-len(qParts):], qParts)
}
