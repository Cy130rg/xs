package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"debug/macho"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	root := filepath.Clean(filepath.Join(wd, "..", ".."))
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("locate repo root from %s: %v", wd, err)
	}
	return root
}

func copyRepo(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			if rel == ".git" || strings.HasPrefix(rel, ".git"+string(filepath.Separator)) {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), data, info.Mode().Perm()|0o200)
	})
	if err != nil {
		t.Fatalf("copy repo from %s to %s: %v", src, dst, err)
	}
}

func listDirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir %s: %v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	slices.Sort(names)
	return names
}

func extractArchive(t *testing.T, archivePath, dstDir string) {
	t.Helper()
	f, err := os.Open(archivePath)
	if err != nil {
		t.Fatalf("open archive %s: %v", archivePath, err)
	}
	defer func() { _ = f.Close() }()

	gr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("gzip reader %s: %v", archivePath, err)
	}
	defer func() { _ = gr.Close() }()

	tr := tar.NewReader(gr)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar next %s: %v", archivePath, err)
		}
		outPath := filepath.Join(dstDir, filepath.FromSlash(hdr.Name))
		if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
			t.Fatalf("mkdir parent for %s: %v", outPath, err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("tar read %s: %v", hdr.Name, err)
		}
		if err := os.WriteFile(outPath, data, os.FileMode(hdr.Mode)&0o777); err != nil {
			t.Fatalf("write extracted %s: %v", outPath, err)
		}
	}
}

func makeFakeID(t *testing.T, uid string) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nif [ \"${1:-}\" = \"-u\" ]; then\n  printf '%s\\n' " + uid + "\n  exit 0\nfi\nexit 1\n"
	path := filepath.Join(dir, "id")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake id: %v", err)
	}
	return dir
}

func buildReleaseEnv(home, idDir string) []string {
	pathVal := idDir + ":/usr/bin:/bin"
	return []string{
		"HOME=" + home,
		"PATH=" + pathVal,
		"LC_ALL=C",
	}
}

func runCmd(t *testing.T, dir string, env []string, name string, args ...string) (string, string, error) {
	t.Helper()
	cmd := exec.Command(name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if env != nil {
		cmd.Env = env
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func TestVersionAndGoVersionValidation(t *testing.T) {
	root := repoRoot(t)
	badVersions := []string{
		"",
		"1.2.3",
		"v1.2",
		"v1.2.3-rc1",
		"v01.2.3",
		"v1.2.3.4",
		"../v1.0.0",
		"v1.0.0 ",
	}
	for _, v := range badVersions {
		t.Run("bad_version_"+strings.ReplaceAll(v, "/", "_"), func(t *testing.T) {
			var out, errBuf bytes.Buffer
			code := run(context.Background(), root, []string{"-version", v, "-out", t.TempDir()}, &out, &errBuf)
			if code == 0 {
				t.Fatalf("expected non-zero exit for version %q, got 0", v)
			}
			if !strings.Contains(errBuf.String(), "version") {
				t.Fatalf("expected version error message, got %q", errBuf.String())
			}
		})
	}

	t.Run("missing_out", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		if code := run(context.Background(), root, []string{"-version", "v0.1.0"}, &out, &errBuf); code == 0 {
			t.Fatal("expected non-zero exit when -out is missing")
		}
	})

	t.Run("extra_arg", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		if code := run(context.Background(), root, []string{"-version", "v0.1.0", "-out", t.TempDir(), "extra"}, &out, &errBuf); code == 0 {
			t.Fatal("expected non-zero exit with extra positional arg")
		}
	})

	t.Run("go_version_mismatch", func(t *testing.T) {
		t.Setenv("GOTOOLCHAIN", "auto")
		tmpSrc := filepath.Join(t.TempDir(), "repo")
		if err := os.MkdirAll(tmpSrc, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(tmpSrc, "go.mod"), []byte("module xs\n\ngo 1.99.0\n"), 0o644); err != nil {
			t.Fatalf("write go.mod: %v", err)
		}
		_, err := buildRelease(context.Background(), tmpSrc, "v0.1.0", t.TempDir())
		if err == nil {
			t.Fatal("expected error for mismatched go version")
		}
		if !strings.Contains(err.Error(), "go version mismatch") {
			t.Fatalf("expected go version mismatch error, got: %v", err)
		}
	})
}

func TestReplaceEnv(t *testing.T) {
	base := []string{
		"PATH=/usr/bin:/bin",
		"GOAMD64=v3",
		"GOFIPS140=latest",
		"GOTOOLCHAIN=auto",
		"KEEP=1",
	}
	overrides := baseGoEnv()
	overrides["GOOS"] = "linux"
	got := replaceEnv(base, overrides)

	want := []string{
		"PATH=/usr/bin:/bin",
		"KEEP=1",
		"GOAMD64=v1",
		"GOARM64=v8.0",
		"GOENV=off",
		"GOEXPERIMENT=",
		"GOFIPS140=off",
		"GOFLAGS=",
		"GOOS=linux",
		"GOTOOLCHAIN=local",
		"GOWORK=off",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("replaceEnv() = %v, want %v", got, want)
	}
}

func TestReproducibleRelease(t *testing.T) {
	t.Setenv("GOAMD64", "")
	root := repoRoot(t)
	src1 := filepath.Join(t.TempDir(), "src-one")
	src2 := filepath.Join(t.TempDir(), "source-two-different-name")
	copyRepo(t, root, src1)
	copyRepo(t, root, src2)

	out1 := filepath.Join(t.TempDir(), "out-a")
	out2 := filepath.Join(t.TempDir(), "out-b")

	if _, err := buildRelease(context.Background(), src1, "v0.1.0", out1); err != nil {
		t.Fatalf("buildRelease #1: %v", err)
	}
	if _, err := buildRelease(context.Background(), src2, "v0.1.0", out2); err != nil {
		t.Fatalf("buildRelease #2: %v", err)
	}

	wantFiles := []string{
		"SHA256SUMS",
		"xs-v0.1.0-darwin-arm64.tar.gz",
		"xs-v0.1.0-linux-amd64.tar.gz",
		"xs-v0.1.0-linux-arm64.tar.gz",
		"xs_amd64.deb",
		"xs_arm64.deb",
	}
	got1 := listDirNames(t, out1)
	got2 := listDirNames(t, out2)
	if !slices.Equal(got1, wantFiles) {
		t.Fatalf("out1 files = %v, want %v", got1, wantFiles)
	}
	if !slices.Equal(got2, wantFiles) {
		t.Fatalf("out2 files = %v, want %v", got2, wantFiles)
	}

	sumsBytes, err := os.ReadFile(filepath.Join(out1, "SHA256SUMS"))
	if err != nil {
		t.Fatalf("read out1/SHA256SUMS: %v", err)
	}
	sumsLines := strings.Split(strings.TrimSuffix(string(sumsBytes), "\n"), "\n")
	if len(sumsLines) != 5 {
		t.Fatalf("SHA256SUMS has %d lines, want 5:\n%s", len(sumsLines), string(sumsBytes))
	}
	wantArtifacts := []string{
		"xs-v0.1.0-linux-amd64.tar.gz",
		"xs-v0.1.0-linux-arm64.tar.gz",
		"xs-v0.1.0-darwin-arm64.tar.gz",
		"xs_amd64.deb",
		"xs_arm64.deb",
	}
	for i, line := range sumsLines {
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[1] != wantArtifacts[i] || len(fields[0]) != 64 {
			t.Fatalf("SHA256SUMS line %d = %q, want 64-hex hash and %q", i, line, wantArtifacts[i])
		}
		data, err := os.ReadFile(filepath.Join(out1, wantArtifacts[i]))
		if err != nil {
			t.Fatalf("read out1/%s: %v", wantArtifacts[i], err)
		}
		sum := sha256.Sum256(data)
		if gotSum := hex.EncodeToString(sum[:]); fields[0] != gotSum {
			t.Fatalf("SHA256SUMS %s = %s, want %s", wantArtifacts[i], fields[0], gotSum)
		}
	}

	for _, name := range wantFiles {
		b1, err := os.ReadFile(filepath.Join(out1, name))
		if err != nil {
			t.Fatalf("read out1/%s: %v", name, err)
		}
		b2, err := os.ReadFile(filepath.Join(out2, name))
		if err != nil {
			t.Fatalf("read out2/%s: %v", name, err)
		}
		if !bytes.Equal(b1, b2) {
			t.Fatalf("file %s differs between builds (%d bytes vs %d bytes)", name, len(b1), len(b2))
		}
	}

	t.Run("same_bytes_with_GOAMD64_v3", func(t *testing.T) {
		t.Setenv("GOAMD64", "v3")
		out3 := filepath.Join(t.TempDir(), "out-c")
		if _, err := buildRelease(context.Background(), src1, "v0.1.0", out3); err != nil {
			t.Fatalf("buildRelease with GOAMD64=v3: %v", err)
		}
		got3 := listDirNames(t, out3)
		if !slices.Equal(got3, wantFiles) {
			t.Fatalf("out3 files = %v, want %v", got3, wantFiles)
		}
		for _, name := range wantFiles {
			b1, err := os.ReadFile(filepath.Join(out1, name))
			if err != nil {
				t.Fatalf("read out1/%s: %v", name, err)
			}
			b3, err := os.ReadFile(filepath.Join(out3, name))
			if err != nil {
				t.Fatalf("read out3/%s: %v", name, err)
			}
			if !bytes.Equal(b1, b3) {
				t.Fatalf("file %s differs with GOAMD64=v3 (%d bytes vs %d bytes)", name, len(b1), len(b3))
			}
		}
	})
}

func checkArchiveMetadata(t *testing.T, archivePath string, wantEntries []struct {
	name string
	mode int64
}) {
	t.Helper()
	f, err := os.Open(archivePath)
	if err != nil {
		t.Fatalf("open %s: %v", archivePath, err)
	}
	defer func() { _ = f.Close() }()

	gr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("gzip reader %s: %v", archivePath, err)
	}
	defer func() { _ = gr.Close() }()

	if gr.Name != "" {
		t.Errorf("%s: gzip Name = %q, want empty", archivePath, gr.Name)
	}
	if gr.Comment != "" {
		t.Errorf("%s: gzip Comment = %q, want empty", archivePath, gr.Comment)
	}
	if len(gr.Extra) != 0 {
		t.Errorf("%s: gzip Extra length = %d, want 0", archivePath, len(gr.Extra))
	}
	if !gr.ModTime.IsZero() {
		t.Errorf("%s: gzip ModTime = %v, want zero", archivePath, gr.ModTime)
	}

	tr := tar.NewReader(gr)
	var got []struct {
		name string
		mode int64
	}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar next %s: %v", archivePath, err)
		}
		if hdr.Typeflag != tar.TypeReg {
			t.Errorf("%s:%s typeflag = %v, want TypeReg", archivePath, hdr.Name, hdr.Typeflag)
		}
		if hdr.Uid != 0 || hdr.Gid != 0 {
			t.Errorf("%s:%s uid/gid = %d/%d, want 0/0", archivePath, hdr.Name, hdr.Uid, hdr.Gid)
		}
		if hdr.Uname != "" || hdr.Gname != "" {
			t.Errorf("%s:%s uname/gname = %q/%q, want empty", archivePath, hdr.Name, hdr.Uname, hdr.Gname)
		}
		if hdr.ModTime.Unix() != 0 {
			t.Errorf("%s:%s ModTime = %v, want unix epoch", archivePath, hdr.Name, hdr.ModTime)
		}
		if !hdr.AccessTime.IsZero() {
			t.Errorf("%s:%s AccessTime = %v, want zero", archivePath, hdr.Name, hdr.AccessTime)
		}
		if !hdr.ChangeTime.IsZero() {
			t.Errorf("%s:%s ChangeTime = %v, want zero", archivePath, hdr.Name, hdr.ChangeTime)
		}
		got = append(got, struct {
			name string
			mode int64
		}{name: hdr.Name, mode: hdr.Mode & 0o777})
	}
	if !slices.Equal(got, wantEntries) {
		t.Fatalf("%s entries = %+v, want %+v", archivePath, got, wantEntries)
	}
}

func readArchiveFiles(t *testing.T, archivePath string) map[string][]byte {
	t.Helper()
	f, err := os.Open(archivePath)
	if err != nil {
		t.Fatalf("open archive %s: %v", archivePath, err)
	}
	defer func() { _ = f.Close() }()

	gr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("gzip reader %s: %v", archivePath, err)
	}
	defer func() { _ = gr.Close() }()

	files := make(map[string][]byte)
	tr := tar.NewReader(gr)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar next %s: %v", archivePath, err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("tar read %s: %v", hdr.Name, err)
		}
		files[hdr.Name] = data
	}
	return files
}

var (
	mdInlineLinkPattern = regexp.MustCompile(`\]\(\s*(<[^>]*>|[^\s)]+)(?:\s+(?:"[^"]*"|'[^']*'|\([^)]*\)))?\s*\)`)
	mdRefDefPattern     = regexp.MustCompile(`^\s{0,3}\[[^\]]+\]:\s*(<[^>]*>|\S+)`)
	urlSchemePattern    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)
)

func stripInlineCodeSpans(line string) string {
	var b strings.Builder
	i := 0
	for i < len(line) {
		if line[i] != '`' {
			b.WriteByte(line[i])
			i++
			continue
		}
		end := i
		for end < len(line) && line[end] == '`' {
			end++
		}
		ticks := line[i:end]
		closeIdx := strings.Index(line[end:], ticks)
		if closeIdx < 0 {
			b.WriteString(ticks)
			i = end
			continue
		}
		i = end + closeIdx + len(ticks)
	}
	return b.String()
}

func extractMarkdownLinks(content string) []string {
	var links []string
	var fenceChar byte
	var fenceLen int
	for _, rawLine := range strings.Split(content, "\n") {
		trimmed := strings.TrimLeft(rawLine, " \t")
		if fenceChar != 0 {
			n := 0
			for n < len(trimmed) && trimmed[n] == fenceChar {
				n++
			}
			if n >= fenceLen && strings.TrimSpace(trimmed[n:]) == "" {
				fenceChar = 0
				fenceLen = 0
			}
			continue
		}
		if len(trimmed) >= 3 && (trimmed[0] == '`' || trimmed[0] == '~') {
			ch := trimmed[0]
			n := 0
			for n < len(trimmed) && trimmed[n] == ch {
				n++
			}
			if n >= 3 {
				fenceChar = ch
				fenceLen = n
				continue
			}
		}
		line := stripInlineCodeSpans(rawLine)
		for _, m := range mdInlineLinkPattern.FindAllStringSubmatch(line, -1) {
			dest := strings.TrimPrefix(strings.TrimSuffix(m[1], ">"), "<")
			links = append(links, dest)
		}
		if m := mdRefDefPattern.FindStringSubmatch(line); m != nil {
			dest := strings.TrimPrefix(strings.TrimSuffix(m[1], ">"), "<")
			links = append(links, dest)
		}
	}
	return links
}

func verifyDocRelativeLinks(files map[string][]byte, pages []string) (int, []string) {
	checked := 0
	var problems []string
	for _, page := range pages {
		data, ok := files[page]
		if !ok {
			problems = append(problems, page+": missing from archive")
			continue
		}
		for _, dest := range extractMarkdownLinks(string(data)) {
			if dest == "" || strings.HasPrefix(dest, "#") || urlSchemePattern.MatchString(dest) {
				continue
			}
			target := dest
			if idx := strings.IndexAny(target, "#?"); idx >= 0 {
				target = target[:idx]
			}
			if target == "" {
				continue
			}
			checked++
			if strings.HasPrefix(target, "/") {
				problems = append(problems, page+": absolute link "+dest)
				continue
			}
			resolved := path.Clean(path.Join(path.Dir(page), target))
			if _, exists := files[resolved]; !exists {
				problems = append(problems, page+": link "+dest+" -> "+resolved+" not in archive")
			}
		}
	}
	return checked, problems
}

func TestVerifyDocRelativeLinksHelper(t *testing.T) {
	files := map[string][]byte{
		"docs/a.md": []byte(strings.Join([]string{
			"See [b](b.md) and [sec](b.md#heading) and [angle](<b.md> \"title\").",
			"External [web](https://example.com) and [mail](mailto:a@example.com) and [local](#top).",
			"Inline code `[ignored](nope.md)`.",
			"```md",
			"[fenced](also-nope.md)",
			"```",
			"[ref]: b.md",
		}, "\n")),
		"docs/b.md": []byte("ok"),
	}
	checked, problems := verifyDocRelativeLinks(files, []string{"docs/a.md"})
	if len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	if checked != 4 {
		t.Fatalf("checked = %d, want 4", checked)
	}

	files["docs/broken.md"] = []byte("[missing](missing.md) [abs](/etc/passwd)")
	_, problems = verifyDocRelativeLinks(files, []string{"docs/broken.md"})
	if len(problems) != 2 {
		t.Fatalf("expected 2 problems, got %v", problems)
	}
}

func TestArchiveMetadataAndBinary(t *testing.T) {
	root := repoRoot(t)
	outDir := filepath.Join(t.TempDir(), "release")
	if _, err := buildRelease(context.Background(), root, "v0.1.0", outDir); err != nil {
		t.Fatalf("buildRelease: %v", err)
	}

	wantEntries := []struct {
		name string
		mode int64
	}{
		{name: "xs", mode: 0o755},
		{name: "install.sh", mode: 0o755},
		{name: "README.md", mode: 0o644},
		{name: "docs/guide.md", mode: 0o644},
		{name: "docs/for-your-ai.md", mode: 0o644},
		{name: "docs/install.md", mode: 0o644},
		{name: "docs/install-archive.md", mode: 0o644},
		{name: "docs/settings.md", mode: 0o644},
		{name: "docs/privacy.md", mode: 0o644},
		{name: "docs/session-format.md", mode: 0o644},
		{name: "docs/xs.gif", mode: 0o644},
		{name: "LICENSE", mode: 0o644},
		{name: "NOTICE", mode: 0o644},
		{name: "THIRD_PARTY_LICENSES", mode: 0o644},
	}
	for _, tgt := range releaseTargets {
		archivePath := filepath.Join(outDir, fmt.Sprintf("xs-v0.1.0-%s-%s.tar.gz", tgt.goos, tgt.goarch))
		checkArchiveMetadata(t, archivePath, wantEntries)
	}

	archiveFiles := readArchiveFiles(t, filepath.Join(outDir, "xs-v0.1.0-linux-amd64.tar.gz"))

	t.Run("darwin_macho_and_signature", func(t *testing.T) {
		darwinFiles := readArchiveFiles(t, filepath.Join(outDir, "xs-v0.1.0-darwin-arm64.tar.gz"))
		binData, ok := darwinFiles["xs"]
		if !ok {
			t.Fatal("darwin archive missing xs binary")
		}
		mf, err := macho.NewFile(bytes.NewReader(binData))
		if err != nil {
			t.Fatalf("parse darwin xs as Mach-O: %v", err)
		}
		defer func() { _ = mf.Close() }()
		if mf.Cpu != macho.CpuArm64 {
			t.Fatalf("darwin xs Cpu = %v, want %v", mf.Cpu, macho.CpuArm64)
		}
		if mf.Type != macho.TypeExec {
			t.Fatalf("darwin xs Type = %v, want %v", mf.Type, macho.TypeExec)
		}
		foundSig := false
		for _, load := range mf.Loads {
			raw := load.Raw()
			if len(raw) >= 4 && macho.LoadCmd(mf.ByteOrder.Uint32(raw[:4])) == 0x1d {
				foundSig = true
				break
			}
		}
		if !foundSig {
			t.Fatal("darwin xs Mach-O binary has no LC_CODE_SIGNATURE (0x1d) load command")
		}
	})

	t.Run("install_script_same_and_clean", func(t *testing.T) {
		wantScript, err := os.ReadFile(filepath.Join(root, "scripts", "release", "install.sh"))
		if err != nil {
			t.Fatalf("read repo install.sh: %v", err)
		}
		lower := strings.ToLower(string(wantScript))
		for _, forbidden := range []string{"quarantine", "xattr"} {
			if strings.Contains(lower, forbidden) {
				t.Fatalf("install.sh contains forbidden word %q", forbidden)
			}
		}
		for _, tgt := range releaseTargets {
			name := fmt.Sprintf("xs-v0.1.0-%s-%s.tar.gz", tgt.goos, tgt.goarch)
			files := readArchiveFiles(t, filepath.Join(outDir, name))
			gotScript, ok := files["install.sh"]
			if !ok {
				t.Fatalf("%s missing install.sh", name)
			}
			if !bytes.Equal(gotScript, wantScript) {
				t.Fatalf("%s install.sh differs from repo scripts/release/install.sh", name)
			}
		}
	})
	for _, page := range releaseDocPages {
		wantBytes, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(page)))
		if err != nil {
			t.Fatalf("read repo %s: %v", page, err)
		}
		gotBytes, ok := archiveFiles[page]
		if !ok {
			t.Fatalf("archive missing %s", page)
		}
		if !bytes.Equal(gotBytes, wantBytes) {
			t.Fatalf("archive %s content differs from repo", page)
		}
	}

	if !bytes.Contains(archiveFiles["README.md"], []byte("](docs/xs.gif)")) {
		t.Fatal("README.md in the archive does not show docs/xs.gif")
	}

	t.Run("doc_relative_links", func(t *testing.T) {
		var pages []string
		for _, page := range releaseDocPages {
			if strings.HasSuffix(page, ".md") {
				pages = append(pages, page)
			}
		}
		checked, problems := verifyDocRelativeLinks(archiveFiles, pages)
		if len(problems) != 0 {
			t.Fatalf("broken relative links in archive docs:\n%s", strings.Join(problems, "\n"))
		}
		if checked == 0 {
			t.Fatal("expected at least one relative link across the doc pages")
		}
	})

	if runtime.GOOS == "linux" && (runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64") {
		extractDir := t.TempDir()
		hostArchive := filepath.Join(outDir, "xs-v0.1.0-linux-"+runtime.GOARCH+".tar.gz")
		extractArchive(t, hostArchive, extractDir)

		stdout, stderr, err := runCmd(t, "", nil, filepath.Join(extractDir, "xs"), "version")
		if err != nil {
			t.Fatalf("xs version failed: %v: stderr=%s", err, stderr)
		}
		if !strings.Contains(stdout, "xs v0.1.0\n") {
			t.Fatalf("xs version output = %q, want xs v0.1.0", stdout)
		}

		stdoutJSON, stderrJSON, err := runCmd(t, "", nil, filepath.Join(extractDir, "xs"), "version", "--json")
		if err != nil {
			t.Fatalf("xs version --json failed: %v: stderr=%s", err, stderrJSON)
		}
		if !strings.Contains(stdoutJSON, `"version": "v0.1.0"`) {
			t.Fatalf("xs version --json output = %q, want version v0.1.0", stdoutJSON)
		}
	}

	t.Run("missing_page_or_licence_stops_build", func(t *testing.T) {
		for _, page := range slices.Concat(releaseDocPages, releaseLicences) {
			t.Run(strings.ReplaceAll(page, "/", "_"), func(t *testing.T) {
				tmpSrc := filepath.Join(t.TempDir(), "missing-doc")
				copyRepo(t, root, tmpSrc)
				if err := os.Remove(filepath.Join(tmpSrc, filepath.FromSlash(page))); err != nil {
					t.Fatalf("remove %s: %v", page, err)
				}
				missOut := filepath.Join(t.TempDir(), "out")
				_, err := buildRelease(context.Background(), tmpSrc, "v0.1.0", missOut)
				if err == nil {
					t.Fatalf("expected buildRelease to fail when %s is missing", page)
				}
				if !strings.Contains(err.Error(), page) {
					t.Fatalf("expected error to name %s, got: %v", page, err)
				}
				if names := listDirNames(t, missOut); len(names) != 0 {
					t.Fatalf("expected no archives written on missing %s, got %v", page, names)
				}
			})
		}

		t.Run("symlink_doc_page", func(t *testing.T) {
			tmpSrc := filepath.Join(t.TempDir(), "symlink-doc")
			copyRepo(t, root, tmpSrc)
			page := releaseDocPages[0]
			pagePath := filepath.Join(tmpSrc, filepath.FromSlash(page))
			if err := os.Remove(pagePath); err != nil {
				t.Fatalf("remove %s: %v", page, err)
			}
			if err := os.Symlink(filepath.Join(tmpSrc, "README.md"), pagePath); err != nil {
				t.Fatalf("symlink %s: %v", page, err)
			}
			symOut := filepath.Join(t.TempDir(), "out")
			_, err := buildRelease(context.Background(), tmpSrc, "v0.1.0", symOut)
			if err == nil {
				t.Fatalf("expected buildRelease to fail when %s is a symlink", page)
			}
			if !strings.Contains(err.Error(), page) {
				t.Fatalf("expected error to name %s, got: %v", page, err)
			}
		})
	})
}

func TestSignatureAndChecksums(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Fatalf("ssh-keygen is required for this test: %v", err)
	}
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Fatalf("sha256sum is required for this test: %v", err)
	}
	if _, err := exec.LookPath("shasum"); err != nil {
		t.Fatalf("shasum is required for this test: %v", err)
	}

	root := repoRoot(t)
	docVerifyCmd := "ssh-keygen -Y verify -f xs-signers -I xs -n xs-release -s SHA256SUMS.sig < SHA256SUMS && grep ' xs-vX.Y.Z-linux-ARCH.tar.gz$' SHA256SUMS | sha256sum -c"
	docMacVerifyCmd := "ssh-keygen -Y verify -f xs-signers -I xs -n xs-release -s SHA256SUMS.sig < SHA256SUMS && grep ' xs-vX.Y.Z-darwin-arm64.tar.gz$' SHA256SUMS | shasum -a 256 -c"
	docBytes, err := os.ReadFile(filepath.Join(root, "docs", "install-archive.md"))
	if err != nil {
		t.Fatalf("read docs/install-archive.md: %v", err)
	}
	if !strings.Contains(string(docBytes), docVerifyCmd) {
		t.Fatalf("docs/install-archive.md does not contain exact verification command:\n%s", docVerifyCmd)
	}
	if !strings.Contains(string(docBytes), "`xs-vX.Y.Z-linux-ARCH.tar.gz: OK`") {
		t.Fatal("docs/install-archive.md does not state that the last line must read `xs-vX.Y.Z-linux-ARCH.tar.gz: OK`")
	}
	if !strings.Contains(string(docBytes), docMacVerifyCmd) {
		t.Fatalf("docs/install-archive.md does not contain exact Mac verification command:\n%s", docMacVerifyCmd)
	}
	if !strings.Contains(string(docBytes), "`xs-vX.Y.Z-darwin-arm64.tar.gz: OK`") {
		t.Fatal("docs/install-archive.md does not state that the Mac last line must read `xs-vX.Y.Z-darwin-arm64.tar.gz: OK`")
	}

	verifyCmdFor := func(archive string) string {
		return strings.ReplaceAll(docVerifyCmd, "xs-vX.Y.Z-linux-ARCH.tar.gz", archive)
	}
	macVerifyCmdFor := func(archive string) string {
		return strings.ReplaceAll(docMacVerifyCmd, "xs-vX.Y.Z-darwin-arm64.tar.gz", archive)
	}
	lastLine := func(s string) string {
		trimmed := strings.TrimSpace(s)
		if idx := strings.LastIndexByte(trimmed, '\n'); idx >= 0 {
			return strings.TrimSpace(trimmed[idx+1:])
		}
		return trimmed
	}

	outDir := filepath.Join(t.TempDir(), "release")
	if _, err := buildRelease(context.Background(), root, "v0.1.0", outDir); err != nil {
		t.Fatalf("buildRelease: %v", err)
	}

	keyDir := t.TempDir()
	keyPath := filepath.Join(keyDir, "throwaway_ed25519")
	if _, stderr, err := runCmd(t, keyDir, nil, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "test-signer", "-f", keyPath); err != nil {
		t.Fatalf("ssh-keygen keygen failed: %v: %s", err, stderr)
	}
	pubKey, err := os.ReadFile(keyPath + ".pub")
	if err != nil {
		t.Fatalf("read pubkey: %v", err)
	}
	signersLine := `xs namespaces="xs-release" ` + strings.TrimSpace(string(pubKey)) + "\n"
	if err := os.WriteFile(filepath.Join(outDir, "xs-signers"), []byte(signersLine), 0o644); err != nil {
		t.Fatalf("write xs-signers: %v", err)
	}
	if _, stderr, err := runCmd(t, outDir, nil, "ssh-keygen", "-Y", "sign", "-n", "xs-release", "-f", keyPath, "SHA256SUMS"); err != nil {
		t.Fatalf("ssh-keygen sign failed: %v: %s", err, stderr)
	}

	// Valid signature and release artifacts must pass.
	for _, artifact := range []string{
		"xs-v0.1.0-linux-amd64.tar.gz",
		"xs-v0.1.0-linux-arm64.tar.gz",
		"xs-v0.1.0-darwin-arm64.tar.gz",
		"xs_amd64.deb",
		"xs_arm64.deb",
	} {
		stdout, stderr, err := runCmd(t, outDir, nil, "sh", "-c", verifyCmdFor(artifact))
		if err != nil {
			t.Fatalf("verify command failed on valid release (%s): %v\nstdout: %s\nstderr: %s", artifact, err, stdout, stderr)
		}
		if got, want := lastLine(stdout), artifact+": OK"; got != want {
			t.Fatalf("last stdout line for %s = %q, want %q", artifact, got, want)
		}
	}
	if stdout, stderr, err := runCmd(t, outDir, nil, "sh", "-c", macVerifyCmdFor("xs-v0.1.0-darwin-arm64.tar.gz")); err != nil {
		t.Fatalf("Mac verify command failed on valid release: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	} else if got, want := lastLine(stdout), "xs-v0.1.0-darwin-arm64.tar.gz: OK"; got != want {
		t.Fatalf("Mac last stdout line = %q, want %q", got, want)
	}

	// Single archive copy must pass when naming that archive.
	singleDir := t.TempDir()
	for _, name := range []string{"xs-v0.1.0-linux-amd64.tar.gz", "SHA256SUMS", "SHA256SUMS.sig", "xs-signers"} {
		data, err := os.ReadFile(filepath.Join(outDir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(singleDir, name), data, 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	if stdout, stderr, err := runCmd(t, singleDir, nil, "sh", "-c", verifyCmdFor("xs-v0.1.0-linux-amd64.tar.gz")); err != nil {
		t.Fatalf("verify command failed on single-archive dir: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	} else if got, want := lastLine(stdout), "xs-v0.1.0-linux-amd64.tar.gz: OK"; got != want {
		t.Fatalf("last stdout line on single-archive dir = %q, want %q", got, want)
	}

	// Mixed dir with valid v0.1.0 release and a tampered archive named v0.2.0.
	mixedDir := t.TempDir()
	for _, name := range []string{"xs-v0.1.0-linux-amd64.tar.gz", "SHA256SUMS", "SHA256SUMS.sig", "xs-signers"} {
		data, err := os.ReadFile(filepath.Join(outDir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(mixedDir, name), data, 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	archivePath := filepath.Join(outDir, "xs-v0.1.0-linux-amd64.tar.gz")
	origArchive, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatalf("read archive: %v", err)
	}
	tamperedArchive := slices.Clone(origArchive)
	tamperedArchive[len(tamperedArchive)/2] ^= 0x01
	if err := os.WriteFile(filepath.Join(mixedDir, "xs-v0.2.0-linux-amd64.tar.gz"), tamperedArchive, 0o644); err != nil {
		t.Fatalf("write tampered v0.2.0 archive: %v", err)
	}
	if _, _, err := runCmd(t, mixedDir, nil, "sh", "-c", verifyCmdFor("xs-v0.2.0-linux-amd64.tar.gz")); err == nil {
		t.Fatal("expected verify command for v0.2.0 to fail when SHA256SUMS only covers v0.1.0")
	}
	if stdout, stderr, err := runCmd(t, mixedDir, nil, "sh", "-c", verifyCmdFor("xs-v0.1.0-linux-amd64.tar.gz")); err != nil {
		t.Fatalf("verify command for v0.1.0 failed in mixed dir: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	} else if got, want := lastLine(stdout), "xs-v0.1.0-linux-amd64.tar.gz: OK"; got != want {
		t.Fatalf("last stdout line for v0.1.0 in mixed dir = %q, want %q", got, want)
	}

	// Changing one byte of the archive must fail.
	if err := os.WriteFile(archivePath, tamperedArchive, 0o644); err != nil {
		t.Fatalf("write tampered archive: %v", err)
	}
	if _, _, err := runCmd(t, outDir, nil, "sh", "-c", verifyCmdFor("xs-v0.1.0-linux-amd64.tar.gz")); err == nil {
		t.Fatal("expected verify command to fail when one byte of archive is changed")
	}

	// Restore archive, then change one byte of SHA256SUMS.
	if err := os.WriteFile(archivePath, origArchive, 0o644); err != nil {
		t.Fatalf("restore archive: %v", err)
	}
	sumsPath := filepath.Join(outDir, "SHA256SUMS")
	origSums, err := os.ReadFile(sumsPath)
	if err != nil {
		t.Fatalf("read SHA256SUMS: %v", err)
	}
	tamperedSums := slices.Clone(origSums)
	if tamperedSums[0] == 'a' {
		tamperedSums[0] = 'b'
	} else {
		tamperedSums[0] = 'a'
	}
	if err := os.WriteFile(sumsPath, tamperedSums, 0o644); err != nil {
		t.Fatalf("write tampered SHA256SUMS: %v", err)
	}
	if _, _, err := runCmd(t, outDir, nil, "sh", "-c", verifyCmdFor("xs-v0.1.0-linux-amd64.tar.gz")); err == nil {
		t.Fatal("expected verify command to fail when one byte of SHA256SUMS is changed")
	}
	if _, _, err := runCmd(t, outDir, nil, "sh", "-c", macVerifyCmdFor("xs-v0.1.0-darwin-arm64.tar.gz")); err == nil {
		t.Fatal("expected Mac verify command to fail when one byte of SHA256SUMS is changed")
	}

	// Restore SHA256SUMS, then change one byte of the Mac archive.
	if err := os.WriteFile(sumsPath, origSums, 0o644); err != nil {
		t.Fatalf("restore SHA256SUMS: %v", err)
	}
	macArchivePath := filepath.Join(outDir, "xs-v0.1.0-darwin-arm64.tar.gz")
	origMacArchive, err := os.ReadFile(macArchivePath)
	if err != nil {
		t.Fatalf("read Mac archive: %v", err)
	}
	tamperedMacArchive := slices.Clone(origMacArchive)
	tamperedMacArchive[len(tamperedMacArchive)/2] ^= 0x01
	if err := os.WriteFile(macArchivePath, tamperedMacArchive, 0o644); err != nil {
		t.Fatalf("write tampered Mac archive: %v", err)
	}
	if _, _, err := runCmd(t, outDir, nil, "sh", "-c", macVerifyCmdFor("xs-v0.1.0-darwin-arm64.tar.gz")); err == nil {
		t.Fatal("expected Mac verify command to fail when one byte of Mac archive is changed")
	}
	if err := os.WriteFile(macArchivePath, origMacArchive, 0o644); err != nil {
		t.Fatalf("restore Mac archive: %v", err)
	}
}

func TestInstallAndSwitchVersion(t *testing.T) {
	if runtime.GOOS != "linux" || (runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64") {
		t.Fatalf("unsupported host platform %s/%s for executing linux release binary", runtime.GOOS, runtime.GOARCH)
	}

	root := repoRoot(t)
	src1 := filepath.Join(t.TempDir(), "src-v0.1.0")
	src2 := filepath.Join(t.TempDir(), "src-v0.2.0")
	copyRepo(t, root, src1)
	copyRepo(t, root, src2)
	for _, tc := range []struct {
		dir    string
		marker string
	}{
		{dir: src1, marker: "\n<!-- v0.1.0 -->\n"},
		{dir: src2, marker: "\n<!-- v0.2.0 -->\n"},
	} {
		for _, page := range releaseDocPages {
			p := filepath.Join(tc.dir, filepath.FromSlash(page))
			data, err := os.ReadFile(p)
			if err != nil {
				t.Fatalf("read %s: %v", p, err)
			}
			if err := os.WriteFile(p, append(data, tc.marker...), 0o644); err != nil {
				t.Fatalf("write %s: %v", p, err)
			}
		}
	}

	rel1 := filepath.Join(t.TempDir(), "rel-1")
	rel2 := filepath.Join(t.TempDir(), "rel-2")
	if _, err := buildRelease(context.Background(), src1, "v0.1.0", rel1); err != nil {
		t.Fatalf("buildRelease v0.1.0: %v", err)
	}
	if _, err := buildRelease(context.Background(), src2, "v0.2.0", rel2); err != nil {
		t.Fatalf("buildRelease v0.2.0: %v", err)
	}

	ext1 := t.TempDir()
	ext2 := t.TempDir()
	extractArchive(t, filepath.Join(rel1, "xs-v0.1.0-linux-"+runtime.GOARCH+".tar.gz"), ext1)
	extractArchive(t, filepath.Join(rel2, "xs-v0.2.0-linux-"+runtime.GOARCH+".tar.gz"), ext2)

	home := t.TempDir()
	idDir := makeFakeID(t, "1000")
	env := buildReleaseEnv(home, idDir)

	// Create made-up settings, data, and shell startup files that must stay untouched.
	untouched := map[string]string{
		filepath.Join(home, ".config", "xs", "settings.json"): `{"pack_after_days": 5}` + "\n",
		filepath.Join(home, ".local", "share", "xs", "note"):  "keep me\n",
		filepath.Join(home, ".bashrc"):                        "# shell config\n",
		filepath.Join(home, ".profile"):                       "# profile config\n",
	}
	for path, content := range untouched {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", path, err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	binXS := filepath.Join(home, ".local", "bin", "xs")
	currentLink := filepath.Join(home, ".local", "lib", "xs", "current")
	docsLink := filepath.Join(home, ".local", "lib", "xs", "docs")
	assertVersion := func(want string) {
		t.Helper()
		stdout, stderr, err := runCmd(t, "", env, binXS, "version")
		if err != nil {
			t.Fatalf("xs version failed: %v: %s", err, stderr)
		}
		if !strings.Contains(stdout, "xs "+want+"\n") {
			t.Fatalf("xs version = %q, want xs %s", stdout, want)
		}
		target, err := os.Readlink(currentLink)
		if err != nil {
			t.Fatalf("readlink current: %v", err)
		}
		if target != want {
			t.Fatalf("current symlink = %q, want %q", target, want)
		}
	}

	assertDocs := func(ver, srcDir string) {
		t.Helper()
		verDocsDir := filepath.Join(home, ".local", "lib", "xs", ver, "docs")
		dfi, err := os.Lstat(verDocsDir)
		if err != nil {
			t.Fatalf("lstat %s: %v", verDocsDir, err)
		}
		if !dfi.IsDir() || dfi.Mode()&os.ModeSymlink != 0 {
			t.Fatalf("%s mode = %v, want regular directory", verDocsDir, dfi.Mode())
		}
		if dfi.Mode().Perm() != 0o755 {
			t.Fatalf("%s perm = %o, want 755", verDocsDir, dfi.Mode().Perm())
		}
		target, err := os.Readlink(docsLink)
		if err != nil {
			t.Fatalf("readlink docs: %v", err)
		}
		if target != "current/docs" {
			t.Fatalf("docs symlink = %q, want %q", target, "current/docs")
		}
		for _, page := range releaseDocPages {
			base := path.Base(page)
			wantBytes, err := os.ReadFile(filepath.Join(srcDir, filepath.FromSlash(page)))
			if err != nil {
				t.Fatalf("read source %s: %v", page, err)
			}
			installedFile := filepath.Join(verDocsDir, base)
			fi, err := os.Lstat(installedFile)
			if err != nil {
				t.Fatalf("lstat installed %s: %v", installedFile, err)
			}
			if !fi.Mode().IsRegular() {
				t.Fatalf("installed %s mode = %v, want regular file", installedFile, fi.Mode())
			}
			if fi.Mode().Perm() != 0o644 {
				t.Fatalf("installed %s perm = %o, want 644", installedFile, fi.Mode().Perm())
			}
			gotBytes, err := os.ReadFile(filepath.Join(docsLink, base))
			if err != nil {
				t.Fatalf("read %s through docs link: %v", base, err)
			}
			if !bytes.Equal(gotBytes, wantBytes) {
				t.Fatalf("page %s read through docs link differs from %s", base, ver)
			}
		}
	}

	assertLicenseFiles := func(ver string) {
		t.Helper()
		verDir := filepath.Join(home, ".local", "lib", "xs", ver)
		for _, name := range releaseLicences {
			wantBytes, err := os.ReadFile(filepath.Join(root, name))
			if err != nil {
				t.Fatalf("read repo %s: %v", name, err)
			}
			dst := filepath.Join(verDir, name)
			fi, err := os.Lstat(dst)
			if err != nil {
				t.Fatalf("lstat installed %s: %v", dst, err)
			}
			if !fi.Mode().IsRegular() {
				t.Fatalf("installed %s mode = %v, want regular file", dst, fi.Mode())
			}
			if fi.Mode().Perm() != 0o644 {
				t.Fatalf("installed %s perm = %o, want 644", dst, fi.Mode().Perm())
			}
			gotBytes, err := os.ReadFile(dst)
			if err != nil {
				t.Fatalf("read installed %s: %v", dst, err)
			}
			if !bytes.Equal(gotBytes, wantBytes) {
				t.Fatalf("installed %s content differs from repo %s", dst, name)
			}
		}
	}

	// Install v0.1.0.
	stdout, stderr, err := runCmd(t, "", env, "sh", filepath.Join(ext1, "install.sh"))
	if err != nil {
		t.Fatalf("install v0.1.0 failed: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	if !strings.Contains(stdout, "not in PATH") {
		t.Fatalf("expected PATH notice in stdout, got: %q", stdout)
	}
	for _, want := range []string{"Two steps are left", "xs leave-out FOLDER", "tell your AI about xs", "xs setup", "If you are an AI"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("first install does not say %q, got: %q", want, stdout)
		}
	}
	assertVersion("v0.1.0")
	assertLicenseFiles("v0.1.0")
	assertDocs("v0.1.0", src1)

	// Re-install v0.1.0 into the existing version directory, updating a doc page
	// and adding a symlink that must not be copied.
	updatedGuide, err := os.ReadFile(filepath.Join(ext1, "docs", "guide.md"))
	if err != nil {
		t.Fatalf("read ext1 guide.md: %v", err)
	}
	updatedGuide = append(updatedGuide, "<!-- reinstalled -->\n"...)
	if err := os.WriteFile(filepath.Join(ext1, "docs", "guide.md"), updatedGuide, 0o644); err != nil {
		t.Fatalf("write updated ext1 guide.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(src1, "docs", "guide.md"), updatedGuide, 0o644); err != nil {
		t.Fatalf("sync src1 guide.md: %v", err)
	}
	if err := os.Symlink("../README.md", filepath.Join(ext1, "docs", "linked.md")); err != nil {
		t.Fatalf("create symlink in ext1/docs: %v", err)
	}
	stdout, stderr, err = runCmd(t, "", env, "sh", filepath.Join(ext1, "install.sh"))
	if err != nil {
		t.Fatalf("re-install v0.1.0 failed: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	assertVersion("v0.1.0")
	assertLicenseFiles("v0.1.0")
	assertDocs("v0.1.0", src1)
	if _, err := os.Lstat(filepath.Join(home, ".local", "lib", "xs", "v0.1.0", "docs", "linked.md")); !os.IsNotExist(err) {
		t.Fatalf("expected symlink in docs not to be copied on reinstall, lstat err = %v", err)
	}

	// Install v0.2.0 (with a symlink in docs that must not be copied).
	if err := os.Symlink("../README.md", filepath.Join(ext2, "docs", "linked.md")); err != nil {
		t.Fatalf("create symlink in ext2/docs: %v", err)
	}
	stdout, stderr, err = runCmd(t, "", env, "sh", filepath.Join(ext2, "install.sh"))
	if err != nil {
		t.Fatalf("install v0.2.0 failed: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	if strings.Contains(stdout, "steps are left") {
		t.Fatalf("an update repeats the first steps, got: %q", stdout)
	}
	assertVersion("v0.2.0")
	assertLicenseFiles("v0.2.0")
	assertDocs("v0.2.0", src2)
	if _, err := os.Lstat(filepath.Join(home, ".local", "lib", "xs", "v0.2.0", "docs", "linked.md")); !os.IsNotExist(err) {
		t.Fatalf("expected symlink in docs not to be copied on fresh install, lstat err = %v", err)
	}

	// Switch back to v0.1.0 with --use.
	installedScript := filepath.Join(currentLink, "install.sh")
	stdout, stderr, err = runCmd(t, "", env, "sh", installedScript, "--use", "v0.1.0")
	if err != nil {
		t.Fatalf("--use v0.1.0 failed: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	assertVersion("v0.1.0")
	assertDocs("v0.1.0", src1)

	// Switch forward to v0.2.0 with --use.
	stdout, stderr, err = runCmd(t, "", env, "sh", installedScript, "--use", "v0.2.0")
	if err != nil {
		t.Fatalf("--use v0.2.0 failed: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	assertVersion("v0.2.0")
	assertDocs("v0.2.0", src2)

	// Switch to a version without docs: link must be removed, and restored on going forward.
	if err := os.RemoveAll(filepath.Join(home, ".local", "lib", "xs", "v0.1.0", "docs")); err != nil {
		t.Fatalf("remove v0.1.0 docs: %v", err)
	}
	stdout, stderr, err = runCmd(t, "", env, "sh", installedScript, "--use", "v0.1.0")
	if err != nil {
		t.Fatalf("--use v0.1.0 (without docs) failed: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	assertVersion("v0.1.0")
	if _, err := os.Lstat(docsLink); !os.IsNotExist(err) {
		t.Fatalf("expected docs link to be removed when target version has no docs, lstat err = %v", err)
	}
	stdout, stderr, err = runCmd(t, "", env, "sh", installedScript, "--use", "v0.2.0")
	if err != nil {
		t.Fatalf("--use v0.2.0 (restoring docs link) failed: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	assertVersion("v0.2.0")
	assertDocs("v0.2.0", src2)

	// Restore v0.1.0 docs dir for trailing-slash check below.
	if err := os.MkdirAll(filepath.Join(home, ".local", "lib", "xs", "v0.1.0", "docs"), 0o755); err != nil {
		t.Fatalf("mkdir v0.1.0 docs: %v", err)
	}
	for _, page := range releaseDocPages {
		base := path.Base(page)
		data, err := os.ReadFile(filepath.Join(src1, filepath.FromSlash(page)))
		if err != nil {
			t.Fatalf("read src1 %s: %v", page, err)
		}
		if err := os.WriteFile(filepath.Join(home, ".local", "lib", "xs", "v0.1.0", "docs", base), data, 0o644); err != nil {
			t.Fatalf("restore v0.1.0 %s: %v", base, err)
		}
	}

	// Verify ~/.local/bin/xs uses the relative symlink target.
	binTarget, err := os.Readlink(binXS)
	if err != nil {
		t.Fatalf("readlink %s: %v", binXS, err)
	}
	wantBinTarget := "../lib/xs/current/xs"
	if binTarget != wantBinTarget {
		t.Fatalf("bin symlink = %q, want %q", binTarget, wantBinTarget)
	}

	// Switch back with a trailing slash on HOME.
	envTrailing := buildReleaseEnv(home+"/", idDir)
	stdout, stderr, err = runCmd(t, "", envTrailing, "sh", installedScript, "--use", "v0.1.0")
	if err != nil {
		t.Fatalf("--use v0.1.0 with trailing slash HOME failed: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	assertVersion("v0.1.0")
	binTarget, err = os.Readlink(binXS)
	if err != nil {
		t.Fatalf("readlink %s after trailing-slash HOME: %v", binXS, err)
	}
	if binTarget != wantBinTarget {
		t.Fatalf("bin symlink after trailing-slash HOME = %q, want %q", binTarget, wantBinTarget)
	}

	// Verify settings, data, and shell files were untouched.
	for path, wantContent := range untouched {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if string(got) != wantContent {
			t.Fatalf("%s modified: got %q, want %q", path, string(got), wantContent)
		}
	}
}

func TestInstallRefusals(t *testing.T) {
	if runtime.GOOS != "linux" || (runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64") {
		t.Fatalf("unsupported host platform %s/%s for executing linux release binary", runtime.GOOS, runtime.GOARCH)
	}

	root := repoRoot(t)
	rel := filepath.Join(t.TempDir(), "rel")
	rel2 := filepath.Join(t.TempDir(), "rel2")
	if _, err := buildRelease(context.Background(), root, "v0.1.0", rel); err != nil {
		t.Fatalf("buildRelease v0.1.0: %v", err)
	}
	if _, err := buildRelease(context.Background(), root, "v0.2.0", rel2); err != nil {
		t.Fatalf("buildRelease v0.2.0: %v", err)
	}
	ext := t.TempDir()
	ext2 := t.TempDir()
	extractArchive(t, filepath.Join(rel, "xs-v0.1.0-linux-"+runtime.GOARCH+".tar.gz"), ext)
	extractArchive(t, filepath.Join(rel2, "xs-v0.2.0-linux-"+runtime.GOARCH+".tar.gz"), ext2)
	installScript := filepath.Join(ext, "install.sh")
	installScript2 := filepath.Join(ext2, "install.sh")

	setupInstalledWithForeignDocs := func(t *testing.T, place func(docsLink, home string)) (string, string, string) {
		t.Helper()
		home := t.TempDir()
		env := buildReleaseEnv(home, makeFakeID(t, "1000"))
		if _, stderr, err := runCmd(t, "", env, "sh", installScript); err != nil {
			t.Fatalf("initial install failed: %v: %s", err, stderr)
		}
		docsLink := filepath.Join(home, ".local", "lib", "xs", "docs")
		if err := os.Remove(docsLink); err != nil {
			t.Fatalf("remove docs symlink: %v", err)
		}
		place(docsLink, home)
		return home, docsLink, filepath.Join(home, ".local", "lib", "xs", "current")
	}

	assertUnchangedAfterRefusal := func(t *testing.T, home string) {
		t.Helper()
		env := buildReleaseEnv(home, makeFakeID(t, "1000"))
		currentLink := filepath.Join(home, ".local", "lib", "xs", "current")
		binXS := filepath.Join(home, ".local", "bin", "xs")

		target, err := os.Readlink(currentLink)
		if err != nil {
			t.Fatalf("readlink current: %v", err)
		}
		if target != "v0.1.0" {
			t.Fatalf("current changed to %q, want v0.1.0", target)
		}
		binTarget, err := os.Readlink(binXS)
		if err != nil {
			t.Fatalf("readlink bin: %v", err)
		}
		if binTarget != "../lib/xs/current/xs" {
			t.Fatalf("bin symlink changed to %q, want ../lib/xs/current/xs", binTarget)
		}
		stdout, stderr, err := runCmd(t, "", env, binXS, "version")
		if err != nil {
			t.Fatalf("xs version failed: %v: %s", err, stderr)
		}
		if !strings.Contains(stdout, "xs v0.1.0\n") {
			t.Fatalf("xs version = %q, want xs v0.1.0", stdout)
		}
		if _, err := os.Lstat(filepath.Join(home, ".local", "lib", "xs", "v0.2.0")); !os.IsNotExist(err) {
			t.Fatalf("expected v0.2.0 not to be installed, lstat err = %v", err)
		}
	}

	t.Run("docs_regular_file", func(t *testing.T) {
		home, docsLink, currentLink := setupInstalledWithForeignDocs(t, func(docsLink, _ string) {
			if err := os.WriteFile(docsLink, []byte("user notes\n"), 0o644); err != nil {
				t.Fatalf("write foreign docs file: %v", err)
			}
		})
		env := buildReleaseEnv(home, makeFakeID(t, "1000"))

		for _, args := range [][]string{
			{installScript2},
			{filepath.Join(currentLink, "install.sh"), "--use", "v0.1.0"},
		} {
			_, stderr, err := runCmd(t, "", env, "sh", args...)
			if err == nil {
				t.Fatalf("expected %v to refuse regular file at docs", args)
			}
			if !strings.Contains(stderr, "refusing to replace") {
				t.Fatalf("expected refusal message for %v, got: %q", args, stderr)
			}
			fi, err := os.Lstat(docsLink)
			if err != nil || !fi.Mode().IsRegular() {
				t.Fatalf("docs file altered: fi=%v err=%v", fi, err)
			}
			got, err := os.ReadFile(docsLink)
			if err != nil || string(got) != "user notes\n" {
				t.Fatalf("docs file content = %q err=%v, want %q", string(got), err, "user notes\n")
			}
			assertUnchangedAfterRefusal(t, home)
		}
	})

	t.Run("docs_directory", func(t *testing.T) {
		home, docsLink, currentLink := setupInstalledWithForeignDocs(t, func(docsLink, _ string) {
			if err := os.Mkdir(docsLink, 0o755); err != nil {
				t.Fatalf("mkdir foreign docs dir: %v", err)
			}
			if err := os.WriteFile(filepath.Join(docsLink, "keep.txt"), []byte("keep\n"), 0o644); err != nil {
				t.Fatalf("write keep.txt: %v", err)
			}
		})
		env := buildReleaseEnv(home, makeFakeID(t, "1000"))

		for _, args := range [][]string{
			{installScript2},
			{filepath.Join(currentLink, "install.sh"), "--use", "v0.1.0"},
		} {
			_, stderr, err := runCmd(t, "", env, "sh", args...)
			if err == nil {
				t.Fatalf("expected %v to refuse directory at docs", args)
			}
			if !strings.Contains(stderr, "refusing to replace") {
				t.Fatalf("expected refusal message for %v, got: %q", args, stderr)
			}
			fi, err := os.Lstat(docsLink)
			if err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
				t.Fatalf("docs directory altered: fi=%v err=%v", fi, err)
			}
			got, err := os.ReadFile(filepath.Join(docsLink, "keep.txt"))
			if err != nil || string(got) != "keep\n" {
				t.Fatalf("keep.txt = %q err=%v, want %q", string(got), err, "keep\n")
			}
			assertUnchangedAfterRefusal(t, home)
		}
	})

	t.Run("docs_foreign_symlink", func(t *testing.T) {
		var foreignTarget string
		home, docsLink, currentLink := setupInstalledWithForeignDocs(t, func(docsLink, home string) {
			foreignTarget = filepath.Join(home, "elsewhere")
			if err := os.Symlink(foreignTarget, docsLink); err != nil {
				t.Fatalf("symlink foreign docs: %v", err)
			}
		})
		env := buildReleaseEnv(home, makeFakeID(t, "1000"))

		for _, args := range [][]string{
			{installScript2},
			{filepath.Join(currentLink, "install.sh"), "--use", "v0.1.0"},
		} {
			_, stderr, err := runCmd(t, "", env, "sh", args...)
			if err == nil {
				t.Fatalf("expected %v to refuse foreign symlink at docs", args)
			}
			if !strings.Contains(stderr, "refusing to replace") {
				t.Fatalf("expected refusal message for %v, got: %q", args, stderr)
			}
			gotTarget, err := os.Readlink(docsLink)
			if err != nil || gotTarget != foreignTarget {
				t.Fatalf("docs symlink target = %q err=%v, want %q", gotTarget, err, foreignTarget)
			}
			assertUnchangedAfterRefusal(t, home)
		}
	})

	t.Run("src_docs_symlink_ignored", func(t *testing.T) {
		extSym := t.TempDir()
		extractArchive(t, filepath.Join(rel, "xs-v0.1.0-linux-"+runtime.GOARCH+".tar.gz"), extSym)
		if err := os.RemoveAll(filepath.Join(extSym, "docs")); err != nil {
			t.Fatalf("remove extracted docs: %v", err)
		}
		elsewhere := t.TempDir()
		if err := os.WriteFile(filepath.Join(elsewhere, "guide.md"), []byte("should not copy\n"), 0o644); err != nil {
			t.Fatalf("write elsewhere guide.md: %v", err)
		}
		if err := os.Symlink(elsewhere, filepath.Join(extSym, "docs")); err != nil {
			t.Fatalf("symlink extSym/docs: %v", err)
		}

		home := t.TempDir()
		env := buildReleaseEnv(home, makeFakeID(t, "1000"))
		if _, stderr, err := runCmd(t, "", env, "sh", filepath.Join(extSym, "install.sh")); err != nil {
			t.Fatalf("install with symlinked src docs failed: %v: %s", err, stderr)
		}
		if _, err := os.Lstat(filepath.Join(home, ".local", "lib", "xs", "v0.1.0", "docs")); !os.IsNotExist(err) {
			t.Fatalf("expected symlinked src docs not to be copied, lstat err = %v", err)
		}
		if _, err := os.Lstat(filepath.Join(home, ".local", "lib", "xs", "docs")); !os.IsNotExist(err) {
			t.Fatalf("expected docs link not to be created when no docs copied, lstat err = %v", err)
		}
	})

	t.Run("foreign_regular_file", func(t *testing.T) {
		home := t.TempDir()
		env := buildReleaseEnv(home, makeFakeID(t, "1000"))
		binXS := filepath.Join(home, ".local", "bin", "xs")
		if err := os.MkdirAll(filepath.Dir(binXS), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(binXS, []byte("foreign binary"), 0o755); err != nil {
			t.Fatalf("write foreign xs: %v", err)
		}

		_, stderr, err := runCmd(t, "", env, "sh", installScript)
		if err == nil {
			t.Fatal("expected install.sh to refuse foreign regular file")
		}
		if !strings.Contains(stderr, "refusing to replace") {
			t.Fatalf("expected clear refusal message, got: %q", stderr)
		}
		got, err := os.ReadFile(binXS)
		if err != nil {
			t.Fatalf("read foreign xs: %v", err)
		}
		if string(got) != "foreign binary" {
			t.Fatalf("foreign xs modified: %q", string(got))
		}
		if _, err := os.Stat(filepath.Join(home, ".local", "lib", "xs")); !os.IsNotExist(err) {
			t.Fatalf("expected ~/.local/lib/xs not to be created, stat err = %v", err)
		}
	})

	t.Run("foreign_symlink", func(t *testing.T) {
		home := t.TempDir()
		env := buildReleaseEnv(home, makeFakeID(t, "1000"))
		binXS := filepath.Join(home, ".local", "bin", "xs")
		if err := os.MkdirAll(filepath.Dir(binXS), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		foreignTarget := filepath.Join(home, "other-tool")
		if err := os.Symlink(foreignTarget, binXS); err != nil {
			t.Fatalf("symlink: %v", err)
		}

		_, stderr, err := runCmd(t, "", env, "sh", installScript)
		if err == nil {
			t.Fatal("expected install.sh to refuse foreign symlink")
		}
		if !strings.Contains(stderr, "refusing to replace") {
			t.Fatalf("expected clear refusal message, got: %q", stderr)
		}
		gotTarget, err := os.Readlink(binXS)
		if err != nil {
			t.Fatalf("readlink: %v", err)
		}
		if gotTarget != foreignTarget {
			t.Fatalf("symlink target changed to %q, want %q", gotTarget, foreignTarget)
		}
		if _, err := os.Stat(filepath.Join(home, ".local", "lib", "xs")); !os.IsNotExist(err) {
			t.Fatalf("expected ~/.local/lib/xs not to be created, stat err = %v", err)
		}
	})

	t.Run("use_unknown_and_invalid_version", func(t *testing.T) {
		home := t.TempDir()
		env := buildReleaseEnv(home, makeFakeID(t, "1000"))
		if _, stderr, err := runCmd(t, "", env, "sh", installScript); err != nil {
			t.Fatalf("initial install failed: %v: %s", err, stderr)
		}

		currentLink := filepath.Join(home, ".local", "lib", "xs", "current")
		for _, ver := range []string{"v9.9.9", "../v0.1.0"} {
			_, stderr, err := runCmd(t, "", env, "sh", filepath.Join(currentLink, "install.sh"), "--use", ver)
			if err == nil {
				t.Fatalf("expected --use %q to fail", ver)
			}
			if strings.TrimSpace(stderr) == "" {
				t.Fatalf("expected clear stderr message for --use %q", ver)
			}
		}

		target, err := os.Readlink(currentLink)
		if err != nil {
			t.Fatalf("readlink current: %v", err)
		}
		if target != "v0.1.0" {
			t.Fatalf("current changed to %q, want v0.1.0", target)
		}
		stdout, stderr, err := runCmd(t, "", env, filepath.Join(home, ".local", "bin", "xs"), "version")
		if err != nil {
			t.Fatalf("xs version failed: %v: %s", err, stderr)
		}
		if !strings.Contains(stdout, "xs v0.1.0\n") {
			t.Fatalf("xs version = %q, want xs v0.1.0", stdout)
		}
	})

	t.Run("refuses_root", func(t *testing.T) {
		home := t.TempDir()
		env := buildReleaseEnv(home, makeFakeID(t, "0"))

		_, stderr, err := runCmd(t, "", env, "sh", installScript)
		if err == nil {
			t.Fatal("expected install.sh to refuse running as root")
		}
		if !strings.Contains(stderr, "root") {
			t.Fatalf("expected root refusal message, got: %q", stderr)
		}
		if _, err := os.Stat(filepath.Join(home, ".local")); !os.IsNotExist(err) {
			t.Fatalf("expected nothing installed when id -u is 0, stat err = %v", err)
		}

		_, stderr, err = runCmd(t, "", env, "sh", installScript, "--use", "v0.1.0")
		if err == nil {
			t.Fatal("expected install.sh --use to refuse running as root")
		}
		if !strings.Contains(stderr, "root") {
			t.Fatalf("expected root refusal message for --use, got: %q", stderr)
		}
	})
}

type darwinStandInOpts struct {
	arch       string
	hasSysctl  bool
	sysctlOut  string
	sysctlExit int
	mvMode     string // "h_works", "h_refused", "h_noop"
	unameLog   string
}

func makeDarwinStandIns(t *testing.T, opts darwinStandInOpts) string {
	t.Helper()
	realMV, err := exec.LookPath("mv")
	if err != nil {
		t.Fatalf("locate real mv: %v", err)
	}
	dir := t.TempDir()

	idScript := "#!/bin/sh\nif [ \"${1:-}\" = \"-u\" ]; then\n  printf '1000\\n'\n  exit 0\nfi\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "id"), []byte(idScript), 0o755); err != nil {
		t.Fatalf("write fake id: %v", err)
	}

	arch := opts.arch
	if arch == "" {
		arch = "arm64"
	}
	logLine := ""
	if opts.unameLog != "" {
		logLine = fmt.Sprintf("printf '%%s\\n' \"$1\" >> '%s'\n", strings.ReplaceAll(opts.unameLog, "'", "'\\''"))
	}
	unameScript := fmt.Sprintf(`#!/bin/sh
if [ "$#" -ne 1 ]; then
	exit 1
fi
%scase "$1" in
	-s) printf 'Darwin\n' ;;
	-m) printf '%%s\n' '%s' ;;
	*) exit 1 ;;
esac
`, logLine, strings.ReplaceAll(arch, "'", "'\\''"))
	if err := os.WriteFile(filepath.Join(dir, "uname"), []byte(unameScript), 0o755); err != nil {
		t.Fatalf("write fake uname: %v", err)
	}

	if opts.hasSysctl {
		printLine := ""
		if opts.sysctlOut != "" {
			printLine = fmt.Sprintf("printf '%%s\\n' '%s'\n", strings.ReplaceAll(opts.sysctlOut, "'", "'\\''"))
		}
		sysctlScript := fmt.Sprintf(`#!/bin/sh
if [ "$#" -eq 2 ] && [ "$1" = "-n" ] && [ "$2" = "hw.optional.arm64" ]; then
	%sexit %d
fi
exit 1
`, printLine, opts.sysctlExit)
		if err := os.WriteFile(filepath.Join(dir, "sysctl"), []byte(sysctlScript), 0o755); err != nil {
			t.Fatalf("write fake sysctl: %v", err)
		}
	}

	mvMode := opts.mvMode
	if mvMode == "" {
		mvMode = "h_works"
	}
	mvScript := fmt.Sprintf(`#!/bin/sh
real_mv='%s'
mode='%s'
has_h=0
n=$#
i=0
parsing=1
while [ "$i" -lt "$n" ]; do
	arg=$1
	shift
	i=$((i + 1))
	if [ "$parsing" -eq 1 ]; then
		case "$arg" in
			--)
				parsing=0
				set -- "$@" --
				continue
				;;
			-)
				parsing=0
				set -- "$@" -
				continue
				;;
			-*)
				rest=${arg#-}
				kept="-"
				while [ -n "$rest" ]; do
					ch=${rest%%"${rest#?}"}
					rest=${rest#?}
					case "$ch" in
						T)
							printf 'mv: illegal option -- T\n' >&2
							exit 64
							;;
						h)
							has_h=1
							;;
						*)
							kept="$kept$ch"
							;;
					esac
				done
				if [ "$kept" != "-" ]; then
					set -- "$@" "$kept"
				fi
				continue
				;;
			*)
				parsing=0
				;;
		esac
	fi
	set -- "$@" "$arg"
done
if [ "$has_h" -eq 1 ]; then
	case "$mode" in
		h_works) exec "$real_mv" -T "$@" ;;
		h_refused)
			printf 'mv: illegal option -- h\n' >&2
			exit 64
			;;
		h_noop) exit 0 ;;
		*)
			printf 'fake mv: unknown mode %%s\n' "$mode" >&2
			exit 2
			;;
	esac
fi
exec "$real_mv" "$@"
`, strings.ReplaceAll(realMV, "'", "'\\''"), strings.ReplaceAll(mvMode, "'", "'\\''"))
	if err := os.WriteFile(filepath.Join(dir, "mv"), []byte(mvScript), 0o755); err != nil {
		t.Fatalf("write fake mv: %v", err)
	}
	return dir
}

func assertNoTempArtifacts(t *testing.T, root string) {
	t.Helper()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == root {
			return nil
		}
		base := d.Name()
		if strings.HasPrefix(base, ".") || strings.Contains(base, ".tmp-") || strings.Contains(base, "-tmp-") {
			t.Errorf("leftover temporary artifact: %s", p)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
}

func countUnameFlag(t *testing.T, logPath, flag string) int {
	t.Helper()
	data, err := os.ReadFile(logPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0
		}
		t.Fatalf("read uname log %s: %v", logPath, err)
	}
	count := 0
	for _, line := range strings.Split(string(data), "\n") {
		if line == flag {
			count++
		}
	}
	return count
}

func buildExtractedPair(t *testing.T) (string, string) {
	t.Helper()
	if runtime.GOOS != "linux" || (runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64") {
		t.Fatalf("unsupported host platform %s/%s for executing linux release binary", runtime.GOOS, runtime.GOARCH)
	}
	root := repoRoot(t)
	rel1 := filepath.Join(t.TempDir(), "rel1")
	rel2 := filepath.Join(t.TempDir(), "rel2")
	if _, err := buildRelease(context.Background(), root, "v0.1.0", rel1); err != nil {
		t.Fatalf("buildRelease v0.1.0: %v", err)
	}
	if _, err := buildRelease(context.Background(), root, "v0.2.0", rel2); err != nil {
		t.Fatalf("buildRelease v0.2.0: %v", err)
	}
	ext1 := t.TempDir()
	ext2 := t.TempDir()
	extractArchive(t, filepath.Join(rel1, "xs-v0.1.0-linux-"+runtime.GOARCH+".tar.gz"), ext1)
	extractArchive(t, filepath.Join(rel2, "xs-v0.2.0-linux-"+runtime.GOARCH+".tar.gz"), ext2)
	return ext1, ext2
}

func TestInstallDarwinStandIns(t *testing.T) {
	ext1, ext2 := buildExtractedPair(t)

	for _, mvMode := range []string{"h_works", "h_refused"} {
		t.Run("mv_"+mvMode, func(t *testing.T) {
			home := t.TempDir()
			unameLog := filepath.Join(t.TempDir(), "uname.log")
			fakeDir := makeDarwinStandIns(t, darwinStandInOpts{
				arch:     "arm64",
				mvMode:   mvMode,
				unameLog: unameLog,
			})
			env := buildReleaseEnv(home, fakeDir)

			localDir := filepath.Join(home, ".local")
			binXS := filepath.Join(localDir, "bin", "xs")
			currentLink := filepath.Join(localDir, "lib", "xs", "current")
			docsLink := filepath.Join(localDir, "lib", "xs", "docs")

			checkState := func(wantVer string) {
				t.Helper()
				curTarget, err := os.Readlink(currentLink)
				if err != nil {
					t.Fatalf("readlink current: %v", err)
				}
				if curTarget != wantVer {
					t.Fatalf("current symlink = %q, want %q", curTarget, wantVer)
				}
				docsTarget, err := os.Readlink(docsLink)
				if err != nil {
					t.Fatalf("readlink docs: %v", err)
				}
				if docsTarget != "current/docs" {
					t.Fatalf("docs symlink = %q, want %q", docsTarget, "current/docs")
				}
				binTarget, err := os.Readlink(binXS)
				if err != nil {
					t.Fatalf("readlink bin: %v", err)
				}
				if binTarget != "../lib/xs/current/xs" {
					t.Fatalf("bin symlink = %q, want %q", binTarget, "../lib/xs/current/xs")
				}
				stdout, stderr, err := runCmd(t, "", env, binXS, "version")
				if err != nil {
					t.Fatalf("xs version failed: %v: %s", err, stderr)
				}
				if !strings.Contains(stdout, "xs "+wantVer+"\n") {
					t.Fatalf("xs version = %q, want xs %s", stdout, wantVer)
				}
				assertNoTempArtifacts(t, localDir)
			}

			steps := []struct {
				name    string
				args    []string
				wantVer string
			}{
				{name: "install_v0.1.0", args: []string{filepath.Join(ext1, "install.sh")}, wantVer: "v0.1.0"},
				{name: "install_v0.2.0", args: []string{filepath.Join(ext2, "install.sh")}, wantVer: "v0.2.0"},
				{name: "use_v0.1.0", args: []string{filepath.Join(currentLink, "install.sh"), "--use", "v0.1.0"}, wantVer: "v0.1.0"},
			}
			for _, step := range steps {
				if err := os.Remove(unameLog); err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("remove uname log: %v", err)
				}
				stdout, stderr, err := runCmd(t, "", env, "sh", step.args...)
				if err != nil {
					t.Fatalf("%s failed: %v\nstdout: %s\nstderr: %s", step.name, err, stdout, stderr)
				}
				checkState(step.wantVer)
				if got := countUnameFlag(t, unameLog, "-s"); got != 1 {
					t.Fatalf("%s called uname -s %d times, want 1", step.name, got)
				}
			}
		})
	}
}

func TestInstallDarwinMvHNoop(t *testing.T) {
	ext1, ext2 := buildExtractedPair(t)

	assertExitOneNamesCurrent := func(t *testing.T, home string, err error, stderr string) {
		t.Helper()
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
			t.Fatalf("expected exit code 1, got err=%v stderr=%q", err, stderr)
		}
		if !strings.Contains(stderr, "current") {
			t.Fatalf("expected stderr to name current link, got: %q", stderr)
		}
		libDir := filepath.Join(home, ".local", "lib", "xs")
		for _, name := range listDirNames(t, libDir) {
			if strings.HasPrefix(name, ".") || strings.Contains(name, "-tmp-") || strings.Contains(name, ".tmp-") {
				t.Fatalf("leftover temporary entry in %s: %s", libDir, name)
			}
		}
	}

	t.Run("first_install", func(t *testing.T) {
		home := t.TempDir()
		env := buildReleaseEnv(home, makeDarwinStandIns(t, darwinStandInOpts{
			arch:   "arm64",
			mvMode: "h_noop",
		}))
		_, stderr, err := runCmd(t, "", env, "sh", filepath.Join(ext1, "install.sh"))
		assertExitOneNamesCurrent(t, home, err, stderr)
	})

	t.Run("upgrade", func(t *testing.T) {
		home := t.TempDir()
		okEnv := buildReleaseEnv(home, makeDarwinStandIns(t, darwinStandInOpts{
			arch:   "arm64",
			mvMode: "h_works",
		}))
		if _, stderr, err := runCmd(t, "", okEnv, "sh", filepath.Join(ext1, "install.sh")); err != nil {
			t.Fatalf("initial install failed: %v: %s", err, stderr)
		}
		noopEnv := buildReleaseEnv(home, makeDarwinStandIns(t, darwinStandInOpts{
			arch:   "arm64",
			mvMode: "h_noop",
		}))
		_, stderr, err := runCmd(t, "", noopEnv, "sh", filepath.Join(ext2, "install.sh"))
		assertExitOneNamesCurrent(t, home, err, stderr)
	})

	t.Run("use_same_version", func(t *testing.T) {
		home := t.TempDir()
		okEnv := buildReleaseEnv(home, makeDarwinStandIns(t, darwinStandInOpts{
			arch:   "arm64",
			mvMode: "h_works",
		}))
		if _, stderr, err := runCmd(t, "", okEnv, "sh", filepath.Join(ext1, "install.sh")); err != nil {
			t.Fatalf("initial install failed: %v: %s", err, stderr)
		}
		noopEnv := buildReleaseEnv(home, makeDarwinStandIns(t, darwinStandInOpts{
			arch:   "arm64",
			mvMode: "h_noop",
		}))
		currentScript := filepath.Join(home, ".local", "lib", "xs", "current", "install.sh")
		_, stderr, err := runCmd(t, "", noopEnv, "sh", currentScript, "--use", "v0.1.0")
		assertExitOneNamesCurrent(t, home, err, stderr)
	})
}

func TestInstallDarwinArchCheck(t *testing.T) {
	ext1, _ := buildExtractedPair(t)
	installScript := filepath.Join(ext1, "install.sh")
	wantMsg := "This download is for Macs with Apple silicon (M1 or later); on an Intel Mac you can build xs from the source (not tested), see the README."

	refusalCases := []struct {
		name string
		opts darwinStandInOpts
	}{
		{
			name: "x86_64_sysctl_0",
			opts: darwinStandInOpts{arch: "x86_64", hasSysctl: true, sysctlOut: "0", sysctlExit: 0, mvMode: "h_works"},
		},
		{
			name: "x86_64_sysctl_empty_exit0",
			opts: darwinStandInOpts{arch: "x86_64", hasSysctl: true, sysctlOut: "", sysctlExit: 0, mvMode: "h_works"},
		},
		{
			name: "x86_64_sysctl_empty_exit1",
			opts: darwinStandInOpts{arch: "x86_64", hasSysctl: true, sysctlOut: "", sysctlExit: 1, mvMode: "h_works"},
		},
		{
			name: "x86_64_no_sysctl",
			opts: darwinStandInOpts{arch: "x86_64", hasSysctl: false, mvMode: "h_works"},
		},
	}

	for _, tc := range refusalCases {
		for _, mode := range []struct {
			name string
			args []string
		}{
			{name: "install", args: []string{installScript}},
			{name: "use", args: []string{installScript, "--use", "v0.1.0"}},
		} {
			t.Run(tc.name+"_"+mode.name, func(t *testing.T) {
				home := t.TempDir()
				env := buildReleaseEnv(home, makeDarwinStandIns(t, tc.opts))
				_, stderr, err := runCmd(t, "", env, "sh", mode.args...)
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
					t.Fatalf("expected exit code 1, got err=%v stderr=%q", err, stderr)
				}
				if !strings.Contains(stderr, wantMsg) {
					t.Fatalf("stderr = %q, want sentence %q", stderr, wantMsg)
				}
				if entries := listDirNames(t, home); len(entries) != 0 {
					t.Fatalf("expected empty home directory, got %v", entries)
				}
			})
		}
	}

	allowCases := []struct {
		name string
		opts darwinStandInOpts
	}{
		{
			name: "x86_64_sysctl_1",
			opts: darwinStandInOpts{arch: "x86_64", hasSysctl: true, sysctlOut: "1", sysctlExit: 0, mvMode: "h_works"},
		},
		{
			name: "arm64_no_sysctl",
			opts: darwinStandInOpts{arch: "arm64", hasSysctl: false, mvMode: "h_works"},
		},
	}
	for _, tc := range allowCases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			env := buildReleaseEnv(home, makeDarwinStandIns(t, tc.opts))
			stdout, stderr, err := runCmd(t, "", env, "sh", installScript)
			if err != nil {
				t.Fatalf("install failed: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
			}
			binXS := filepath.Join(home, ".local", "bin", "xs")
			verOut, verErr, err := runCmd(t, "", env, binXS, "version")
			if err != nil {
				t.Fatalf("xs version failed: %v: %s", err, verErr)
			}
			if !strings.Contains(verOut, "xs v0.1.0\n") {
				t.Fatalf("xs version = %q, want xs v0.1.0", verOut)
			}
		})
	}
}

func TestMacDocsPages(t *testing.T) {
	root := repoRoot(t)
	readPage := func(rel string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(data)
	}

	// Done-when #2: no stale Linux-only wording across README, CONTRIBUTING, and docs/*.md.
	staleRe := regexp.MustCompile(`(?i)mac version is next|only works on linux|linux only`)
	docFiles, err := filepath.Glob(filepath.Join(root, "docs", "*.md"))
	if err != nil {
		t.Fatalf("glob docs/*.md: %v", err)
	}
	checkStale := append([]string{
		filepath.Join(root, "README.md"),
		filepath.Join(root, "CONTRIBUTING.md"),
	}, docFiles...)
	for _, fullPath := range checkStale {
		data, err := os.ReadFile(fullPath)
		if err != nil {
			t.Fatalf("read %s: %v", fullPath, err)
		}
		rel, _ := filepath.Rel(root, fullPath)
		for i, line := range strings.Split(string(data), "\n") {
			if match := staleRe.FindString(line); match != "" {
				t.Errorf("%s:%d contains stale phrase %q: %s", rel, i+1, match, line)
			}
		}
	}

	// Check documented launchd names against internal/timer/launchd.go.
	launchdSrc := readPage(filepath.Join("internal", "timer", "launchd.go"))
	for _, wantConst := range []string{
		`launchdLabel       = "xs-collect"`,
		`launchdPlist       = "xs-collect.plist"`,
		`launchdLog         = "xs-collect.log"`,
	} {
		if !strings.Contains(launchdSrc, wantConst) {
			t.Errorf("internal/timer/launchd.go no longer defines %q; update docs and TestMacDocsPages", wantConst)
		}
	}

	// Done-when #1: every systemctl, journalctl, and sha256sum line in install, guide, and
	// for-your-ai must have the paired Mac command in the same section within 12 lines.
	const (
		macBootout = "launchctl bootout gui/$(id -u)/xs-collect"
		macRm      = "rm -f ~/Library/LaunchAgents/xs-collect.plist ~/Library/Logs/xs-collect.log"
		macPrint   = "launchctl print gui/$(id -u)/xs-collect"
		macTail    = "tail -n 20 ~/Library/Logs/xs-collect.log"
	)
	linuxToolRe := regexp.MustCompile(`systemctl|journalctl|sha256sum`)
	for _, rel := range []string{"docs/install.md", "docs/guide.md", "docs/for-your-ai.md"} {
		lines := strings.Split(readPage(rel), "\n")
		for i, line := range lines {
			if !linuxToolRe.MatchString(line) {
				continue
			}
			// Collect the surrounding window within the same "## " section.
			start := i
			for start > 0 && i-start < 12 && !strings.HasPrefix(lines[start-1], "## ") {
				start--
			}
			end := i
			for end < len(lines)-1 && end-i < 12 && !strings.HasPrefix(lines[end+1], "## ") {
				end++
			}
			window := strings.Join(lines[start:end+1], "\n")

			var wantMac []string
			switch {
			case strings.Contains(line, "sha256sum -c"):
				wantMac = []string{"shasum -a 256 -c"}
			case strings.Contains(line, "sha256sum"):
				wantMac = []string{"shasum"}
			case strings.Contains(line, "systemctl --user disable"), strings.Contains(line, "systemctl --user daemon-reload"):
				wantMac = []string{macBootout, macRm}
			case strings.Contains(line, "systemctl --user status"):
				wantMac = []string{macPrint}
			case strings.Contains(line, "journalctl"):
				wantMac = []string{macTail}
			default:
				if !strings.Contains(window, "launchctl") && !strings.Contains(window, macTail) && !strings.Contains(window, "shasum") {
					t.Errorf("%s:%d names Linux tool without a nearby Mac command: %s", rel, i+1, line)
				}
				continue
			}
			for _, want := range wantMac {
				if !strings.Contains(window, want) {
					t.Errorf("%s:%d missing paired Mac command %q nearby for: %s", rel, i+1, want, line)
				}
			}
		}
	}

	section := func(doc, heading string) string {
		t.Helper()
		idx := strings.Index(doc, heading)
		if idx < 0 {
			t.Fatalf("missing heading %q", heading)
		}
		rest := doc[idx+len(heading):]
		if next := strings.Index(rest, "\n## "); next >= 0 {
			return rest[:next]
		}
		return rest
	}

	// What #1: README.md.
	readme := readPage("README.md")
	for _, want := range []string{
		"For Linux, and for Macs with Apple silicon.",
		"brew install cy130rg/tap/xs\n",
	} {
		if !strings.Contains(readme, want) {
			t.Errorf("README.md missing %q", want)
		}
	}

	// What #2 and #3: docs/install.md and docs/install-archive.md.
	install := readPage("docs/install.md")
	for _, want := range []string{
		"On Linux (`amd64` and `arm64`) and on Macs with Apple silicon:",
		macBootout,
		macRm,
	} {
		if !strings.Contains(install, want) {
			t.Errorf("docs/install.md missing %q", want)
		}
	}
	if strings.Contains(strings.ToLower(install), "never asks about documents") {
		t.Error("docs/install.md must not claim macOS never asks about Documents, Desktop, or Downloads")
	}

	installArchive := readPage("docs/install-archive.md")
	for _, want := range []string{
		"xs-vX.Y.Z-darwin-arm64.tar.gz",
		"fetch it with `curl` as shown, because macOS may block a file downloaded in the browser.",
		"`xs` isn't tested on Intel Macs; you can [build it from the source](#build-it-from-the-source) there.",
		"tar -xzf xs-vX.Y.Z-darwin-arm64.tar.gz -C xs-vX.Y.Z",
	} {
		if !strings.Contains(installArchive, want) {
			t.Errorf("docs/install-archive.md missing %q", want)
		}
	}
	if strings.Contains(strings.ToLower(installArchive), "never asks about documents") {
		t.Error("docs/install-archive.md must not claim macOS never asks about Documents, Desktop, or Downloads")
	}

	// What #4: docs/guide.md.
	guide := readPage("docs/guide.md")
	collectingSec := section(guide, "## Is it still collecting?")
	if !strings.Contains(collectingSec, "On a Mac, the timer doesn't run on time while the Mac sleeps and catches up afterwards.") {
		t.Error("docs/guide.md 'Is it still collecting?' missing Mac sleep catch-up sentence")
	}
	var timerRow string
	for _, line := range strings.Split(guide, "\n") {
		if strings.Contains(line, "| `No supported timer on this system` |") {
			timerRow = line
			break
		}
	}
	if timerRow == "" {
		t.Fatal("docs/guide.md missing 'No supported timer on this system' table row")
	}
	for _, want := range []string{"own screen", "ssh", "run `xs setup` again in a terminal on that screen"} {
		if !strings.Contains(timerRow, want) {
			t.Errorf("docs/guide.md timer row missing %q: %s", want, timerRow)
		}
	}
	for _, want := range []string{macPrint, macTail} {
		if !strings.Contains(guide, want) {
			t.Errorf("docs/guide.md missing %q", want)
		}
	}

	// What #4: docs/for-your-ai.md.
	forAI := readPage("docs/for-your-ai.md")
	for _, want := range []string{
		macPrint,
		macTail,
		"with the message from the journal (on a Mac, the log).",
	} {
		if !strings.Contains(forAI, want) {
			t.Errorf("docs/for-your-ai.md missing %q", want)
		}
	}

	// What #5: CONTRIBUTING.md.
	contributing := readPage("CONTRIBUTING.md")
	portingSec := section(contributing, "## Porting It to Another System")
	for _, want := range []string{
		"`xs` works on Linux and on Macs with Apple silicon.",
		"other systems, such as Windows",
		"`internal/timer/launchd.go`",
	} {
		if !strings.Contains(portingSec, want) {
			t.Errorf("CONTRIBUTING.md porting section missing %q", want)
		}
	}
	if !strings.Contains(contributing, "CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -o /dev/null ./...") {
		t.Error("CONTRIBUTING.md missing darwin/arm64 build check command")
	}
}

func TestInstallPagesSplit(t *testing.T) {
	root := repoRoot(t)
	readPage := func(rel string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(data)
	}
	section := func(doc, heading string) string {
		t.Helper()
		idx := strings.Index(doc, "\n"+heading+"\n")
		if idx < 0 {
			if strings.HasPrefix(doc, heading+"\n") {
				idx = 0
			} else {
				t.Fatalf("missing heading %q", heading)
			}
		} else {
			idx++
		}
		rest := doc[idx+len(heading):]
		if next := strings.Index(rest, "\n## "); next >= 0 {
			return rest[:next]
		}
		return rest
	}
	headingSlugs := func(content string) map[string]bool {
		slugs := make(map[string]bool)
		seen := make(map[string]int)
		inFence := false
		for _, line := range strings.Split(content, "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
				inFence = !inFence
				continue
			}
			if inFence || !strings.HasPrefix(line, "#") {
				continue
			}
			level := 0
			for level < len(line) && line[level] == '#' {
				level++
			}
			if level == 0 || level >= len(line) || line[level] != ' ' {
				continue
			}
			text := strings.TrimSpace(line[level+1:])
			var b strings.Builder
			for _, r := range strings.ToLower(text) {
				switch {
				case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
					b.WriteRune(r)
				case r == ' ':
					b.WriteByte('-')
				}
			}
			slug := b.String()
			if n := seen[slug]; n > 0 {
				seen[slug] = n + 1
				slug = fmt.Sprintf("%s-%d", slug, n)
			} else {
				seen[slug] = 1
			}
			slugs[slug] = true
		}
		return slugs
	}

	install := readPage("docs/install.md")
	installArchive := readPage("docs/install-archive.md")
	releasing := readPage("docs/releasing.md")
	readme := readPage("README.md")
	contributing := readPage("CONTRIBUTING.md")
	guide := readPage("docs/guide.md")
	forAI := readPage("docs/for-your-ai.md")

	// Done-when #1 & What #1: docs/install.md order, first command, and restricted lines.
	var installHeadings []string
	for _, line := range strings.Split(install, "\n") {
		if strings.HasPrefix(line, "## ") {
			installHeadings = append(installHeadings, line)
		}
	}
	wantHeadings := []string{
		"## Homebrew",
		"## Debian and Ubuntu",
		"## Set it up",
		"## Remove",
	}
	if !slices.Equal(installHeadings, wantHeadings) {
		t.Fatalf("docs/install.md headings = %q, want %q", installHeadings, wantHeadings)
	}

	firstBlockStart := strings.Index(install, "```sh\n")
	if firstBlockStart < 0 {
		t.Fatal("docs/install.md has no ```sh code block")
	}
	rest := install[firstBlockStart+len("```sh\n"):]
	firstBlockEnd := strings.Index(rest, "\n```")
	if firstBlockEnd < 0 {
		t.Fatal("docs/install.md has unclosed first ```sh code block")
	}
	firstLines := strings.Split(strings.TrimSpace(rest[:firstBlockEnd]), "\n")
	if len(firstLines) < 1 || strings.TrimSpace(firstLines[0]) != "brew install cy130rg/tap/xs" {
		t.Fatalf("first command in docs/install.md = %q, want %q", firstLines, "brew install cy130rg/tap/xs")
	}

	const debCurlLine = "curl -fLO https://github.com/Cy130rg/xs/releases/latest/download/xs_amd64.deb"
	restrictedRe := regexp.MustCompile(`\b(curl|ssh-keygen|tar)\b`)
	for i, line := range strings.Split(install, "\n") {
		if restrictedRe.MatchString(line) && strings.TrimSpace(line) != debCurlLine {
			t.Errorf("docs/install.md:%d has disallowed curl/ssh-keygen/tar line: %s", i+1, line)
		}
	}

	choices, _, _ := strings.Cut(install, "\n## ")
	for _, want := range []string{"(install-archive.md)", "(install-archive.md#build-it-from-the-source)"} {
		if !strings.Contains(choices, want) {
			t.Errorf("docs/install.md doesn't offer %q at the top", want)
		}
	}
	// Private folders come before the first collect, on every page that leads to it.
	for name, page := range map[string]string{"README.md": readme, "docs/guide.md": section(guide, "## The first ten minutes")} {
		leave, setup := strings.Index(page, "xs leave-out "), strings.Index(page, "xs setup")
		if leave < 0 || setup < leave {
			t.Errorf("%s must show xs leave-out before xs setup", name)
		}
	}

	// Done-when #2: every command from the original docs/install.md is in one of the three pages.
	combined := install + "\n" + installArchive + "\n" + releasing
	origCommands := []string{
		"brew install cy130rg/tap/xs",
		"xs setup",
		debCurlLine,
		"sudo apt install ./xs_amd64.deb",
		"curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/xs-signers",
		"curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/xs-vX.Y.Z-linux-ARCH.tar.gz",
		"curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/xs-vX.Y.Z-darwin-arm64.tar.gz",
		"curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/SHA256SUMS",
		"curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/SHA256SUMS.sig",
		"ssh-keygen -Y verify -f xs-signers -I xs -n xs-release -s SHA256SUMS.sig < SHA256SUMS && grep ' xs-vX.Y.Z-linux-ARCH.tar.gz$' SHA256SUMS | sha256sum -c",
		"ssh-keygen -Y verify -f xs-signers -I xs -n xs-release -s SHA256SUMS.sig < SHA256SUMS && grep ' xs-vX.Y.Z-darwin-arm64.tar.gz$' SHA256SUMS | shasum -a 256 -c",
		"mkdir xs-vX.Y.Z",
		"tar -xzf xs-vX.Y.Z-linux-ARCH.tar.gz -C xs-vX.Y.Z",
		"tar -xzf xs-vX.Y.Z-darwin-arm64.tar.gz -C xs-vX.Y.Z",
		"sh xs-vX.Y.Z/install.sh",
		"~/.local/bin/xs version",
		`export PATH="$HOME/.local/bin:$PATH"`,
		"ls ~/.local/lib/xs",
		"sh ~/.local/lib/xs/current/install.sh --use vX.Y.Z",
		"systemctl --user disable --now xs-collect.timer",
		"rm -f ~/.config/systemd/user/xs-collect.timer ~/.config/systemd/user/xs-collect.service",
		"systemctl --user daemon-reload",
		"launchctl bootout gui/$(id -u)/xs-collect",
		"rm -f ~/Library/LaunchAgents/xs-collect.plist ~/Library/Logs/xs-collect.log",
		"rm -f ~/.local/bin/xs",
		"rm -rf ~/.local/lib/xs",
		"rm -rf ~/.config/xs ~/.local/share/xs",
		"git clone https://github.com/Cy130rg/xs && cd xs",
		"CGO_ENABLED=0 go build -o ~/.local/bin/xs ./cmd/xs",
		"go run ./scripts/release -version vX.Y.Z -out ./dist",
		"ssh-keygen -Y sign -n xs-release -f KEY SHA256SUMS",
	}
	for _, cmdLine := range origCommands {
		if !strings.Contains(combined, cmdLine) {
			t.Errorf("command missing from install.md, install-archive.md, and releasing.md: %s", cmdLine)
		}
	}

	// What #3 & #4: releasing.md, CONTRIBUTING.md, and releaseDocPages membership.
	for _, want := range []string{"# Releasing (for maintainers)", "## When a signing key is lost"} {
		if !strings.Contains(releasing, want) {
			t.Errorf("docs/releasing.md missing %q", want)
		}
	}
	if !strings.Contains(contributing, "](docs/releasing.md)") {
		t.Error("CONTRIBUTING.md does not link to docs/releasing.md")
	}
	if !slices.Contains(releaseDocPages, "docs/install-archive.md") {
		t.Error("releaseDocPages must include docs/install-archive.md")
	}
	if slices.Contains(releaseDocPages, "docs/releasing.md") {
		t.Error("releaseDocPages must not include docs/releasing.md")
	}
	for _, page := range releaseDocPages {
		if !strings.HasSuffix(page, ".md") {
			continue
		}
		for _, dest := range extractMarkdownLinks(readPage(page)) {
			if strings.Contains(dest, "releasing.md") {
				t.Errorf("shipped page %s links to releasing.md: %s", page, dest)
			}
		}
	}

	// What #5: references in README.md, docs/for-your-ai.md, and docs/guide.md.
	if !strings.Contains(readme, "](docs/install.md)") || !strings.Contains(readme, "](docs/install-archive.md)") {
		t.Error("README.md must link to both docs/install.md and docs/install-archive.md")
	}
	if !strings.Contains(forAI, "`install.md`") || !strings.Contains(forAI, "`install-archive.md`") {
		t.Error("docs/for-your-ai.md must reference both install.md and install-archive.md")
	}
	if !strings.Contains(guide, "](install.md)") {
		t.Error("docs/guide.md must link to install.md")
	}

	// Done-when #3: every relative/fragment link from and to the three pages points to an existing file and heading.
	pagesToCheck := []struct {
		rel      string
		onlyRefs bool
	}{
		{rel: "docs/install.md"},
		{rel: "docs/install-archive.md"},
		{rel: "docs/releasing.md"},
		{rel: "README.md", onlyRefs: true},
		{rel: "CONTRIBUTING.md", onlyRefs: true},
		{rel: "docs/guide.md", onlyRefs: true},
	}
	targets := map[string]bool{
		"docs/install.md":         true,
		"docs/install-archive.md": true,
		"docs/releasing.md":       true,
	}
	for _, p := range pagesToCheck {
		content := readPage(p.rel)
		for _, dest := range extractMarkdownLinks(content) {
			if dest == "" || urlSchemePattern.MatchString(dest) {
				continue
			}
			filePart, fragment, hasFrag := strings.Cut(dest, "#")
			var resolved string
			if filePart == "" {
				resolved = p.rel
			} else {
				resolved = path.Clean(path.Join(path.Dir(p.rel), filePart))
			}
			if p.onlyRefs && !targets[resolved] {
				continue
			}
			targetData, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(resolved)))
			if err != nil {
				t.Errorf("%s: link %q -> %s does not exist: %v", p.rel, dest, resolved, err)
				continue
			}
			if hasFrag && fragment != "" {
				if !headingSlugs(string(targetData))[fragment] {
					t.Errorf("%s: link %q -> heading #%s not found in %s", p.rel, dest, fragment, resolved)
				}
			}
		}
	}

	// Done-when #4 & What #6: Mac block and Linux block stand apart with every step in order.
	checkOrder := func(name, block string, steps []string) {
		t.Helper()
		pos := -1
		for _, step := range steps {
			idx := strings.Index(block, step)
			if idx < 0 {
				t.Errorf("%s missing step: %s", name, step)
				continue
			}
			if idx <= pos {
				t.Errorf("%s step out of order: %s", name, step)
			}
			pos = idx
		}
	}

	macBlock := section(installArchive, "## Mac (Apple silicon)")
	checkOrder("docs/install-archive.md Mac block", macBlock, []string{
		"curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/xs-signers",
		"curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/xs-vX.Y.Z-darwin-arm64.tar.gz",
		"curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/SHA256SUMS",
		"curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/SHA256SUMS.sig",
		"ssh-keygen -Y verify -f xs-signers -I xs -n xs-release -s SHA256SUMS.sig < SHA256SUMS && grep ' xs-vX.Y.Z-darwin-arm64.tar.gz$' SHA256SUMS | shasum -a 256 -c",
		"mkdir xs-vX.Y.Z",
		"tar -xzf xs-vX.Y.Z-darwin-arm64.tar.gz -C xs-vX.Y.Z",
		"sh xs-vX.Y.Z/install.sh",
		"~/.local/bin/xs version",
	})
	macLower := strings.ToLower(macBlock)
	for _, forbidden := range []string{"linux", "systemctl", "journalctl", ".deb", "red hat"} {
		if strings.Contains(macLower, forbidden) {
			t.Errorf("docs/install-archive.md Mac block contains Linux text %q", forbidden)
		}
	}
	macLinuxToolRe := regexp.MustCompile(`\b(sha256sum|apt|dpkg)\b`)
	if match := macLinuxToolRe.FindString(macLower); match != "" {
		t.Errorf("docs/install-archive.md Mac block contains Linux tool %q", match)
	}
	for _, forbidden := range []string{"ARCH", "amd64"} {
		if strings.Contains(macBlock, forbidden) {
			t.Errorf("docs/install-archive.md Mac block contains Linux text %q", forbidden)
		}
	}

	linuxBlock := section(installArchive, "## Linux")
	checkOrder("docs/install-archive.md Linux block", linuxBlock, []string{
		"curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/xs-signers",
		"curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/xs-vX.Y.Z-linux-ARCH.tar.gz",
		"curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/SHA256SUMS",
		"curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/SHA256SUMS.sig",
		"ssh-keygen -Y verify -f xs-signers -I xs -n xs-release -s SHA256SUMS.sig < SHA256SUMS && grep ' xs-vX.Y.Z-linux-ARCH.tar.gz$' SHA256SUMS | sha256sum -c",
		"mkdir xs-vX.Y.Z",
		"tar -xzf xs-vX.Y.Z-linux-ARCH.tar.gz -C xs-vX.Y.Z",
		"sh xs-vX.Y.Z/install.sh",
		"~/.local/bin/xs version",
	})
	linuxLower := strings.ToLower(linuxBlock)
	for _, forbidden := range []string{"darwin", "shasum"} {
		if strings.Contains(linuxLower, forbidden) {
			t.Errorf("docs/install-archive.md Linux block contains Mac text %q", forbidden)
		}
	}
}
