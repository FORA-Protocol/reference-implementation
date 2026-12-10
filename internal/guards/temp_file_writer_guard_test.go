// Guard: test code writes a test's files through the testfile package alone.
//
// testfile.Write takes a name and the bytes, writes them to a file in a
// directory the test removes at its end, and returns the path. testfile.Dir
// does the same for several files that must share one directory, and Write
// calls Dir. Test packages had their own copies of Write, which the
// duplication gate did not report. This guard refuses the shape of those
// copies: a function in test code whose body calls a TempDir() method and
// os.WriteFile. Test code is what testCodeFiles finds, the files no
// production build compiles, and every function in it is held to the guard,
// whatever its name, testfile's own included. That check reads function
// declarations only: a function literal is seen as part of the function
// declaration it sits in, and one assigned to a package-level variable is not
// seen. A copy split across two functions, one calling TempDir() and the
// other os.WriteFile, is not seen either.
//
// The guard also counts every os.WriteFile call in testfile's files, function
// literals included, and fails unless there is exactly one, so testfile
// cannot grow a second write of its own.
package guards

import (
	"go/ast"
	"maps"
	"path/filepath"
	"slices"
	"testing"
)

// testfileDir is the package test code writes a test's files through.
const testfileDir = "internal/testutil/testfile"

// osWriteFileCalls counts the os.WriteFile calls in f.
func osWriteFileCalls(f *ast.File) int {
	osName, importsOS := localNameFor(f, "os")
	if !importsOS {
		return 0
	}
	return countLocalSelectorCalls(f, osName, "WriteFile")
}

// tempFileWriters returns the name of every function declared in f whose body
// calls a TempDir() method and os.WriteFile. A method is named Type.Method.
func tempFileWriters(f *ast.File) []string {
	osName, importsOS := localNameFor(f, "os")
	if !importsOS {
		return nil
	}
	var names []string
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		if callsTempDir(fn.Body, osName) && countLocalSelectorCalls(fn.Body, osName, "WriteFile") > 0 {
			names = append(names, funcDeclName(fn))
		}
	}
	return names
}

// callsTempDir reports whether body calls TempDir() with no arguments as a
// method of anything, testing.TB's and os's alike, or as a bare name when os
// is dot-imported.
func callsTempDir(body *ast.BlockStmt, osName string) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		call, isCall := n.(*ast.CallExpr)
		if !isCall || len(call.Args) != 0 {
			return !found
		}
		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			found = found || fun.Sel.Name == "TempDir"
		case *ast.Ident:
			found = found || (osName == "." && fun.Name == "TempDir")
		}
		return !found
	})
	return found
}

// funcDeclName names fn as Name, or Type.Name for a method.
func funcDeclName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	typ := fn.Recv.List[0].Type
	if star, isStar := typ.(*ast.StarExpr); isStar {
		typ = star.X
	}
	if generic, isGeneric := typ.(*ast.IndexExpr); isGeneric {
		typ = generic.X
	}
	if id, isIdent := typ.(*ast.Ident); isIdent {
		return id.Name + "." + fn.Name.Name
	}
	return fn.Name.Name
}

// TestTestFilesAreWrittenThroughTestfile fails for every function in test
// code that writes a file under a TempDir() itself, and unless testfile's
// files hold exactly one os.WriteFile call.
func TestTestFilesAreWrittenThroughTestfile(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(repoRoot(t))
	if err != nil {
		t.Fatalf("resolve the repository root: %v", err)
	}
	kinds := testCodeFiles(t, root)
	writes := 0
	for _, rel := range slices.Sorted(maps.Keys(kinds)) {
		f := parseGoFile(t, root, rel)
		if filepath.Dir(rel) == testfileDir {
			writes += osWriteFileCalls(f)
		}
		for _, name := range tempFileWriters(f) {
			t.Errorf("%s: %s calls TempDir() and os.WriteFile; write the file with testfile.Write(tb, name, data), "+
				"or files that share a directory with testfile.Dir(tb, files), from %s instead",
				rel, name, testfileDir)
		}
	}
	if writes != 1 {
		t.Errorf("%s calls os.WriteFile %d times, want exactly once: its writers share one write", testfileDir, writes)
	}
}

// TestMeta_TempFileWriterDetectorSeesEveryForm feeds the detector each form it
// must refuse, and the forms it must not, so a detector that stops matching a
// form fails here rather than reporting a clean tree.
func TestMeta_TempFileWriterDetectorSeesEveryForm(t *testing.T) {
	t.Parallel()
	const write = "\tp := filepath.Join(t.TempDir(), \"f\")\n\t_ = os.WriteFile(p, nil, 0o600)\n"
	const imports = "package p\nimport (\n\t\"os\"\n\t\"path/filepath\"\n\t\"testing\"\n)\n"
	cases := []struct {
		name, src string
		want      []string
	}{
		{"helper", imports + "func writeTemp(t *testing.T) {\n" + write + "}\n", []string{"writeTemp"}},
		{"method", imports + "type w struct{}\nfunc (*w) put(t *testing.T) {\n" + write + "}\n", []string{"w.put"}},
		{
			"aliased os", "package p\nimport (\n\tstd \"os\"\n\t\"testing\"\n)\n" +
				"func put(t testing.TB) { _ = std.WriteFile(t.TempDir()+\"/f\", nil, 0o600) }\n",
			[]string{"put"},
		},
		{
			"os.TempDir", "package p\nimport \"os\"\n" +
				"func put() { _ = os.WriteFile(os.TempDir()+\"/f\", nil, 0o600) }\n",
			[]string{"put"},
		},
		{
			"dot-imported os", "package p\nimport . \"os\"\n" +
				"func put() { _ = WriteFile(TempDir()+\"/f\", nil, 0o600) }\n",
			[]string{"put"},
		},
		{
			"inside a function literal", imports + "func put(t *testing.T) func() {\n" +
				"\treturn func() {\n" + write + "\t}\n}\n",
			[]string{"put"},
		},
		{"test function", imports + "func TestPut(t *testing.T) {\n" + write + "}\n", []string{"TestPut"}},
		{
			"benchmark function",
			imports + "func BenchmarkPut(b *testing.B) {\n\tt := b\n" + write + "}\n",
			[]string{"BenchmarkPut"},
		},
		{"example function", imports + "func ExamplePut() {\n\tvar t *testing.T\n" + write + "}\n", []string{"ExamplePut"}},
		{
			"subtest",
			imports + "func TestPut(t *testing.T) {\n\tt.Run(\"s\", func(t *testing.T) {\n" + write + "\t})\n}\n",
			[]string{"TestPut"},
		},
		{"TempDir alone", imports + "func dir(t *testing.T) string { return t.TempDir() }\n", nil},
		{"WriteFile alone", imports + "func put(p string) { _ = os.WriteFile(p, nil, 0o600) }\n", nil},
		{"no os import", "package p\nimport \"testing\"\nfunc d(t *testing.T) { _ = t.TempDir() }\n", nil},
	}
	for _, c := range cases {
		if got := tempFileWriters(parseSnippet(t, c.src)); !slices.Equal(got, c.want) {
			t.Errorf("%s: detector found %v, want %v", c.name, got, c.want)
		}
	}
}

// TestMeta_WriteFileCounterCountsEveryCall feeds the os.WriteFile counter the
// forms it must count, so a counter that stops seeing one fails here rather
// than letting testfile hold a second write.
func TestMeta_WriteFileCounterCountsEveryCall(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, src string
		want      int
	}{
		{"two functions", "package p\nimport \"os\"\nfunc a() { _ = os.WriteFile(\"a\", nil, 0o600) }\n" +
			"func b() { _ = os.WriteFile(\"b\", nil, 0o600) }\n", 2},
		{"aliased os", "package p\nimport std \"os\"\nfunc a() { _ = std.WriteFile(\"a\", nil, 0o600) }\n", 1},
		{"in a function literal", "package p\nimport \"os\"\nvar w = func() { _ = os.WriteFile(\"a\", nil, 0o600) }\n", 1},
		{"no os import", "package p\nfunc a() {}\n", 0},
	}
	for _, c := range cases {
		if got := osWriteFileCalls(parseSnippet(t, c.src)); got != c.want {
			t.Errorf("%s: counter found %d, want %d", c.name, got, c.want)
		}
	}
}
