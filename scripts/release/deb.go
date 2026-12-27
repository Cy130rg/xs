package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"path"
	"strings"
	"unicode"

	"xs/internal/fsx"
)

const (
	arMagic         = "!<arch>\n"
	debBinaryFormat = "2.0\n"
	debMaintainer   = "Cy130rg"
	debSection      = "utils"
	debPriority     = "optional"
	debHomepage     = "https://github.com/Cy130rg/xs"
	debDescription  = "searchable, self-compressing archive of your AI coding sessions"
)

type arMember struct {
	name string
	data []byte
}

type debInputs struct {
	version  string
	arch     string
	binary   []byte
	readme   []byte
	docs     []archiveEntry
	licences []archiveEntry
}

func debFileName(version, arch string) string {
	return fmt.Sprintf("xs_%s_%s.deb", strings.TrimPrefix(version, "v"), arch)
}

func withParentDirs(files []archiveEntry) ([]archiveEntry, error) {
	seen := make(map[string]bool)
	out := make([]archiveEntry, 0, len(files)+8)
	for _, f := range files {
		if !strings.HasPrefix(f.name, "./") || strings.HasSuffix(f.name, "/") {
			return nil, fmt.Errorf("invalid deb entry path %q", f.name)
		}
		if !seen["./"] {
			seen["./"] = true
			out = append(out, archiveEntry{name: "./", mode: 0o755, dir: true})
		}
		parts := strings.Split(strings.TrimPrefix(f.name, "./"), "/")
		cur := "."
		for _, p := range parts[:len(parts)-1] {
			cur += "/" + p
			dirName := cur + "/"
			if !seen[dirName] {
				seen[dirName] = true
				out = append(out, archiveEntry{name: dirName, mode: 0o755, dir: true})
			}
		}
		out = append(out, f)
	}
	return out, nil
}

func debDataEntries(in debInputs) ([]archiveEntry, error) {
	files := make([]archiveEntry, 0, 2+len(in.licences)+len(in.docs))
	files = append(files, archiveEntry{
		name: "./usr/bin/xs",
		mode: 0o755,
		data: in.binary,
	})
	for _, lic := range in.licences {
		base := path.Base(lic.name)
		if base == "LICENSE" {
			base = "copyright"
		}
		files = append(files, archiveEntry{
			name: "./usr/share/doc/xs/" + base,
			mode: 0o644,
			data: lic.data,
		})
	}
	files = append(files, archiveEntry{
		name: "./usr/share/xs/README.md",
		mode: 0o644,
		data: in.readme,
	})
	for _, doc := range in.docs {
		files = append(files, archiveEntry{
			name: "./usr/share/xs/docs/" + path.Base(doc.name),
			mode: 0o644,
			data: doc.data,
		})
	}
	return withParentDirs(files)
}

func installedSizeKiB(entries []archiveEntry) int64 {
	var total int64
	for _, e := range entries {
		if e.dir {
			continue
		}
		total += int64(len(e.data))
	}
	return (total + 1023) / 1024
}

func debControlText(version, arch string, installedKiB int64) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "Package: xs\n")
	fmt.Fprintf(&b, "Version: %s\n", version)
	fmt.Fprintf(&b, "Architecture: %s\n", arch)
	fmt.Fprintf(&b, "Maintainer: %s\n", debMaintainer)
	fmt.Fprintf(&b, "Installed-Size: %d\n", installedKiB)
	fmt.Fprintf(&b, "Section: %s\n", debSection)
	fmt.Fprintf(&b, "Priority: %s\n", debPriority)
	fmt.Fprintf(&b, "Homepage: %s\n", debHomepage)
	fmt.Fprintf(&b, "Description: %s\n", debDescription)
	return []byte(b.String())
}

func validArMemberName(name string) bool {
	if len(name) < 1 || len(name) > 16 {
		return false
	}
	for _, r := range name {
		if r == '/' || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

func writeAr(w io.Writer, members []arMember) error {
	if _, err := io.WriteString(w, arMagic); err != nil {
		return fmt.Errorf("ar magic: %w", err)
	}
	for _, m := range members {
		if !validArMemberName(m.name) {
			return fmt.Errorf("invalid ar member name %q", m.name)
		}
		if int64(len(m.data)) > 9999999999 {
			return fmt.Errorf("ar member %s too large: %d bytes", m.name, len(m.data))
		}
		hdr := fmt.Sprintf("%-16s%-12d%-6d%-6d%-8o%-10d`\n", m.name, 0, 0, 0, 0o100644, len(m.data))
		if len(hdr) != 60 {
			return fmt.Errorf("ar header length for %s = %d, want 60", m.name, len(hdr))
		}
		if _, err := io.WriteString(w, hdr); err != nil {
			return fmt.Errorf("ar header %s: %w", m.name, err)
		}
		if _, err := w.Write(m.data); err != nil {
			return fmt.Errorf("ar body %s: %w", m.name, err)
		}
		if len(m.data)%2 == 1 {
			if _, err := w.Write([]byte{'\n'}); err != nil {
				return fmt.Errorf("ar padding %s: %w", m.name, err)
			}
		}
	}
	return nil
}

func writeDeb(path string, in debInputs) (string, error) {
	ver := strings.TrimPrefix(in.version, "v")
	if ver == "" || strings.ContainsFunc(ver, unicode.IsSpace) {
		return "", fmt.Errorf("invalid deb version %q", in.version)
	}
	if in.arch != "amd64" && in.arch != "arm64" {
		return "", fmt.Errorf("unsupported deb architecture %q", in.arch)
	}

	dataEntries, err := debDataEntries(in)
	if err != nil {
		return "", err
	}
	controlBytes := debControlText(ver, in.arch, installedSizeKiB(dataEntries))

	var controlBuf bytes.Buffer
	controlEntries := []archiveEntry{
		{name: "./control", mode: 0o644, data: controlBytes},
	}
	if err := writeTarGz(&controlBuf, controlEntries); err != nil {
		return "", fmt.Errorf("control.tar.gz: %w", err)
	}

	var dataBuf bytes.Buffer
	if err := writeTarGz(&dataBuf, dataEntries); err != nil {
		return "", fmt.Errorf("data.tar.gz: %w", err)
	}

	members := []arMember{
		{name: "debian-binary", data: []byte(debBinaryFormat)},
		{name: "control.tar.gz", data: controlBuf.Bytes()},
		{name: "data.tar.gz", data: dataBuf.Bytes()},
	}

	hasher := sha256.New()
	err = fsx.WriteAtomic(path, func(w io.Writer) error {
		hasher.Reset()
		return writeAr(io.MultiWriter(w, hasher), members)
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}
