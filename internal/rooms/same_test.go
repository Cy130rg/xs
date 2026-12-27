package rooms

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeFileInfo struct {
	name string
	id   int
}

func (f fakeFileInfo) Name() string       { return f.name }
func (f fakeFileInfo) Size() int64        { return 0 }
func (f fakeFileInfo) Mode() fs.FileMode  { return fs.ModeDir | 0o700 }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return true }
func (f fakeFileInfo) Sys() any           { return f.id }

type fakeDisk struct {
	ignoresCase bool
	dirs        map[string]int
	lstatErr    map[string]error
	caseErr     map[string]error
}

func (d *fakeDisk) Lstat(path string) (os.FileInfo, error) {
	if err, ok := d.lstatErr[path]; ok {
		return nil, err
	}
	if id, ok := d.dirs[path]; ok {
		return fakeFileInfo{name: filepath.Base(path), id: id}, nil
	}
	return nil, os.ErrNotExist
}

func (d *fakeDisk) SameFile(a, b os.FileInfo) bool {
	fa, okA := a.(fakeFileInfo)
	fb, okB := b.(fakeFileInfo)
	return okA && okB && fa.id == fb.id
}

func (d *fakeDisk) IgnoresCase(path string) (bool, error) {
	if err, ok := d.caseErr[path]; ok {
		return false, err
	}
	return d.ignoresCase, nil
}

func TestBelow(t *testing.T) {
	const (
		cafeNFC = "/a/caf\u00e9"
		cafeNFD = "/a/cafe\u0301"
	)

	// Disk that ignores case: Private/private share inode 3; café NFC/NFD share inode 6.
	// /a/gone exists nowhere (parent /a exists); /a/sub and /a/Sub both missing.
	ci := &fakeDisk{
		ignoresCase: true,
		dirs: map[string]int{
			"/":          1,
			"/a":         2,
			"/a/Private": 3,
			"/a/private": 3,
			"/a/b":       4,
			"/a/bc":      5,
			cafeNFC:      6,
			cafeNFD:      6,
			"/a/onlyone": 7,
		},
		lstatErr: map[string]error{
			"/a/noperm": os.ErrPermission,
			"/a/NoPerm": os.ErrPermission,
		},
	}

	// Disk that distinguishes case: Private/private have distinct inodes.
	cs := &fakeDisk{
		ignoresCase: false,
		dirs: map[string]int{
			"/":          1,
			"/a":         2,
			"/a/Private": 3,
			"/a/private": 4,
			"/a/b":       5,
			"/a/bc":      6,
			cafeNFC:      7,
			cafeNFD:      8,
			"/a/onlyone": 9,
		},
		lstatErr: map[string]error{
			"/a/noperm": os.ErrPermission,
			"/a/NoPerm": os.ErrPermission,
		},
	}

	// Disk where pathconf fails on /a (for deleted-folder case-sensitivity check).
	ciCaseErr := &fakeDisk{
		ignoresCase: true,
		dirs: map[string]int{
			"/":  1,
			"/a": 2,
		},
		caseErr: map[string]error{
			"/a": os.ErrPermission,
		},
	}

	tests := []struct {
		name     string
		disk     Disk
		path     string
		ancestor string
		want     bool
		wantErr  bool
		errBoth  bool
	}{
		// Case-insensitive disk.
		{"ci_same_spelling", ci, "/a/Private", "/a/Private", true, false, false},
		{"ci_other_spelling", ci, "/a/private", "/a/Private", true, false, false},
		{"ci_below_other_spelling", ci, "/a/private/x/y", "/a/Private", true, false, false},
		{"ci_prefix_not_below", ci, "/a/bc", "/a/b", false, false, false},
		{"ci_prefix_upper_not_below", ci, "/a/BC", "/a/b", false, false, false},
		{"ci_one_missing_path", ci, "/a/missing", "/a/onlyone", false, false, false},
		{"ci_one_missing_ancestor", ci, "/a/onlyone", "/a/missing", false, false, false},
		{"ci_both_missing_same_name", ci, "/a/gone", "/a/Gone", true, false, false},
		{"ci_both_missing_below", ci, "/a/gone/x", "/a/Gone", true, false, false},
		{"ci_parent_missing_same_case", ci, "/a/missing/private", "/a/missing/Private", true, false, false},
		{"ci_parent_missing_diff_case", ci, "/a/Sub/private", "/a/sub/Private", true, false, false},
		{"ci_no_perm_equal_fold", ci, "/a/noperm", "/a/NoPerm", false, true, true},
		{"ci_no_perm_below_equal_fold", ci, "/a/noperm/x", "/a/NoPerm", false, true, true},
		{"ci_no_perm_diff_name", ci, "/a/noperm", "/a/Private", false, false, false},
		{"ci_pathconf_err_deleted_equal_fold", ciCaseErr, "/a/gone", "/a/Gone", false, true, true},
		{"ci_pathconf_err_deleted_diff_name", ciCaseErr, "/a/gone", "/a/other", false, false, false},
		{"ci_root_self", ci, "/", "/", true, false, false},
		{"ci_root_child", ci, "/a", "/", true, false, false},
		{"ci_root_deep", ci, "/a/b", "/", true, false, false},
		{"ci_root_not_below_child", ci, "/", "/a", false, false, false},
		{"ci_nfc_nfd_existing", ci, cafeNFD, cafeNFC, true, false, false},
		{"ci_nfc_nfd_deleted_gap", ci, "/a/gone/caf\u00e9", "/a/gone/cafe\u0301", false, false, false},
		{"ci_uncleaned_paths", ci, "/a/private//x/..", "/a/Private/", true, false, false},

		// Case-sensitive disk.
		{"cs_same_spelling", cs, "/a/Private", "/a/Private", true, false, false},
		{"cs_other_spelling", cs, "/a/private", "/a/Private", false, false, false},
		{"cs_below_other_spelling", cs, "/a/private/x/y", "/a/Private", false, false, false},
		{"cs_prefix_not_below", cs, "/a/bc", "/a/b", false, false, false},
		{"cs_one_missing_path", cs, "/a/missing", "/a/onlyone", false, false, false},
		{"cs_one_missing_ancestor", cs, "/a/onlyone", "/a/missing", false, false, false},
		{"cs_both_missing_diff_case", cs, "/a/gone", "/a/Gone", false, false, false},
		{"cs_parent_missing_diff_case", cs, "/a/Sub/private", "/a/sub/Private", false, false, false},
		{"cs_no_perm_equal_fold", cs, "/a/noperm", "/a/NoPerm", false, true, true},
		{"cs_no_perm_diff_name", cs, "/a/noperm", "/a/Private", false, false, false},
		{"cs_root_self", cs, "/", "/", true, false, false},
		{"cs_root_child", cs, "/a", "/", true, false, false},
		{"cs_root_not_below_child", cs, "/", "/a", false, false, false},
		{"cs_nfc_nfd_existing", cs, cafeNFD, cafeNFC, false, false, false},

		// Nil disk (non-darwin default behavior).
		{"nil_same_spelling", nil, "/a/Private", "/a/Private", true, false, false},
		{"nil_below_same_spelling", nil, "/a/Private/x", "/a/Private", true, false, false},
		{"nil_other_spelling", nil, "/a/private", "/a/Private", false, false, false},
		{"nil_root_child", nil, "/a/b", "/", true, false, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			restore := UseDisk(tc.disk)
			defer restore()

			got, err := Below(tc.path, tc.ancestor)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("Below(%q, %q) err = nil, want error", tc.path, tc.ancestor)
				}
				if tc.errBoth {
					wantPath := filepath.Clean(tc.path)
					wantAnc := filepath.Clean(tc.ancestor)
					if !strings.Contains(err.Error(), wantPath) || !strings.Contains(err.Error(), wantAnc) {
						t.Errorf("Below(%q, %q) err = %q, want both paths named", tc.path, tc.ancestor, err.Error())
					}
				}
				if got {
					t.Errorf("Below(%q, %q) returned true alongside error %v", tc.path, tc.ancestor, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Below(%q, %q) unexpected err = %v", tc.path, tc.ancestor, err)
			}
			if got != tc.want {
				t.Errorf("Below(%q, %q) = %v, want %v", tc.path, tc.ancestor, got, tc.want)
			}
		})
	}
}

func TestSame(t *testing.T) {
	ci := &fakeDisk{
		ignoresCase: true,
		dirs: map[string]int{
			"/":          1,
			"/a":         2,
			"/a/Private": 3,
			"/a/private": 3,
		},
		lstatErr: map[string]error{
			"/a/noperm": os.ErrPermission,
			"/a/NoPerm": os.ErrPermission,
		},
	}
	cs := &fakeDisk{
		ignoresCase: false,
		dirs: map[string]int{
			"/":          1,
			"/a":         2,
			"/a/Private": 3,
			"/a/private": 4,
		},
	}

	tests := []struct {
		name    string
		disk    Disk
		a, b    string
		want    bool
		wantErr bool
	}{
		{"ci_same_spelling", ci, "/a/Private", "/a/Private", true, false},
		{"ci_other_spelling", ci, "/a/private", "/a/Private", true, false},
		{"ci_child_vs_parent", ci, "/a/private/sub", "/a/Private", false, false},
		{"ci_uncleaned_equivalent", ci, "/a/Private//x/..", "/a/Private/", true, false},
		{"ci_bare_equal", ci, "acme/widget", "acme/widget", true, false},
		{"ci_bare_unequal", ci, "acme/widget", "acme/Widget", false, false},
		{"ci_empty", ci, "", "/a/Private", false, false},
		{"ci_both_empty", ci, "", "", false, false},
		{"ci_no_perm_equal_fold", ci, "/a/noperm", "/a/NoPerm", false, true},
		{"cs_other_spelling", cs, "/a/private", "/a/Private", false, false},
		{"cs_same_spelling", cs, "/a/Private", "/a/Private", true, false},
		{"nil_other_spelling", nil, "/a/private", "/a/Private", false, false},
		{"nil_same_spelling", nil, "/a/Private", "/a/Private", true, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			restore := UseDisk(tc.disk)
			defer restore()

			got, err := Same(tc.a, tc.b)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("Same(%q, %q) err = nil, want error", tc.a, tc.b)
				}
				if !strings.Contains(err.Error(), tc.a) || !strings.Contains(err.Error(), tc.b) {
					t.Errorf("Same(%q, %q) err = %q, want both paths named", tc.a, tc.b, err.Error())
				}
				if got {
					t.Errorf("Same(%q, %q) returned true alongside error %v", tc.a, tc.b, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Same(%q, %q) unexpected err = %v", tc.a, tc.b, err)
			}
			if got != tc.want {
				t.Errorf("Same(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}
