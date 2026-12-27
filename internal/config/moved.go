package config

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Move records a folder that moved from Old to New.
type Move struct {
	Old string `json:"old"`
	New string `json:"new"`
}

// Follow returns each folder that dir moved to, in order, with the last entry
// being where it is now. It returns nil when dir never moved or is invalid.
// When multiple rules match, the longest Old wins, and each move is used at
// most once so Follow always terminates.
func Follow(moved []Move, dir string) []string {
	if len(moved) == 0 || !isValidMovePath(dir) {
		return nil
	}
	clean := make([]Move, len(moved))
	valid := make([]bool, len(moved))
	for i, m := range moved {
		if isValidMovePath(m.Old) && isValidMovePath(m.New) {
			clean[i] = Move{Old: filepath.Clean(m.Old), New: filepath.Clean(m.New)}
			valid[i] = true
		}
	}
	cur := filepath.Clean(dir)
	used := make([]bool, len(moved))
	var out []string
	for {
		best := -1
		bestLen := -1
		bestNext := ""
		for i, m := range clean {
			if !valid[i] || used[i] {
				continue
			}
			if next, ok := applyMove(m.Old, m.New, cur); ok && len(m.Old) > bestLen {
				best = i
				bestLen = len(m.Old)
				bestNext = next
			}
		}
		if best < 0 {
			return out
		}
		used[best] = true
		cur = bestNext
		out = append(out, cur)
	}
}

func isValidMovePath(p string) bool {
	return p != "" && !strings.ContainsRune(p, 0) && filepath.IsAbs(p) && filepath.Clean(p) != string(filepath.Separator)
}

func applyMove(oldClean, newClean, cur string) (string, bool) {
	if cur == oldClean {
		return newClean, true
	}
	if strings.HasPrefix(cur, oldClean+string(filepath.Separator)) {
		return newClean + cur[len(oldClean):], true
	}
	return "", false
}

func validateMoved(moved []Move) error {
	clean := make([]Move, len(moved))
	seenOld := make(map[string]int, len(moved))
	sep := string(filepath.Separator)
	for i, m := range moved {
		oldClean, err := validateMovePath(fmt.Sprintf("moved[%d].old", i), m.Old)
		if err != nil {
			return err
		}
		newClean, err := validateMovePath(fmt.Sprintf("moved[%d].new", i), m.New)
		if err != nil {
			return err
		}
		if prev, ok := seenOld[oldClean]; ok {
			return fmt.Errorf("moved[%d].old %q duplicates moved[%d].old", i, oldClean, prev)
		}
		seenOld[oldClean] = i
		if newClean == oldClean || strings.HasPrefix(newClean, oldClean+sep) {
			return fmt.Errorf("moved[%d] (%q -> %q): move loop", i, oldClean, newClean)
		}
		clean[i] = Move{Old: oldClean, New: newClean}
	}
	for i := range clean {
		cur := clean[i].Old
		used := make([]bool, len(clean))
		for {
			best := -1
			bestLen := -1
			bestNext := ""
			for j, m := range clean {
				if next, ok := applyMove(m.Old, m.New, cur); ok && len(m.Old) > bestLen {
					best = j
					bestLen = len(m.Old)
					bestNext = next
				}
			}
			if best < 0 {
				break
			}
			if used[best] {
				return fmt.Errorf("moved[%d] (%q -> %q): move loop", best, clean[best].Old, clean[best].New)
			}
			used[best] = true
			cur = bestNext
		}
	}
	return nil
}

func validateMovePath(label, p string) (string, error) {
	if strings.ContainsRune(p, 0) {
		return "", fmt.Errorf("%s must not contain a zero byte", label)
	}
	if p == "" || !filepath.IsAbs(p) {
		return "", fmt.Errorf("%s must be an absolute path: %q", label, p)
	}
	clean := filepath.Clean(p)
	if clean == string(filepath.Separator) {
		return "", fmt.Errorf("%s must not be \"/\"", label)
	}
	return clean, nil
}
