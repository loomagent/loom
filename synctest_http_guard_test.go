package loom_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestSynctestPackagesRunParallelHTTPTestsInBubbles enforces that any test
// package using testing/synctest runs all of its parallel in-memory HTTP tests
// inside synctest bubbles.
//
// In Go 1.27, WaitGroup.Wait calls internal/synctest.IsAssociated on the
// counter==0 fast path without guarding with synctest.IsInBubble(). When a
// parallel synctest bubble populates a process-global [sync.WaitGroup] cache
// (such as openai-go/v4's internal JSON typeEncoder cache) concurrently with a
// non-bubble parallel test, the non-bubble goroutine dereferences a nil bubble
// pointer and crashes with SIGSEGV.
func TestSynctestPackagesRunParallelHTTPTestsInBubbles(t *testing.T) {
	t.Parallel()

	dirs := collectTestPackageDirs(t, ".")
	for _, dir := range dirs {
		checkPackageSynctestHTTP(t, dir)
	}
}

func collectTestPackageDirs(t *testing.T, root string) []string {
	t.Helper()

	seen := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "testdata" || name == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), "_test.go") {
			seen[filepath.Dir(path)] = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk test packages: %v", err)
	}
	dirs := make([]string, 0, len(seen))
	for dir := range seen {
		dirs = append(dirs, dir)
	}
	slices.Sort(dirs)
	return dirs
}

func checkPackageSynctestHTTP(t *testing.T, dir string) {
	t.Helper()

	fset := token.NewFileSet()
	entries, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil {
		t.Fatalf("glob %s: %v", dir, err)
	}
	files, usesSynctestPkg := parseTestFiles(t, fset, entries)
	if !usesSynctestPkg {
		return
	}

	funcBodies := collectFuncBodies(files)
	bubbleHelpers := propagateHelperSet(funcBodies, func(body *ast.BlockStmt) bool {
		return astCallsSelector(body, "synctest", "Test")
	})
	httpHelpers := propagateHelperSet(funcBodies, func(body *ast.BlockStmt) bool {
		return astCallsSelector(body, "httptest", "NewTestServer")
	})
	// Helpers that open their own synctest.Test bubble already isolate their HTTP calls.
	for name := range bubbleHelpers {
		delete(httpHelpers, name)
	}

	for _, file := range files {
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv != nil || fd.Body == nil || !strings.HasPrefix(fd.Name.Name, "Test") {
				continue
			}
			if !astCallsSelector(fd.Body, "t", "Parallel") {
				continue
			}
			assertLeafBlocksInSynctest(t, fset, fd.Name.Name, fd.Body, httpHelpers)
		}
	}
}

func parseTestFiles(t *testing.T, fset *token.FileSet, paths []string) ([]*ast.File, bool) {
	t.Helper()

	files := make([]*ast.File, 0, len(paths))
	usesSynctest := false
	for _, p := range paths {
		parsed, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", p, err)
		}
		for _, imp := range parsed.Imports {
			if imp.Path.Value == `"testing/synctest"` {
				usesSynctest = true
			}
		}
		files = append(files, parsed)
	}
	return files, usesSynctest
}

func collectFuncBodies(files []*ast.File) map[string]*ast.BlockStmt {
	bodies := map[string]*ast.BlockStmt{}
	for _, file := range files {
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv != nil || fd.Body == nil {
				continue
			}
			bodies[fd.Name.Name] = fd.Body
		}
	}
	return bodies
}

func propagateHelperSet(bodies map[string]*ast.BlockStmt, direct func(*ast.BlockStmt) bool) map[string]bool {
	set := map[string]bool{}
	for name, body := range bodies {
		if !strings.HasPrefix(name, "Test") && direct(body) {
			set[name] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for name, body := range bodies {
			if set[name] || strings.HasPrefix(name, "Test") {
				continue
			}
			if astCallsAnyIdent(body, set) {
				set[name] = true
				changed = true
			}
		}
	}
	return set
}

func assertLeafBlocksInSynctest(t *testing.T, fset *token.FileSet, testName string, blk *ast.BlockStmt, httpHelpers map[string]bool) {
	t.Helper()

	subtests := findDirectSubtests(blk)
	if len(subtests) > 0 {
		for _, sub := range subtests {
			assertLeafBlocksInSynctest(t, fset, testName, sub, httpHelpers)
		}
		return
	}
	if !astCallsSelector(blk, "httptest", "NewTestServer") && !astCallsAnyIdent(blk, httpHelpers) {
		return
	}
	if !astCallsSelector(blk, "synctest", "Test") {
		pos := fset.Position(blk.Pos())
		t.Errorf("%s (%s:%d): parallel HTTP test in a synctest package must run inside synctest.Test", testName, pos.Filename, pos.Line)
	}
}

func findDirectSubtests(blk *ast.BlockStmt) []*ast.BlockStmt {
	var subtests []*ast.BlockStmt
	ast.Inspect(blk, func(n ast.Node) bool {
		ce, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := ce.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Run" || len(ce.Args) != 2 {
			return true
		}
		if id, idOk := sel.X.(*ast.Ident); !idOk || id.Name != "t" {
			return true
		}
		fl, ok := ce.Args[1].(*ast.FuncLit)
		if !ok || fl.Body == nil {
			return true
		}
		subtests = append(subtests, fl.Body)
		return false
	})
	return subtests
}

func astCallsSelector(node ast.Node, pkg, fn string) bool {
	found := false
	ast.Inspect(node, func(n ast.Node) bool {
		if found {
			return false
		}
		ce, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := ce.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != fn {
			return true
		}
		if id, idOk := sel.X.(*ast.Ident); idOk && id.Name == pkg {
			found = true
			return false
		}
		return true
	})
	return found
}

func astCallsAnyIdent(node ast.Node, names map[string]bool) bool {
	found := false
	ast.Inspect(node, func(n ast.Node) bool {
		if found {
			return false
		}
		ce, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if id, idOk := ce.Fun.(*ast.Ident); idOk && names[id.Name] {
			found = true
			return false
		}
		return true
	})
	return found
}
