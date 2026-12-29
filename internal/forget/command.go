package forget

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"

	"xs/internal/core"
	"xs/internal/index"
	"xs/internal/lock"
	"xs/internal/search"
)

const maxKeptByParent = 5

// Command runs xs forget for either a session ID (full source:native, or a
// whole native ID matching one indexed session) or a folder path under held.
// A folder asks for confirmation unless yes is true, requiring "yes". A nil
// in, or one that ends without a line, means that no person can answer.
func Command(ctx context.Context, held *lock.Held, dataDir string, db *index.DB, id, dir string, yes bool, markers []string, in io.Reader, out io.Writer) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("forget: %w", err)
	}
	if held == nil || dataDir == "" || db == nil || db.SQL() == nil || out == nil || (id == "") == (dir == "") || (id != "" && len(markers) == 0) {
		return fmt.Errorf("forget: nil lock, invalid arg, or need exactly one of id or folder")
	}
	if id != "" {
		var sid core.SessionID
		var err error
		if strings.ContainsRune(id, ':') {
			sid, err = core.ParseSessionID(id)
		} else {
			sid, err = resolveNativeID(ctx, db, id)
		}
		if err != nil {
			return err
		}
		if err := Session(ctx, held, dataDir, db, sid); err != nil {
			return err
		}
		if err := writeSummary(out, 1); err != nil {
			return err
		}
		kept, err := search.NamedByParent(ctx, db, dataDir, sid.String(), markers)
		if err != nil {
			return err
		}
		return writeKeptByParent(out, kept)
	}
	ids, err := InFolder(ctx, db, dir)
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		_, _ = fmt.Fprintf(out, "No sessions found for %q.\n", dir)
		_, err := Folder(ctx, held, dataDir, db, dir)
		return errors.Join(fmt.Errorf("no sessions found for %q", dir), err)
	}
	if !yes {
		if _, err := fmt.Fprintf(out, "This will erase %d session%s for %q for good. Type \"yes\" to continue: ", len(ids), sfx(len(ids)), dir); err != nil {
			return err
		}
		var line string
		if in != nil {
			if line, err = bufio.NewReader(in).ReadString('\n'); err != nil && !errors.Is(err, io.EOF) {
				return err
			}
		}
		if line == "" {
			_, _ = fmt.Fprintln(out)
			return errors.New("nothing was erased; a person has to run this in a terminal window of its own and type \"yes\" there; with ! in an AI session it does not work")
		}
		if strings.TrimRight(line, "\r\n") != "yes" {
			_, err := fmt.Fprintln(out, "Nothing was erased.")
			return err
		}
	}
	erased, err := Folder(ctx, held, dataDir, db, dir)
	return errors.Join(err, writeSummary(out, erased))
}

func resolveNativeID(ctx context.Context, db *index.DB, nativeID string) (core.SessionID, error) {
	rows, err := db.SQL().QueryContext(ctx, `SELECT id FROM sessions WHERE native_id = ? LIMIT 2`, nativeID)
	if err != nil {
		return core.SessionID{}, fmt.Errorf("forget: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var matches []string
	for rows.Next() {
		var full string
		if err := rows.Scan(&full); err != nil {
			return core.SessionID{}, fmt.Errorf("forget: %w", err)
		}
		matches = append(matches, full)
	}
	if err := rows.Err(); err != nil {
		return core.SessionID{}, fmt.Errorf("forget: %w", err)
	}
	if len(matches) != 1 {
		if strings.IndexFunc(nativeID, unicode.IsControl) >= 0 {
			return core.SessionID{}, fmt.Errorf("write the whole ID with its source in front, such as %q", "claude:"+nativeID)
		}
		return core.SessionID{}, fmt.Errorf("write the whole ID with its source in front, such as claude:%s", nativeID)
	}
	return core.ParseSessionID(matches[0])
}

func sfx(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func writeSummary(out io.Writer, n int) error {
	_, err := fmt.Fprintf(out, "Erased %d session%s.\nNot touched: the AI tools' own copies (Claude Code: ~/.claude/projects, agy: ~/.gemini/antigravity-cli, Grok: ~/.grok/sessions), a workers' drop folder, and backups of xs's data folder.\n", n, sfx(n))
	return err
}

func writeKeptByParent(out io.Writer, ids []string) error {
	n := len(ids)
	if n == 0 {
		return nil
	}
	show := min(n, maxKeptByParent)
	clean := make([]string, show)
	for i := range show {
		clean[i] = core.SanitizeLine(ids[i])
	}
	list := strings.Join(clean, ", ")
	switch {
	case n == 1:
		_, err := fmt.Fprintf(out, "1 session names it as its parent and stays: %s.\n", list)
		return err
	case n <= maxKeptByParent:
		_, err := fmt.Fprintf(out, "%d sessions name it as their parent and stay: %s.\n", n, list)
		return err
	default:
		_, err := fmt.Fprintf(out, "%d sessions name it as their parent and stay: %s and %d more.\n", n, list, n-maxKeptByParent)
		return err
	}
}
