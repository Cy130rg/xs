package core

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func checkCoreImports(filename string, src any) error {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filename, src, parser.ImportsOnly)
	if err != nil {
		return fmt.Errorf("parse %s: %w", filename, err)
	}
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			return fmt.Errorf("%s: unquote import %s: %w", filename, imp.Path.Value, err)
		}
		first, _, _ := strings.Cut(path, "/")
		if strings.ContainsRune(first, '.') || first == "xs" {
			return fmt.Errorf("%s: non-stdlib import %q is forbidden in internal/core", filename, path)
		}
		for _, banned := range []string{"os", "net", "database/sql"} {
			if path == banned || strings.HasPrefix(path, banned+"/") {
				return fmt.Errorf("%s: import %q is forbidden in internal/core", filename, path)
			}
		}
	}
	return nil
}

func TestCoreImports(t *testing.T) {
	entries, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob *.go: %v", err)
	}
	checked := 0
	for _, name := range entries {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		if err := checkCoreImports(name, nil); err != nil {
			t.Errorf("core import violation: %v", err)
		}
	}
	if checked == 0 {
		t.Fatal("expected at least one non-test .go file in internal/core")
	}

	// Verify the checker refuses forbidden imports.
	cases := []struct {
		name string
		src  string
	}{
		{"os", "package core\nimport \"os\"\n"},
		{"os/exec", "package core\nimport \"os/exec\"\n"},
		{"net", "package core\nimport \"net\"\n"},
		{"database/sql", "package core\nimport \"database/sql\"\n"},
		{"external", "package core\nimport _ \"modernc.org/sqlite\"\n"},
	}
	for _, tc := range cases {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			if err := checkCoreImports(tc.name+".go", tc.src); err == nil {
				t.Errorf("expected checkCoreImports to reject %q", tc.name)
			}
		})
	}
}

var restrictedOSFuncs = map[string]bool{
	"Create":     true,
	"CreateTemp": true,
	"OpenFile":   true,
	"WriteFile":  true,
	"Mkdir":      true,
	"MkdirAll":   true,
	"MkdirTemp":  true,
}

func checkOneImporter(relPath, filePath string, src any) error {
	rel := filepath.ToSlash(relPath)
	pkgDir := filepath.ToSlash(filepath.Dir(rel))

	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filePath, src, 0)
	if err != nil {
		return fmt.Errorf("parse %s: %w", rel, err)
	}

	osAliases := map[string]bool{}
	osDotImported := false
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			return fmt.Errorf("%s: unquote import %s: %w", rel, imp.Path.Value, err)
		}
		if (path == "modernc.org/sqlite" || strings.HasPrefix(path, "modernc.org/sqlite/")) && pkgDir != "internal/index" {
			return fmt.Errorf("%s: only internal/index may import %q", rel, path)
		}
		if (path == "github.com/klauspost/compress" || strings.HasPrefix(path, "github.com/klauspost/compress/")) && pkgDir != "internal/raw" {
			return fmt.Errorf("%s: only internal/raw may import %q", rel, path)
		}
		if path == "os" {
			name := "os"
			if imp.Name != nil {
				name = imp.Name.Name
			}
			if name == "." {
				osDotImported = true
			} else if name != "_" {
				osAliases[name] = true
			}
		}
	}

	allowFileCreate := pkgDir == "internal/fsx" || pkgDir == "internal/testkit" || pkgDir == "internal/index"
	if !allowFileCreate && (len(osAliases) > 0 || osDotImported) {
		var found string
		ast.Inspect(f, func(n ast.Node) bool {
			if found != "" {
				return false
			}
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch fn := call.Fun.(type) {
			case *ast.SelectorExpr:
				ident, ok := fn.X.(*ast.Ident)
				if ok && osAliases[ident.Name] && restrictedOSFuncs[fn.Sel.Name] {
					found = fmt.Sprintf("%s.%s", ident.Name, fn.Sel.Name)
					return false
				}
			case *ast.Ident:
				if osDotImported && restrictedOSFuncs[fn.Name] {
					found = "os." + fn.Name
					return false
				}
			}
			return true
		})
		if found != "" {
			return fmt.Errorf("%s: direct call to %s is only allowed in internal/fsx (exceptions: tests, internal/testkit, internal/index)", rel, found)
		}
	}

	return nil
}

func TestOneImporter(t *testing.T) {
	root := filepath.Join("..", "..")
	checked := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		checked++
		if err := checkOneImporter(rel, path, nil); err != nil {
			t.Errorf("one-importer violation: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk repo: %v", err)
	}
	if checked == 0 {
		t.Fatal("expected at least one non-test .go file in repository")
	}

	// Verify the checker refuses violations for each rule, including aliased imports.
	cases := []struct {
		name string
		rel  string
		src  string
	}{
		{"sqlite_outside_index", "internal/search/bad.go", "package search\nimport _ \"modernc.org/sqlite\"\n"},
		{"zstd_outside_raw", "internal/collect/bad.go", "package collect\nimport _ \"github.com/klauspost/compress/zstd\"\n"},
		{"os_create_outside_fsx", "internal/lock/bad.go", "package lock\nimport \"os\"\nfunc f(){ _, _ = os.Create(\"x\") }\n"},
		{"os_createtemp_outside_fsx", "internal/lock/bad.go", "package lock\nimport \"os\"\nfunc f(){ _, _ = os.CreateTemp(\"\", \"x\") }\n"},
		{"os_mkdirtemp_outside_fsx", "internal/lock/bad.go", "package lock\nimport \"os\"\nfunc f(){ _, _ = os.MkdirTemp(\"\", \"x\") }\n"},
		{"dot_import_os_create", "internal/lock/bad.go", "package lock\nimport . \"os\"\nfunc f(){ _, _ = Create(\"x\") }\n"},
		{"aliased_os_writefile", "internal/config/bad.go", "package config\nimport o \"os\"\nfunc f(){ _ = o.WriteFile(\"x\", nil, 0o600) }\n"},
	}
	for _, tc := range cases {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			if err := checkOneImporter(tc.rel, tc.rel, tc.src); err == nil {
				t.Errorf("expected checkOneImporter to reject %s", tc.rel)
			}
		})
	}
}
