package agy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"xs/internal/core"
	"xs/internal/fsx"
	"xs/internal/index"
	"xs/internal/source"
)

const (
	brainDirName        = "brain"
	systemGeneratedDir  = ".system_generated"
	logsDirName         = "logs"
	sessionMetaFile     = "session.json"
	transcriptFile      = "transcript_full.jsonl"
	summariesDBFile     = "conversation_summaries.db"
	historyFile         = "history.jsonl"
	maxSessionMetaBytes = 4 << 20
)

// BusyTimeout is the default SQLite busy timeout used by New when opening
// conversation_summaries.db read-only.
var BusyTimeout = 5 * time.Second

// Compile-time check that *Source satisfies source.Source.
var _ source.Source = (*Source)(nil)

// Source reads agy CLI sessions from a configured root folder.
type Source struct {
	name        string
	root        string
	worker      bool
	busyTimeout time.Duration

	mu   sync.RWMutex
	meta map[string][]byte // native ID -> marshaled ID/session.json bytes from last List
}

// New returns an agy Source configured with name, root folder, and worker trust flag.
func New(name, root string, worker bool) *Source {
	return &Source{
		name:        name,
		root:        root,
		worker:      worker,
		busyTimeout: BusyTimeout,
		meta:        map[string][]byte{},
	}
}

// SetBusyTimeout sets the SQLite busy timeout used by this Source when reading
// conversation_summaries.db. A non-positive duration restores the 5s default.
func (s *Source) SetBusyTimeout(d time.Duration) {
	s.mu.Lock()
	s.busyTimeout = d
	s.mu.Unlock()
}

// Name returns the configured source name.
func (s *Source) Name() string {
	return s.name
}

// sessionMeta is written as ID/session.json. Folders must stay the first field.
type sessionMeta struct {
	Folders []string `json:"folders"`
	Title   string   `json:"title"`
	Typed   bool     `json:"typed"`
}

type summaryRow struct {
	title       string
	folders     []string
	ownUnplaced bool
	parents     []string
}

type foundTranscript struct {
	id   string
	info os.FileInfo
}

// List discovers agy sessions under the configured root, newest first.
// Only brain/ID/.system_generated/logs/transcript_full.jsonl,
// conversation_summaries.db, and history.jsonl are ever opened, without
// following symlinks.
func (s *Source) List(ctx context.Context) ([]source.Item, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("agy list %s: %w", s.root, err)
	}
	r, err := os.OpenRoot(s.root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("agy list %s: %w: %w", s.root, source.ErrRoot, pathCause(err))
	}
	defer func() { _ = r.Close() }()

	brainDir, err := openListDir(r, brainDirName)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("agy list %s: %w: %w", s.root, source.ErrRoot, err)
	}
	if brainDir == nil {
		return nil, nil
	}
	idEntries, err := brainDir.ReadDir(-1)
	_ = brainDir.Close()
	if err != nil {
		return nil, fmt.Errorf("agy list %s: %w: %w", s.root, source.ErrRoot, pathCause(err))
	}

	var (
		found []foundTranscript
		errs  []error
	)
	for _, ent := range idEntries {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("agy list %s: %w", s.root, err)
		}
		if ent.Type()&os.ModeSymlink != 0 || !ent.Type().IsDir() {
			continue
		}
		id := ent.Name()
		if !(core.SessionID{Source: s.name, Native: id}).Valid() {
			continue
		}
		info, ok, lerr := statTranscript(r, id)
		if lerr != nil {
			errs = append(errs, fmt.Errorf("agy list %s/%s: %w", brainDirName, id, lerr))
			continue
		}
		if !ok {
			continue
		}
		found = append(found, foundTranscript{id: id, info: info})
	}
	if len(found) == 0 {
		return nil, errors.Join(errs...)
	}

	lfi, err := r.Lstat(summariesDBFile)
	if err != nil {
		return nil, fmt.Errorf("agy list %s: %w: %w", s.root, source.ErrRoot, pathCause(err))
	}
	if lfi.Mode()&os.ModeSymlink != 0 || !lfi.Mode().IsRegular() {
		return nil, fmt.Errorf("agy list %s: %w: %s is not a regular file", s.root, source.ErrRoot, summariesDBFile)
	}

	s.mu.RLock()
	timeout := s.busyTimeout
	s.mu.RUnlock()

	summaries, err := loadSummaries(ctx, filepath.Join(s.root, summariesDBFile), timeout)
	if err != nil {
		return nil, fmt.Errorf("agy list %s: %w: %w", s.root, source.ErrRoot, err)
	}

	typed, err := loadTypedSessions(ctx, r, s.root)
	if err != nil {
		errs = append(errs, fmt.Errorf("agy list %s: %w", s.root, err))
	}

	newMeta := make(map[string][]byte, len(found))
	items := make([]source.Item, 0, len(found))
	for _, ft := range found {
		folders, unplaced := resolvePlacement(summaries, ft.id)
		var title string
		if row, ok := summaries[ft.id]; ok {
			title = row.title
		}
		meta := sessionMeta{
			Title: title,
			Typed: typed[ft.id],
		}
		if !unplaced {
			meta.Folders = folders
		}
		data, err := json.Marshal(meta)
		if err != nil {
			errs = append(errs, fmt.Errorf("agy list %s: marshal session meta: %w", ft.id, err))
			continue
		}
		data = append(data, '\n')
		sum := sha256.Sum256(data)
		newMeta[ft.id] = data
		items = append(items, source.Item{
			ID: core.SessionID{Source: s.name, Native: ft.id},
			Files: []source.File{
				{Rel: ft.id + "/" + sessionMetaFile, Size: int64(len(data)), Sum: hex.EncodeToString(sum[:])},
				{Rel: ft.id + "/" + transcriptFile, Size: ft.info.Size()},
			},
			Modified: ft.info.ModTime(),
		})
	}

	s.mu.Lock()
	s.meta = newMeta
	s.mu.Unlock()

	sort.Slice(items, func(i, j int) bool {
		if !items[i].Modified.Equal(items[j].Modified) {
			return items[i].Modified.After(items[j].Modified)
		}
		return items[i].ID.Native < items[j].ID.Native
	})
	return items, errors.Join(errs...)
}

// Open returns ID/session.json from the last List or opens the matching
// brain/ID/.system_generated/logs/transcript_full.jsonl without following links.
func (s *Source) Open(ctx context.Context, it source.Item, f source.File) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("agy open %s: %w", f.Rel, err)
	}
	id, base, ok := s.splitItemRel(f.Rel)
	if !ok {
		return nil, fmt.Errorf("agy open %s: refused file name", f.Rel)
	}
	if it.ID.Native != "" && id != it.ID.Native {
		return nil, fmt.Errorf("agy open %s: session id mismatch", f.Rel)
	}
	switch base {
	case sessionMetaFile:
		s.mu.RLock()
		data, exists := s.meta[id]
		s.mu.RUnlock()
		if !exists {
			return nil, fmt.Errorf("agy open %s: %w", f.Rel, os.ErrNotExist)
		}
		return io.NopCloser(bytes.NewReader(data)), nil
	case transcriptFile:
		rel := brainDirName + "/" + id + "/" + systemGeneratedDir + "/" + logsDirName + "/" + transcriptFile
		rc, err := fsx.OpenRegular(s.root, rel)
		if err != nil {
			return nil, fmt.Errorf("agy open %s: %w", f.Rel, err)
		}
		return rc, nil
	default:
		return nil, fmt.Errorf("agy open %s: refused file name", f.Rel)
	}
}

// Cwds returns every folder recorded in ID/session.json via open. Placement is
// source.Unplaced when session.json is missing, invalid, has null/empty folders,
// or holds any non-absolute, NUL-containing, or redacted path.
func (s *Source) Cwds(ctx context.Context, it source.Item, open source.Opener) ([]string, source.Placement, error) {
	if err := ctx.Err(); err != nil {
		return nil, source.Unplaced, fmt.Errorf("agy cwds %s: %w", it.ID, err)
	}
	if open == nil {
		return nil, source.Unplaced, fmt.Errorf("agy cwds %s: nil opener", it.ID)
	}
	metaFile := findItemFile(it, sessionMetaFile)
	if metaFile == nil {
		return nil, source.Unplaced, nil
	}
	meta, valid, err := readSessionMeta(ctx, open, *metaFile)
	if err != nil {
		return nil, source.Unplaced, fmt.Errorf("agy cwds %s/%s: %w", it.ID, metaFile.Rel, err)
	}
	if !valid {
		return nil, source.Unplaced, nil
	}
	cwds, unplaced := validateMetaFolders(meta.Folders)
	if unplaced {
		return nil, source.Unplaced, nil
	}
	return cwds, source.Placed, nil
}

func (s *Source) splitItemRel(rel string) (id, base string, ok bool) {
	if strings.ContainsAny(rel, "\\\x00") {
		return "", "", false
	}
	parts := strings.Split(rel, "/")
	if len(parts) != 2 {
		return "", "", false
	}
	id, base = parts[0], parts[1]
	if id == "" || id == "." || id == ".." || base == "" || base == "." || base == ".." {
		return "", "", false
	}
	if !(core.SessionID{Source: s.name, Native: id}).Valid() {
		return "", "", false
	}
	return id, base, true
}

func findItemFile(it source.Item, wantBase string) *source.File {
	for i := range it.Files {
		f := it.Files[i]
		if strings.ContainsAny(f.Rel, "\\\x00") {
			continue
		}
		parts := strings.Split(f.Rel, "/")
		if len(parts) != 2 || parts[0] != it.ID.Native || parts[1] != wantBase {
			continue
		}
		cp := f
		return &cp
	}
	return nil
}

func readSessionMeta(ctx context.Context, open source.Opener, f source.File) (sessionMeta, bool, error) {
	rc, err := open(ctx, f)
	if err != nil {
		return sessionMeta{}, false, err
	}
	data, readErr := io.ReadAll(io.LimitReader(rc, maxSessionMetaBytes+1))
	closeErr := rc.Close()
	if readErr != nil {
		return sessionMeta{}, false, readErr
	}
	if closeErr != nil {
		return sessionMeta{}, false, closeErr
	}
	if len(data) > maxSessionMetaBytes {
		return sessionMeta{}, false, nil
	}
	var meta sessionMeta
	if json.Unmarshal(data, &meta) != nil {
		return sessionMeta{}, false, nil
	}
	return meta, true, nil
}

func validateMetaFolders(folders []string) ([]string, bool) {
	if len(folders) == 0 {
		return nil, true
	}
	seen := make(map[string]bool, len(folders))
	out := make([]string, 0, len(folders))
	for _, c := range folders {
		if c == "" || !filepath.IsAbs(c) || strings.ContainsRune(c, 0) || strings.Contains(c, "[REDACTED:") {
			return nil, true
		}
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return nil, true
	}
	return out, false
}

func statTranscript(r *os.Root, id string) (os.FileInfo, bool, error) {
	dirs := []string{
		brainDirName + "/" + id,
		brainDirName + "/" + id + "/" + systemGeneratedDir,
		brainDirName + "/" + id + "/" + systemGeneratedDir + "/" + logsDirName,
	}
	for _, d := range dirs {
		fi, err := r.Lstat(d)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ELOOP) {
				return nil, false, nil
			}
			return nil, false, pathCause(err)
		}
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return nil, false, nil
		}
	}
	rel := dirs[len(dirs)-1] + "/" + transcriptFile
	fi, err := r.Lstat(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ELOOP) {
			return nil, false, nil
		}
		return nil, false, pathCause(err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return nil, false, nil
	}
	return fi, true, nil
}

func loadSummaries(ctx context.Context, dbPath string, busyTimeout time.Duration) (map[string]*summaryRow, error) {
	db, err := index.OpenSQLiteReadOnly(ctx, dbPath, busyTimeout)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()

	cols, err := tableColumns(ctx, db, "conversation_summaries")
	if err != nil {
		return nil, err
	}
	if !cols["conversation_id"] || !cols["workspace_uris"] {
		return nil, errors.New("conversation_summaries missing required columns")
	}

	hasTitle := cols["title"]
	hasParent := cols["parent_conversation_id"]
	hasSpawner := cols["spawner_conversation_id"]

	selectCols := []string{"conversation_id", "workspace_uris"}
	if hasTitle {
		selectCols = append(selectCols, "title")
	}
	if hasParent {
		selectCols = append(selectCols, "parent_conversation_id")
	}
	if hasSpawner {
		selectCols = append(selectCols, "spawner_conversation_id")
	}

	query := "SELECT " + strings.Join(selectCols, ", ") + " FROM conversation_summaries"
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("query conversation_summaries: %w", err)
	}
	defer func() { _ = rows.Close() }()

	result := map[string]*summaryRow{}
	for rows.Next() {
		var (
			id      sql.NullString
			uris    sql.NullString
			title   sql.NullString
			parent  sql.NullString
			spawner sql.NullString
		)
		dest := []any{&id, &uris}
		if hasTitle {
			dest = append(dest, &title)
		}
		if hasParent {
			dest = append(dest, &parent)
		}
		if hasSpawner {
			dest = append(dest, &spawner)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, fmt.Errorf("scan conversation_summaries: %w", err)
		}
		if !id.Valid || id.String == "" {
			continue
		}
		folders, ownUnplaced := parseWorkspaceURIs(uris)
		sr := &summaryRow{
			title:       title.String,
			folders:     folders,
			ownUnplaced: ownUnplaced,
		}
		if parent.Valid && parent.String != "" {
			sr.parents = appendUnique(sr.parents, parent.String)
		}
		if spawner.Valid && spawner.String != "" {
			sr.parents = appendUnique(sr.parents, spawner.String)
		}
		result[id.String] = sr
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read conversation_summaries: %w", err)
	}
	_ = rows.Close()

	parentCols, err := tableColumns(ctx, db, "conversation_parents")
	if err != nil {
		return nil, err
	}
	if parentCols["conversation_id"] && parentCols["parent_id"] {
		prows, err := db.QueryContext(ctx, `SELECT conversation_id, parent_id FROM conversation_parents`)
		if err != nil {
			return nil, fmt.Errorf("query conversation_parents: %w", err)
		}
		defer func() { _ = prows.Close() }()
		for prows.Next() {
			var cid, pid sql.NullString
			if err := prows.Scan(&cid, &pid); err != nil {
				return nil, fmt.Errorf("scan conversation_parents: %w", err)
			}
			if !cid.Valid || !pid.Valid || cid.String == "" || pid.String == "" {
				continue
			}
			if sr, ok := result[cid.String]; ok {
				sr.parents = appendUnique(sr.parents, pid.String)
			}
		}
		if err := prows.Err(); err != nil {
			return nil, fmt.Errorf("read conversation_parents: %w", err)
		}
	}
	return result, nil
}

func tableColumns(ctx context.Context, db *sql.DB, table string) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, "PRAGMA table_info("+table+")")
	if err != nil {
		return nil, fmt.Errorf("table_info %s: %w", table, err)
	}
	defer func() { _ = rows.Close() }()
	cols := map[string]bool{}
	for rows.Next() {
		var (
			cid     int
			name    string
			typ     string
			notnull int
			dflt    sql.NullString
			pk      int
		)
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return nil, fmt.Errorf("scan table_info %s: %w", table, err)
		}
		cols[name] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read table_info %s: %w", table, err)
	}
	return cols, nil
}

func parseWorkspaceURIs(raw sql.NullString) ([]string, bool) {
	if !raw.Valid || strings.TrimSpace(raw.String) == "" {
		return nil, true
	}
	var elems []json.RawMessage
	if json.Unmarshal([]byte(raw.String), &elems) != nil || len(elems) == 0 {
		return nil, true
	}
	var folders []string
	for _, el := range elems {
		var s string
		if json.Unmarshal(el, &s) != nil {
			return nil, true
		}
		p, ok := parseFileURI(s)
		if !ok {
			return nil, true
		}
		folders = appendUnique(folders, p)
	}
	if len(folders) == 0 {
		return nil, true
	}
	return folders, false
}

func parseFileURI(s string) (string, bool) {
	if !strings.HasPrefix(s, "file://") {
		return "", false
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", false
	}
	if u.Scheme != "file" || u.Host != "" || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", false
	}
	p := u.Path
	if p == "" || !filepath.IsAbs(p) || strings.ContainsRune(p, 0) {
		return "", false
	}
	return p, true
}

func resolvePlacement(rows map[string]*summaryRow, id string) ([]string, bool) {
	visiting := map[string]bool{}
	visited := map[string]bool{}
	var folders []string
	var unplaced bool

	var visit func(cur string)
	visit = func(cur string) {
		if unplaced {
			return
		}
		if visiting[cur] {
			unplaced = true
			return
		}
		if visited[cur] {
			return
		}
		row, ok := rows[cur]
		if !ok || row.ownUnplaced || len(row.folders) == 0 {
			unplaced = true
			return
		}
		visiting[cur] = true
		for _, f := range row.folders {
			folders = appendUnique(folders, f)
		}
		for _, p := range row.parents {
			visit(p)
			if unplaced {
				return
			}
		}
		delete(visiting, cur)
		visited[cur] = true
	}

	visit(id)
	if unplaced || len(folders) == 0 {
		return nil, true
	}
	return folders, false
}

func loadTypedSessions(ctx context.Context, r *os.Root, root string) (map[string]bool, error) {
	typed := map[string]bool{}
	lfi, err := r.Lstat(historyFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ELOOP) {
			return typed, nil
		}
		return typed, errors.New("history file unreadable")
	}
	if lfi.Mode()&os.ModeSymlink != 0 || !lfi.Mode().IsRegular() {
		return typed, nil
	}
	f, err := fsx.OpenRegular(root, historyFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return typed, nil
		}
		return typed, errors.New("history file unreadable")
	}
	readErr := readJSONLLines(f, func(line []byte, _ bool) {
		if ctx.Err() != nil {
			return
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return
		}
		var rec struct {
			ConversationID string `json:"conversationId"`
		}
		if json.Unmarshal(trimmed, &rec) == nil && rec.ConversationID != "" {
			typed[rec.ConversationID] = true
		}
	})
	closeErr := f.Close()
	if ctx.Err() != nil {
		return typed, ctx.Err()
	}
	if readErr != nil || closeErr != nil {
		return typed, errors.New("history file unreadable")
	}
	return typed, nil
}

func appendUnique(dst []string, val string) []string {
	for _, existing := range dst {
		if existing == val {
			return dst
		}
	}
	return append(dst, val)
}

func openListDir(r *os.Root, dirRel string) (*os.File, error) {
	flags := os.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW
	f, err := r.OpenFile(dirRel, flags, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, os.ErrNotExist
		}
		if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
			return nil, nil
		}
		if lfi, lerr := r.Lstat(dirRel); lerr == nil && lfi.Mode()&os.ModeSymlink != 0 {
			return nil, nil
		}
		return nil, pathCause(err)
	}
	lfi, lerr := r.Lstat(dirRel)
	if lerr != nil {
		_ = f.Close()
		if errors.Is(lerr, os.ErrNotExist) {
			return nil, os.ErrNotExist
		}
		if errors.Is(lerr, syscall.ELOOP) || errors.Is(lerr, syscall.ENOTDIR) {
			return nil, nil
		}
		return nil, pathCause(lerr)
	}
	if lfi.Mode()&os.ModeSymlink != 0 || !lfi.IsDir() {
		_ = f.Close()
		return nil, nil
	}
	fi, ferr := f.Stat()
	if ferr != nil {
		_ = f.Close()
		return nil, pathCause(ferr)
	}
	if !os.SameFile(lfi, fi) {
		_ = f.Close()
		return nil, nil
	}
	return f, nil
}

func pathCause(err error) error {
	for {
		var pe *os.PathError
		if !errors.As(err, &pe) || pe.Err == nil || pe.Err == err {
			return err
		}
		err = pe.Err
	}
}

func readJSONLLines(r io.Reader, fn func(line []byte, hasNL bool)) error {
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadBytes('\n')
		if err == nil {
			fn(line, true)
			continue
		}
		if err == io.EOF {
			if len(line) > 0 {
				fn(line, false)
			}
			return nil
		}
		return err
	}
}
