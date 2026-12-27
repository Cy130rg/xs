package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type parsedArMember struct {
	name  string
	mtime string
	uid   string
	gid   string
	mode  string
	data  []byte
}

type parsedTarEntry struct {
	name     string
	typeflag byte
	mode     int64
	data     []byte
}

func readAr(t *testing.T, data []byte) []parsedArMember {
	t.Helper()
	if len(data) < len(arMagic) || string(data[:len(arMagic)]) != arMagic {
		t.Fatalf("invalid ar magic: got %q, want %q", data[:min(len(data), len(arMagic))], arMagic)
	}
	pos := len(arMagic)
	var members []parsedArMember
	for pos < len(data) {
		if len(data)-pos < 60 {
			t.Fatalf("truncated ar header at offset %d: %d bytes left", pos, len(data)-pos)
		}
		hdr := data[pos : pos+60]
		pos += 60
		if hdr[58] != '`' || hdr[59] != '\n' {
			t.Fatalf("invalid ar header terminator at offset %d: %q", pos-60, hdr[58:60])
		}
		sizeStr := strings.TrimSpace(string(hdr[48:58]))
		size, err := strconv.Atoi(sizeStr)
		if err != nil || size < 0 {
			t.Fatalf("invalid ar member size %q: %v", sizeStr, err)
		}
		if len(data)-pos < size {
			t.Fatalf("truncated ar member body at offset %d: need %d, have %d", pos, size, len(data)-pos)
		}
		body := data[pos : pos+size]
		pos += size
		if size%2 == 1 {
			if pos >= len(data) || data[pos] != '\n' {
				t.Fatalf("missing ar padding newline after odd-length member %q", strings.TrimSpace(string(hdr[0:16])))
			}
			pos++
		}
		members = append(members, parsedArMember{
			name:  strings.TrimSpace(string(hdr[0:16])),
			mtime: strings.TrimSpace(string(hdr[16:28])),
			uid:   strings.TrimSpace(string(hdr[28:34])),
			gid:   strings.TrimSpace(string(hdr[34:40])),
			mode:  strings.TrimSpace(string(hdr[40:48])),
			data:  body,
		})
	}
	if pos != len(data) {
		t.Fatalf("trailing ar bytes: pos=%d len=%d", pos, len(data))
	}
	return members
}

func readTarGzEntries(t *testing.T, label string, gzBytes []byte) []parsedTarEntry {
	t.Helper()
	gr, err := gzip.NewReader(bytes.NewReader(gzBytes))
	if err != nil {
		t.Fatalf("%s: gzip reader: %v", label, err)
	}
	defer func() { _ = gr.Close() }()

	if gr.Name != "" {
		t.Errorf("%s: gzip Name = %q, want empty", label, gr.Name)
	}
	if gr.Comment != "" {
		t.Errorf("%s: gzip Comment = %q, want empty", label, gr.Comment)
	}
	if len(gr.Extra) != 0 {
		t.Errorf("%s: gzip Extra length = %d, want 0", label, len(gr.Extra))
	}
	if !gr.ModTime.IsZero() {
		t.Errorf("%s: gzip ModTime = %v, want zero", label, gr.ModTime)
	}
	if gr.OS != 255 {
		t.Errorf("%s: gzip OS = %d, want 255", label, gr.OS)
	}

	var entries []parsedTarEntry
	tr := tar.NewReader(gr)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("%s: tar next: %v", label, err)
		}
		if hdr.Uid != 0 || hdr.Gid != 0 {
			t.Errorf("%s:%s uid/gid = %d/%d, want 0/0", label, hdr.Name, hdr.Uid, hdr.Gid)
		}
		if hdr.Uname != "" || hdr.Gname != "" {
			t.Errorf("%s:%s uname/gname = %q/%q, want empty", label, hdr.Name, hdr.Uname, hdr.Gname)
		}
		if hdr.ModTime.Unix() != 0 {
			t.Errorf("%s:%s ModTime = %v, want unix epoch", label, hdr.Name, hdr.ModTime)
		}
		if !hdr.AccessTime.IsZero() {
			t.Errorf("%s:%s AccessTime = %v, want zero", label, hdr.Name, hdr.AccessTime)
		}
		if !hdr.ChangeTime.IsZero() {
			t.Errorf("%s:%s ChangeTime = %v, want zero", label, hdr.Name, hdr.ChangeTime)
		}
		if hdr.Format != tar.FormatUSTAR {
			t.Errorf("%s:%s Format = %v, want FormatUSTAR", label, hdr.Name, hdr.Format)
		}
		var body []byte
		if hdr.Typeflag == tar.TypeReg {
			body, err = io.ReadAll(tr)
			if err != nil {
				t.Fatalf("%s:%s read body: %v", label, hdr.Name, err)
			}
		}
		entries = append(entries, parsedTarEntry{
			name:     hdr.Name,
			typeflag: hdr.Typeflag,
			mode:     hdr.Mode & 0o777,
			data:     body,
		})
	}
	return entries
}

func debParentDir(name string) string {
	trimmed := strings.TrimPrefix(strings.TrimSuffix(name, "/"), "./")
	parent := path.Dir(trimmed)
	if parent == "." {
		return "./"
	}
	return "./" + parent + "/"
}

func TestDebPackagesStructureAndBinary(t *testing.T) {
	root := repoRoot(t)
	outDir := filepath.Join(t.TempDir(), "release")
	if _, err := buildRelease(context.Background(), root, "v0.1.0", outDir); err != nil {
		t.Fatalf("buildRelease: %v", err)
	}

	wantDirs := []string{
		"./",
		"./usr/",
		"./usr/bin/",
		"./usr/share/",
		"./usr/share/doc/",
		"./usr/share/doc/xs/",
		"./usr/share/xs/",
		"./usr/share/xs/docs/",
	}

	wantFileModes := map[string]int64{
		"./usr/bin/xs":                            0o755,
		"./usr/share/doc/xs/copyright":            0o644,
		"./usr/share/doc/xs/NOTICE":               0o644,
		"./usr/share/doc/xs/THIRD_PARTY_LICENSES": 0o644,
		"./usr/share/xs/README.md":                0o644,
	}
	wantFileContent := map[string][]byte{}
	readRepo := func(rel string) []byte {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read repo %s: %v", rel, err)
		}
		return data
	}
	wantFileContent["./usr/share/doc/xs/copyright"] = readRepo("LICENSE")
	wantFileContent["./usr/share/doc/xs/NOTICE"] = readRepo("NOTICE")
	wantFileContent["./usr/share/doc/xs/THIRD_PARTY_LICENSES"] = readRepo("THIRD_PARTY_LICENSES")
	wantFileContent["./usr/share/xs/README.md"] = readRepo("README.md")
	for _, page := range releaseDocPages {
		dest := "./usr/share/xs/docs/" + path.Base(page)
		wantFileModes[dest] = 0o644
		wantFileContent[dest] = readRepo(page)
	}

	archBinaries := make(map[string][]byte)
	for _, arch := range []string{"amd64", "arm64"} {
		t.Run(arch, func(t *testing.T) {
			debName := debFileName("v0.1.0", arch)
			if want := "xs_0.1.0_" + arch + ".deb"; debName != want {
				t.Fatalf("debFileName = %q, want %q", debName, want)
			}
			debBytes, err := os.ReadFile(filepath.Join(outDir, debName))
			if err != nil {
				t.Fatalf("read %s: %v", debName, err)
			}

			members := readAr(t, debBytes)
			if len(members) != 3 {
				t.Fatalf("%s has %d ar members, want 3", debName, len(members))
			}
			wantNames := []string{"debian-binary", "control.tar.gz", "data.tar.gz"}
			for i, m := range members {
				if m.name != wantNames[i] {
					t.Fatalf("%s member %d = %q, want %q", debName, i, m.name, wantNames[i])
				}
				if m.mtime != "0" || m.uid != "0" || m.gid != "0" || m.mode != "100644" {
					t.Fatalf("%s member %s metadata = (mtime=%s uid=%s gid=%s mode=%s), want (0 0 0 100644)",
						debName, m.name, m.mtime, m.uid, m.gid, m.mode)
				}
			}
			if string(members[0].data) != "2.0\n" {
				t.Fatalf("%s debian-binary = %q, want %q", debName, string(members[0].data), "2.0\n")
			}

			// Inspect data.tar.gz first so we can verify Installed-Size against it.
			dataEntries := readTarGzEntries(t, debName+":data.tar.gz", members[2].data)
			seenDirs := make(map[string]bool)
			seenFiles := make(map[string]bool)
			var gotDirs []string
			var totalBytes int64
			var debBin []byte
			for _, e := range dataEntries {
				switch e.typeflag {
				case tar.TypeDir:
					if !strings.HasPrefix(e.name, "./") || !strings.HasSuffix(e.name, "/") {
						t.Fatalf("%s dir entry %q must start with ./ and end with /", debName, e.name)
					}
					if seenDirs[e.name] {
						t.Fatalf("%s duplicate dir entry %q", debName, e.name)
					}
					if e.mode != 0o755 {
						t.Fatalf("%s dir %q mode = %o, want 755", debName, e.name, e.mode)
					}
					if e.name != "./" {
						parent := debParentDir(e.name)
						if !seenDirs[parent] {
							t.Fatalf("%s dir %q appeared before parent %q", debName, e.name, parent)
						}
					}
					seenDirs[e.name] = true
					gotDirs = append(gotDirs, e.name)
				case tar.TypeReg:
					if seenFiles[e.name] {
						t.Fatalf("%s duplicate file entry %q", debName, e.name)
					}
					parent := debParentDir(e.name)
					if !seenDirs[parent] {
						t.Fatalf("%s file %q appeared before parent dir %q", debName, e.name, parent)
					}
					wantMode, ok := wantFileModes[e.name]
					if !ok {
						t.Fatalf("%s unexpected file %q in data.tar.gz", debName, e.name)
					}
					if e.mode != wantMode {
						t.Fatalf("%s file %q mode = %o, want %o", debName, e.name, e.mode, wantMode)
					}
					if wantContent, hasContent := wantFileContent[e.name]; hasContent {
						if !bytes.Equal(e.data, wantContent) {
							t.Fatalf("%s file %q content differs from repo", debName, e.name)
						}
					} else if e.name == "./usr/bin/xs" {
						debBin = e.data
					}
					seenFiles[e.name] = true
					totalBytes += int64(len(e.data))
				default:
					t.Fatalf("%s unexpected tar entry type %v for %q", debName, e.typeflag, e.name)
				}
			}
			slices.Sort(gotDirs)
			if !slices.Equal(gotDirs, wantDirs) {
				t.Fatalf("%s dirs = %v, want %v", debName, gotDirs, wantDirs)
			}
			for wantFile := range wantFileModes {
				if !seenFiles[wantFile] {
					t.Fatalf("%s missing file %q in data.tar.gz", debName, wantFile)
				}
			}
			if len(debBin) == 0 {
				t.Fatalf("%s ./usr/bin/xs is empty", debName)
			}

			// Verify ./usr/bin/xs matches the Linux archive binary for the same arch.
			archiveFiles := readArchiveFiles(t, filepath.Join(outDir, "xs-v0.1.0-linux-"+arch+".tar.gz"))
			archiveBin, ok := archiveFiles["xs"]
			if !ok {
				t.Fatalf("linux-%s archive missing xs binary", arch)
			}
			if !bytes.Equal(debBin, archiveBin) {
				t.Fatalf("%s ./usr/bin/xs differs from linux-%s archive binary (%d vs %d bytes)",
					debName, arch, len(debBin), len(archiveBin))
			}
			archBinaries[arch] = debBin

			// Inspect control.tar.gz: must contain only ./control with exact fields.
			controlEntries := readTarGzEntries(t, debName+":control.tar.gz", members[1].data)
			if len(controlEntries) != 1 {
				t.Fatalf("%s control.tar.gz has %d entries, want 1", debName, len(controlEntries))
			}
			ctrl := controlEntries[0]
			if ctrl.name != "./control" || ctrl.typeflag != tar.TypeReg || ctrl.mode != 0o644 {
				t.Fatalf("%s control entry = (name=%q type=%v mode=%o), want (\"./control\" TypeReg 644)",
					debName, ctrl.name, ctrl.typeflag, ctrl.mode)
			}
			wantKiB := (totalBytes + 1023) / 1024
			wantControl := strings.Join([]string{
				"Package: xs",
				"Version: 0.1.0",
				"Architecture: " + arch,
				"Maintainer: Cy130rg",
				"Installed-Size: " + strconv.FormatInt(wantKiB, 10),
				"Section: utils",
				"Priority: optional",
				"Homepage: https://github.com/Cy130rg/xs",
				"Description: searchable, self-compressing archive of your AI coding sessions",
				"",
			}, "\n")
			if string(ctrl.data) != wantControl {
				t.Fatalf("%s control mismatch:\ngot:\n%s\nwant:\n%s", debName, string(ctrl.data), wantControl)
			}
		})
	}

	if bytes.Equal(archBinaries["amd64"], archBinaries["arm64"]) {
		t.Fatal("expected amd64 and arm64 Debian binaries to differ")
	}
}

func TestWriteArPaddingAndValidation(t *testing.T) {
	t.Run("odd_and_even_members", func(t *testing.T) {
		var buf bytes.Buffer
		members := []arMember{
			{name: "odd", data: []byte("abc")},
			{name: "even", data: []byte("wxyz")},
		}
		if err := writeAr(&buf, members); err != nil {
			t.Fatalf("writeAr: %v", err)
		}
		got := readAr(t, buf.Bytes())
		if len(got) != 2 {
			t.Fatalf("got %d members, want 2", len(got))
		}
		if string(got[0].data) != "abc" || string(got[1].data) != "wxyz" {
			t.Fatalf("member bodies = %q, %q", got[0].data, got[1].data)
		}
		wantLen := len(arMagic) + 60 + 3 + 1 + 60 + 4
		if buf.Len() != wantLen {
			t.Fatalf("encoded length = %d, want %d", buf.Len(), wantLen)
		}
	})

	t.Run("invalid_names", func(t *testing.T) {
		for _, bad := range []string{"", "has space", "has/slash", "too-long-member-name"} {
			var buf bytes.Buffer
			if err := writeAr(&buf, []arMember{{name: bad, data: []byte("x")}}); err == nil {
				t.Fatalf("expected error for ar member name %q", bad)
			}
		}
	})

	t.Run("installed_size_kib", func(t *testing.T) {
		cases := []struct {
			entries []archiveEntry
			want    int64
		}{
			{entries: nil, want: 0},
			{entries: []archiveEntry{{dir: true, data: make([]byte, 5000)}}, want: 0},
			{entries: []archiveEntry{{data: make([]byte, 1)}}, want: 1},
			{entries: []archiveEntry{{data: make([]byte, 1024)}}, want: 1},
			{entries: []archiveEntry{{data: make([]byte, 1025)}}, want: 2},
		}
		for i, tc := range cases {
			if got := installedSizeKiB(tc.entries); got != tc.want {
				t.Errorf("case %d: installedSizeKiB = %d, want %d", i, got, tc.want)
			}
		}
	})
}
