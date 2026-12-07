package e2e_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// exclusiveTestPrefix marks top-level tests that need the cluster or the test
// process to themselves: controller restarts and rollouts, controller-wide
// settings, worker crashes, shared signing material, process globals. CI runs
// them on their own cluster with -run '^TestExclusive' and runs every other
// test with -skip '^TestExclusive', so the name is the only place a test's
// shard is decided. See "Suite partition" in README.md.
const exclusiveTestPrefix = "TestExclusive"

// exclusiveFilePrefix names the only files that may hold exclusive tests, so
// the directory listing shows the partition.
const exclusiveFilePrefix = "exclusive_"

func TestSuitePartition(t *testing.T) {
	t.Parallel()
	t.Run("Given the e2e test files, when their top-level tests are classified, assert that each is either exclusive or parallel", func(t *testing.T) {
		files, err := filepath.Glob("*_test.go")
		require.NoError(t, err)
		require.NotEmpty(t, files, "the guard must inspect the suite's own sources")
		var violations []string
		for _, file := range files {
			found, err := partitionViolations(file, nil)
			require.NoError(t, err)
			violations = append(violations, found...)
		}
		require.Empty(t, violations, "tests are in the wrong CI shard:\n%s", strings.Join(violations, "\n"))
	})

	for _, scenario := range []struct {
		name   string
		file   string
		source string
		want   string
	}{
		{
			name:   "Given a concurrent test that begins with t.Parallel, when it is classified, assert that it is accepted",
			source: "func TestSessionInteraction(t *testing.T) {\n\tt.Parallel()\n}",
		},
		{
			name:   "Given an exclusive test without t.Parallel, when it is classified, assert that it is accepted",
			source: "func TestExclusiveControllerRestart(t *testing.T) {\n\trestart(t)\n}",
		},
		{
			name:   "Given a concurrent test that never calls t.Parallel, when it is classified, assert that it is rejected",
			source: "func TestSessionInteraction(t *testing.T) {\n\tsend(t)\n}",
			want:   "TestSessionInteraction must begin with t.Parallel()",
		},
		{
			name:   "Given a concurrent test that calls t.Parallel after setup, when it is classified, assert that it is rejected",
			source: "func TestSessionInteraction(t *testing.T) {\n\tsend(t)\n\tt.Parallel()\n}",
			want:   "TestSessionInteraction must begin with t.Parallel()",
		},
		{
			name:   "Given a concurrent test with an empty body, when it is classified, assert that it is rejected",
			source: "func TestSessionInteraction(t *testing.T) {}",
			want:   "TestSessionInteraction must begin with t.Parallel()",
		},
		{
			name:   "Given an exclusive test that begins with t.Parallel, when it is classified, assert that it is rejected",
			source: "func TestExclusiveControllerRestart(t *testing.T) {\n\tt.Parallel()\n}",
			want:   "TestExclusiveControllerRestart must not call t.Parallel()",
		},
		{
			name:   "Given TestMain and a test helper, when they are classified, assert that they are ignored",
			source: "func TestMain(m *testing.M) {}\n\nfunc testHelper(t *testing.T) {}",
		},
		{
			name:   "Given an exclusive test outside an exclusive file, when it is classified, assert that it is rejected",
			file:   "sandbox_test.go",
			source: "func TestExclusiveControllerRestart(t *testing.T) {\n\trestart(t)\n}",
			want:   "TestExclusiveControllerRestart must move to an exclusive_*_test.go file",
		},
		{
			name:   "Given a concurrent test inside an exclusive file, when it is classified, assert that it is rejected",
			file:   "exclusive_sandbox_test.go",
			source: "func TestSessionInteraction(t *testing.T) {\n\tt.Parallel()\n}",
			want:   "TestSessionInteraction must move out of exclusive_sandbox_test.go",
		},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			file := scenario.file
			if file == "" {
				file = "scenario_test.go"
				if strings.Contains(scenario.source, exclusiveTestPrefix) {
					file = "exclusive_scenario_test.go"
				}
			}
			violations, err := partitionViolations(file, "package e2e_test\n\nimport \"testing\"\n\n"+scenario.source+"\n")
			require.NoError(t, err)
			if scenario.want == "" {
				require.Empty(t, violations)
				return
			}
			require.Len(t, violations, 1)
			require.Contains(t, violations[0], scenario.want)
		})
	}
}

// partitionViolations reports each top-level test in one file whose name,
// first statement, and file disagree about its shard. A nil source reads the file.
func partitionViolations(filename string, source any) ([]string, error) {
	fileSet := token.NewFileSet()
	file, err := parser.ParseFile(fileSet, filename, source, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	exclusiveFile := strings.HasPrefix(filepath.Base(filename), exclusiveFilePrefix)
	var violations []string
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Recv != nil || function.Body == nil || !strings.HasPrefix(function.Name.Name, "Test") {
			continue
		}
		receiver, ok := testingTParameter(function)
		if !ok {
			continue
		}
		exclusive := strings.HasPrefix(function.Name.Name, exclusiveTestPrefix)
		parallel := beginsWithParallel(function.Body, receiver)
		position := fileSet.Position(function.Pos())
		switch {
		case exclusive && parallel:
			violations = append(violations, fmt.Sprintf("%s: %s must not call %s.Parallel(): the %s prefix runs it alone on the exclusive cluster; drop the prefix if it can share a cluster",
				position, function.Name.Name, receiver, exclusiveTestPrefix))
		case !exclusive && !parallel:
			violations = append(violations, fmt.Sprintf("%s: %s must begin with %s.Parallel(); if it needs the cluster or the test process to itself, name it %s… and say why in a comment",
				position, function.Name.Name, receiver, exclusiveTestPrefix))
		case exclusive && !exclusiveFile:
			violations = append(violations, fmt.Sprintf("%s: %s must move to an %s*_test.go file, which hold the exclusive tests",
				position, function.Name.Name, exclusiveFilePrefix))
		case !exclusive && exclusiveFile:
			violations = append(violations, fmt.Sprintf("%s: %s must move out of %s: %s*_test.go files hold only %s… tests",
				position, function.Name.Name, filepath.Base(filename), exclusiveFilePrefix, exclusiveTestPrefix))
		}
	}
	return violations, nil
}

// testingTParameter returns the name of a function's sole *testing.T parameter.
func testingTParameter(function *ast.FuncDecl) (string, bool) {
	parameters := function.Type.Params.List
	if len(parameters) != 1 || len(parameters[0].Names) != 1 {
		return "", false
	}
	pointer, ok := parameters[0].Type.(*ast.StarExpr)
	if !ok {
		return "", false
	}
	selector, ok := pointer.X.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "T" {
		return "", false
	}
	if pkg, ok := selector.X.(*ast.Ident); !ok || pkg.Name != "testing" {
		return "", false
	}
	return parameters[0].Names[0].Name, true
}

func beginsWithParallel(body *ast.BlockStmt, receiver string) bool {
	if len(body.List) == 0 {
		return false
	}
	statement, ok := body.List[0].(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := statement.X.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "Parallel" {
		return false
	}
	target, ok := selector.X.(*ast.Ident)
	return ok && target.Name == receiver
}
