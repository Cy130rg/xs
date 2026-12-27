package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var updateLicences = flag.Bool("update", false, "write THIRD_PARTY_LICENSES anew")

var licenceName = regexp.MustCompile(`(?i)^(licen[cs]e|copying|notice|patents)`)

const licencesIntro = `The xs program has the Go standard library and the modules below built in.
These are their licences, copied word for word from the versions used.
`

// builtInLicences puts together every licence file of Go and of each module
// that ends up in the program: those at the top of the module and those beside
// the packages used, up to the top.
func builtInLicences(t *testing.T, root string) []byte {
	t.Helper()
	goList := func(goos, arch string, args ...string) string {
		cmd := exec.Command("go", args...)
		cmd.Dir = root
		env := baseGoEnv()
		env["CGO_ENABLED"] = "0"
		env["GOOS"] = goos
		env["GOARCH"] = arch
		cmd.Env = replaceEnv(os.Environ(), env)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("go %s: %v: %s", strings.Join(args, " "), err, stderr.String())
		}
		return string(out)
	}

	goRoot := strings.TrimSpace(goList(releaseTargets[0].goos, releaseTargets[0].goarch, "env", "GOROOT"))
	goVersion := strings.TrimSpace(goList(releaseTargets[0].goos, releaseTargets[0].goarch, "env", "GOVERSION"))
	type licenceFile struct{ module, name, path string }
	var files []licenceFile
	add := func(module, top, dir string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		for _, e := range entries {
			if !e.Type().IsRegular() || !licenceName.MatchString(e.Name()) || strings.HasSuffix(e.Name(), ".go") {
				continue
			}
			path := filepath.Join(dir, e.Name())
			rel, err := filepath.Rel(top, path)
			if err != nil {
				t.Fatalf("relative path of %s: %v", path, err)
			}
			if f := (licenceFile{module, filepath.ToSlash(rel), path}); !slices.Contains(files, f) {
				files = append(files, f)
			}
		}
	}

	add("Go "+strings.TrimPrefix(goVersion, "go"), goRoot, goRoot)
	const format = `{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}}{{"\t"}}{{.Dir}}{{"\t"}}{{$.Dir}}{{end}}{{end}}`
	for _, tgt := range releaseTargets {
		for line := range strings.Lines(goList(tgt.goos, tgt.goarch, "list", "-buildvcs=false", "-deps", "-f", format, "./cmd/xs")) {
			fields := strings.Split(strings.TrimSpace(line), "\t")
			if len(fields) != 3 {
				continue
			}
			module, top, dir := fields[0], fields[1], fields[2]
			for {
				add(module, top, dir)
				if dir == top {
					break
				}
				dir = filepath.Dir(dir)
			}
			if !slices.ContainsFunc(files, func(f licenceFile) bool { return f.module == module }) {
				t.Fatalf("%s has no licence file", module)
			}
		}
	}
	slices.SortStableFunc(files[1:], func(a, b licenceFile) int {
		return strings.Compare(a.module+"\x00"+a.name, b.module+"\x00"+b.name)
	})

	var out bytes.Buffer
	out.WriteString(licencesIntro)
	line := strings.Repeat("=", 72)
	for _, f := range files {
		data, err := os.ReadFile(f.path)
		if err != nil {
			t.Fatalf("read %s: %v", f.path, err)
		}
		fmt.Fprintf(&out, "\n%s\n%s: %s\n%s\n\n%s\n", line, f.module, f.name, line, bytes.TrimRight(data, "\n"))
	}
	return out.Bytes()
}

func TestThirdPartyLicences(t *testing.T) {
	root := repoRoot(t)
	path := filepath.Join(root, "THIRD_PARTY_LICENSES")
	want := builtInLicences(t, root)
	if *updateLicences {
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("THIRD_PARTY_LICENSES does not match the modules built in; run: go test ./scripts/release -run ThirdParty -update")
	}
}
