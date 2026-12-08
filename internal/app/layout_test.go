package app

import (
	"errors"
	"go/build"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// modulePath is the module the layout rules are about.
const modulePath = "github.com/OneBusAway/vehicle-positions"

// layoutPackage is one package of the module and the module's packages it
// imports, as paths relative to the module root such as internal/store.
type layoutPackage struct {
	path string
	// files are its non-test Go files, imports what they import, and
	// testImports what its _test.go files import, in the package and out.
	files       []string
	imports     []string
	testImports []string
}

// allImports is what the package's files and its tests import.
func (p *layoutPackage) allImports() []string {
	return append(slices.Clone(p.imports), p.testImports...)
}

// readLayout reads every package of the module under repoRoot, skipping the
// directories go itself skips and nested modules, as parseModule does.
func readLayout(t *testing.T) map[string]*layoutPackage {
	t.Helper()
	pkgs := make(map[string]*layoutPackage)
	err := filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		if path != repoRoot {
			name := d.Name()
			if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata" {
				return filepath.SkipDir
			}
			if _, statErr := os.Stat(filepath.Join(path, "go.mod")); statErr == nil {
				return filepath.SkipDir
			}
		}
		bp, importErr := build.ImportDir(path, 0)
		var noGo *build.NoGoError
		if errors.As(importErr, &noGo) {
			return nil
		}
		if importErr != nil {
			return importErr
		}
		rel, relErr := filepath.Rel(repoRoot, path)
		if relErr != nil {
			return relErr
		}
		pkgs[filepath.ToSlash(rel)] = &layoutPackage{
			path:        filepath.ToSlash(rel),
			files:       bp.GoFiles,
			imports:     moduleImports(bp.Imports),
			testImports: moduleImports(append(slices.Clone(bp.TestImports), bp.XTestImports...)),
		}
		return nil
	})
	require.NoError(t, err)
	require.Contains(t, pkgs, "internal/app", "the walk root is wrong")
	return pkgs
}

// moduleImports keeps the module's own packages of imports, relative to the
// module root.
func moduleImports(imports []string) []string {
	var own []string
	for _, imp := range imports {
		if rel, ok := strings.CutPrefix(imp, modulePath+"/"); ok {
			own = append(own, rel)
		}
	}
	return own
}

// within reports whether path is dir or a package under it.
func within(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, dir+"/")
}

// isTestHelper reports whether path is a package of test support that tests
// share, such as internal/store/storetest.
func isTestHelper(path string) bool {
	return strings.HasPrefix(path, "internal/") && strings.HasSuffix(path, "test")
}

// storeUsers are the packages that may import internal/store: the wiring, the
// two HTTP surfaces, sign-in and the pruners, and the test helpers they
// share. The others keep to their own records and declare the small store
// interface they need, which the store implements. cmd/backtest is wiring of
// its own: a command that opens the store to read ended trips for a replay.
var storeUsers = []string{
	"internal/app", "internal/api", "internal/admin", "internal/auth", "internal/retention",
	"internal/api/apitest", "internal/admin/admintest", "internal/auth/authtest",
	"cmd/backtest",
}

// TestPackageLayout checks the module's imports against the rules of #835
// (docs: ARCHITECTURE.md §4.3). A failure names the import that breaks a rule;
// the fix is to move the code to the package the rule allows, or to declare
// an interface where the importing package needs one, not to loosen the rule.
func TestPackageLayout(t *testing.T) {
	pkgs := readLayout(t)
	paths := make([]string, 0, len(pkgs))
	for path := range pkgs {
		paths = append(paths, path)
	}
	slices.Sort(paths)

	t.Run("rule 1: cmd/server is one file that calls app", func(t *testing.T) {
		server := pkgs["cmd/server"]
		require.NotNil(t, server, "cmd/server is missing")
		if len(server.files) != 1 {
			t.Errorf("cmd/server has %d Go files %v; it is one file that calls app.Main", len(server.files), server.files)
		}
		if !slices.Equal(server.imports, []string{"internal/app"}) {
			t.Errorf("cmd/server imports %v from the module; it imports internal/app and nothing else", server.imports)
		}
	})

	t.Run("rule 1: only cmd/server imports app", func(t *testing.T) {
		for _, path := range paths {
			if path == "cmd/server" || path == "internal/app" {
				continue
			}
			if slices.Contains(pkgs[path].allImports(), "internal/app") {
				t.Errorf("%s imports internal/app: app wires the server together and nothing but cmd/server may import it; move what %s needs into the package that owns it", path, path)
			}
		}
	})

	t.Run("rule 2: a domain package never imports store", func(t *testing.T) {
		for _, path := range paths {
			if within(path, "internal/store") || slices.Contains(storeUsers, path) {
				continue
			}
			for _, imp := range pkgs[path].allImports() {
				if within(imp, "internal/store") {
					t.Errorf("%s imports %s: a domain package declares the small store interface it needs, and internal/store implements it", path, imp)
				}
			}
		}
	})

	t.Run("rule 3: only store uses the generated db code", func(t *testing.T) {
		for _, path := range paths {
			if within(path, "internal/store") {
				continue
			}
			if slices.Contains(pkgs[path].allImports(), "internal/store/db") {
				t.Errorf("%s imports internal/store/db: only internal/store uses the sqlc code; add a Store method for the query", path)
			}
		}
	})

	t.Run("rule 4: model and config import nothing from the module", func(t *testing.T) {
		for _, path := range []string{"internal/model", "internal/config"} {
			require.Contains(t, pkgs, path)
			for _, imp := range pkgs[path].allImports() {
				t.Errorf("%s imports %s: %s is a leaf every package may import, so it imports nothing from the module", path, imp, path)
			}
		}
	})

	t.Run("rule 5: api never imports admin", func(t *testing.T) {
		for _, path := range paths {
			if !within(path, "internal/api") {
				continue
			}
			for _, imp := range pkgs[path].allImports() {
				if within(imp, "internal/admin") {
					t.Errorf("%s imports %s: the admin website may use the API, never the reverse", path, imp)
				}
			}
		}
	})

	t.Run("nothing imports a command", func(t *testing.T) {
		for _, path := range paths {
			for _, imp := range pkgs[path].allImports() {
				if within(imp, "cmd") {
					t.Errorf("%s imports %s: a command is a main package, and what it shares belongs in internal/", path, imp)
				}
			}
		}
	})

	t.Run("only tests import the test helpers", func(t *testing.T) {
		for _, path := range paths {
			if isTestHelper(path) {
				continue
			}
			for _, imp := range pkgs[path].imports {
				if isTestHelper(imp) {
					t.Errorf("%s imports %s outside its tests: a test helper is for tests, and the server binary must not link one", path, imp)
				}
			}
		}
	})
}
