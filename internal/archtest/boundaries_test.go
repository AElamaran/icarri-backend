package archtest

import (
	"bufio"
	"errors"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// TestModuleBoundaries parses the imports of every Go file in the backend
// module, tests included, and applies Check to each import inside the module.
func TestModuleBoundaries(t *testing.T) {
	root, modPath := moduleRoot(t)

	checked := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") ||
				name == "testdata" || name == "vendor" || name == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}

		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		relFile, _ := filepath.Rel(root, path)
		fromDir := filepath.ToSlash(filepath.Dir(relFile))
		for _, imp := range f.Imports {
			importPath, _ := strconv.Unquote(imp.Path.Value)
			to, ok := strings.CutPrefix(importPath, modPath+"/")
			if !ok {
				continue
			}
			checked++
			// Test files may use in-memory test helpers (packages named *test) of any module.
			if strings.HasSuffix(relFile, "_test.go") && strings.HasSuffix(to, "test") {
				continue
			}
			if err := Check(fromDir, to); err != nil {
				t.Errorf("%s: %v", filepath.ToSlash(relFile), err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("checked %d in-module imports", checked)
}

// TestEveryModuleIsClassified keeps Modules and Binaries in step with the
// directories that exist: a new directory must be classified, and an entry
// for a removed module must be deleted.
func TestEveryModuleIsClassified(t *testing.T) {
	root, _ := moduleRoot(t)

	internalDirs := subdirs(t, filepath.Join(root, "internal"))
	for _, d := range internalDirs {
		if _, ok := Modules[d]; !ok {
			t.Errorf("internal/%s is not classified: add it to archtest.Modules", d)
		}
	}
	for name := range Modules {
		if !slices.Contains(internalDirs, name) {
			t.Errorf("archtest.Modules lists %q, but internal/%s does not exist", name, name)
		}
	}

	for _, d := range subdirs(t, filepath.Join(root, "cmd")) {
		if _, ok := Binaries[d]; !ok {
			t.Errorf("cmd/%s is not listed: add it to archtest.Binaries", d)
		}
	}
}

// moduleRoot walks up from the test's working directory to go.mod and
// returns that directory and the module path declared in it.
func moduleRoot(t *testing.T) (dir, modulePath string) {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		f, err := os.Open(filepath.Join(dir, "go.mod"))
		if err == nil {
			defer f.Close()
			s := bufio.NewScanner(f)
			for s.Scan() {
				if rest, ok := strings.CutPrefix(strings.TrimSpace(s.Text()), "module "); ok {
					return dir, strings.Trim(strings.TrimSpace(rest), `"`)
				}
			}
			t.Fatalf("%s has no module line", filepath.Join(dir, "go.mod"))
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above the test directory")
		}
		dir = parent
	}
}

func subdirs(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names
}
