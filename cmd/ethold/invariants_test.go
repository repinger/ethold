package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("locate go.mod at %s: %v", root, err)
	}
	return root
}

func walkGoFiles(t *testing.T, root string, includeTests bool) []string {
	t.Helper()
	var files []string
	for _, dir := range []string{"cmd", "internal"} {
		base := filepath.Join(root, dir)
		err := filepath.WalkDir(base, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") {
				return nil
			}
			isTest := strings.HasSuffix(d.Name(), "_test.go")
			if isTest && !includeTests {
				return nil
			}
			if !isTest && includeTests {
				return nil
			}
			files = append(files, path)
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", base, err)
		}
	}
	return files
}

// TestGoModMinimalDependencies enforces the single external dependency policy
// (only golang.org/x/net is permitted as a direct require).
func TestGoModMinimalDependencies(t *testing.T) {
	root := repoRoot(t)
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatalf("read go.mod: %v", err)
	}

	inBlock := false
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "//") {
			continue
		}
		if line == "require (" {
			inBlock = true
			continue
		}
		if inBlock && line == ")" {
			inBlock = false
			continue
		}
		if strings.HasPrefix(line, "require ") || inBlock {
			if strings.Contains(line, "// indirect") {
				continue
			}
			trimmed := strings.TrimPrefix(line, "require ")
			fields := strings.Fields(trimmed)
			if len(fields) < 2 {
				continue
			}
			mod := fields[0]
			if mod != "golang.org/x/net" {
				t.Errorf("disallowed direct dependency in go.mod: %s (only golang.org/x/net is allowed)", mod)
			}
		}
	}
}

// TestNoMutableGlobalsOrInit verifies that production files declare no init()
// functions and no mutable package-level variables beyond allowed sentinels,
// sync.Pools, fixed timezones, linker version, and static lookup tables.
func TestNoMutableGlobalsOrInit(t *testing.T) {
	root := repoRoot(t)
	fset := token.NewFileSet()

	for _, path := range walkGoFiles(t, root, false) {
		rel, _ := filepath.Rel(root, path)
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}

		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil && d.Name.Name == "init" {
					t.Errorf("%s: init() functions are disallowed; wire dependencies explicitly in main", rel)
				}
			case *ast.GenDecl:
				if d.Tok != token.VAR {
					continue
				}
				for _, spec := range d.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for i, name := range vs.Names {
						if rel == filepath.Join("cmd", "ethold", "main.go") && name.Name == "version" {
							continue
						}
						if i >= len(vs.Values) {
							t.Errorf("%s: uninitialized package-level var %s is disallowed", rel, name.Name)
							continue
						}
						if !isAllowedGlobalExpr(vs.Values[i]) {
							t.Errorf("%s: mutable or non-constant package-level var %s is disallowed", rel, name.Name)
						}
					}
				}
			}
		}
	}
}

func isAllowedGlobalExpr(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.CallExpr:
		sel, ok := e.Fun.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		pkg, ok := sel.X.(*ast.Ident)
		if !ok {
			return false
		}
		switch pkg.Name + "." + sel.Sel.Name {
		case "errors.New", "time.FixedZone":
			return true
		}
		return false
	case *ast.CompositeLit:
		if sel, ok := e.Type.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "sync" && sel.Sel.Name == "Pool" {
				return true
			}
		}
		// Static lookup slices/maps (e.g. browserProfiles, commandTextAliases)
		switch e.Type.(type) {
		case *ast.ArrayType, *ast.MapType:
			return true
		}
		return false
	default:
		return false
	}
}

// TestWhiteBoxTestConventions enforces white-box test package naming and
// source-to-test file mapping conventions.
func TestWhiteBoxTestConventions(t *testing.T) {
	root := repoRoot(t)
	fset := token.NewFileSet()

	allowedStandalone := map[string]bool{
		"ha_integration_test.go": true,
		"helpers_test.go":        true,
		"export_test.go":         true,
		"invariants_test.go":     true,
	}

	for _, path := range walkGoFiles(t, root, true) {
		rel, _ := filepath.Rel(root, path)
		dir := filepath.Dir(path)
		base := filepath.Base(path)

		f, err := parser.ParseFile(fset, path, nil, parser.PackageClauseOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		if strings.HasSuffix(f.Name.Name, "_test") {
			t.Errorf("%s: uses black-box package %s; repository convention is white-box tests", rel, f.Name.Name)
		}

		if allowedStandalone[base] || base == filepath.Base(dir)+"_test.go" {
			continue
		}
		src := strings.TrimSuffix(base, "_test.go") + ".go"
		if _, err := os.Stat(filepath.Join(dir, src)); err != nil {
			t.Errorf("%s: missing matching source file %s", rel, src)
		}
	}
}

// TestTelegramHelpCoversCommands verifies that every command handled in
// HandleTelegramCommand (except /start alias) is documented in the /help output.
func TestTelegramHelpCoversCommands(t *testing.T) {
	root := repoRoot(t)
	path := filepath.Join(root, "internal", "daemon", "commands.go")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read commands.go: %v", err)
	}
	src := string(data)

	startIdx := strings.Index(src, `case "/help", "/start":`)
	endIdx := strings.Index(src, `case "/status":`)
	if startIdx == -1 || endIdx == -1 || endIdx <= startIdx {
		t.Fatalf("could not locate /help block in commands.go")
	}
	helpBlock := src[startIdx:endIdx]

	caseRe := regexp.MustCompile(`case\s+([^:]+):`)
	cmdRe := regexp.MustCompile(`"/[a-z_]+"`)
	for _, m := range caseRe.FindAllStringSubmatch(src, -1) {
		for _, rawCmd := range cmdRe.FindAllString(m[1], -1) {
			cmd := strings.Trim(rawCmd, `"`)
			if cmd == "/start" {
				continue
			}
			if !strings.Contains(helpBlock, cmd) {
				t.Errorf("command %s in HandleTelegramCommand is missing from /help text", cmd)
			}
		}
	}
}
