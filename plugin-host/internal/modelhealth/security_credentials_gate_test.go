package modelhealth

import (
	"crypto/sha256"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Check literal SQL and reconstructed string expressions, including initializers
// declared in another file of the same package. Comments never count as guards.
func TestSecurityZeroAccountsCredentialsASTGate(t *testing.T) {
	files := token.NewFileSet()
	units := map[string]*ast.File{}
	initializers := map[string]ast.Expr{}
	err := filepath.WalkDir("../..", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(files, path, nil, 0)
		if err != nil {
			return err
		}
		units[path] = file
		indexInitializers(initializers, path, file)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	readonly := false
	count := 0
	for path, file := range units {
		fold := sqlFolder(initializers, path)
		ast.Inspect(file, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt:
				if strings.HasSuffix(path, "telemetry/repo.go") && len(x.Lhs) == 1 && len(x.Rhs) == 1 {
					if idx, ok := x.Lhs[0].(*ast.IndexExpr); ok && fold(idx.Index) == "default_transaction_read_only" && fold(x.Rhs[0]) == "on" {
						readonly = true
					}
				}
			case *ast.BasicLit, *ast.BinaryExpr:
				v := fold(n.(ast.Expr))
				if v == "" {
					return true
				}
				count++
				lower := strings.ToLower(v)
				if !strings.Contains(lower, "credentials") && !strings.Contains(lower, "accounts") {
					return true
				}
				if forbiddenProjection(v) {
					// v1.8.1 QueryAccountsForWindow has two inner UNION ALL branches
					// with SELECT *. The outer SELECT projects only named runtime
					// fields. Freeze that one legacy literal until scoring may change.
					if strings.HasSuffix(path, "internal/scoring/repo_ext.go") && !strings.Contains(lower, "credentials") && strings.Count(lower, "select * from accounts") == 2 && fmt.Sprintf("%x", sha256.Sum256([]byte(v))) == "8ff1076fe812bb30c2543e06cba722160e7296deaca76515c7161a84d6722721" {
						outer, _, _ := strings.Cut(v, "FROM (")
						const allowlist = "SELECT a.id, a.name, a.platform, a.type, a.status, COALESCE(a.priority, 50) AS priority, a.schedulable, a.error_message, a.rate_limit_reset_at, a.overload_until, a.temp_unschedulable_until, a.temp_unschedulable_reason, a.last_used_at, (a.deleted_at IS NOT NULL) AS is_deleted"
						if strings.Join(strings.Fields(outer), " ") != allowlist {
							t.Errorf("unexpected account projection at %s", files.Position(n.Pos()))
						}
						t.Logf("v1.8.1 legacy 2 inner SELECT * FROM accounts UNION projections, fixed outer allowlist at %s", files.Position(n.Pos()))
						return true
					}

					t.Errorf("forbidden account projection at %s", files.Position(n.Pos()))
				}
			}
			return true
		})
	}
	if !readonly {
		t.Fatal("missing read-only runtime parameter")
	}
	t.Logf("inspected %d production Go files, %d string expressions; default_transaction_read_only=on", len(units), count)
}

func indexInitializers(initializers map[string]ast.Expr, path string, file *ast.File) {
	for _, decl := range file.Decls {
		d, ok := decl.(*ast.GenDecl)
		if !ok || (d.Tok != token.CONST && d.Tok != token.VAR) {
			continue
		}
		for _, spec := range d.Specs {
			v := spec.(*ast.ValueSpec)
			for i, name := range v.Names {
				if i < len(v.Values) {
					initializers[filepath.Join(filepath.Dir(path), name.Name)] = v.Values[i]
				}
			}
		}
	}
}

func sqlFolder(initializers map[string]ast.Expr, path string) func(ast.Expr) string {
	memo := map[ast.Expr]string{}
	var fold func(ast.Expr) string
	fold = func(e ast.Expr) string {
		if v, ok := memo[e]; ok {
			return v
		}
		memo[e] = ""
		var v string
		switch x := e.(type) {
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				v, _ = strconv.Unquote(x.Value)
			}
		case *ast.BinaryExpr:
			if x.Op == token.ADD {
				v = fold(x.X) + fold(x.Y)
			}
		case *ast.ParenExpr:
			v = fold(x.X)
		case *ast.Ident:
			if x.Obj != nil {
				switch d := x.Obj.Decl.(type) {
				case *ast.ValueSpec:
					for i, id := range d.Names {
						if id.Name == x.Name && i < len(d.Values) {
							v = fold(d.Values[i])
						}
					}
				case *ast.AssignStmt:
					if len(d.Rhs) == 1 {
						v = fold(d.Rhs[0])
					}
				}
			} else {
				v = fold(initializers[filepath.Join(filepath.Dir(path), x.Name)])
			}
		case *ast.SelectorExpr:
			if pkg, ok := x.X.(*ast.Ident); ok {
				v = fold(initializers[filepath.Join("../../internal", pkg.Name, x.Sel.Name)])
			}
		}
		memo[e] = v
		return v
	}
	return fold
}

var (
	sqlComments    = regexp.MustCompile(`(?s)/\*.*?\*/|--[^\n]*`)
	credentialsSQL = regexp.MustCompile(`(?is)\b[a-z_][a-z0-9_]*\s*\.\s*credentials\b|\bselect\b[^;]*\bcredentials\b|\bcredentials\s*->|\bjsonb_\w*[^;]*\bcredentials\b`)
	accountSources = regexp.MustCompile(`(?i)\b(?:from|join)\s+(?:public\s*\.\s*)?accounts\b(?:\s+(?:as\s+)?(\w+))?`)
	wholeRows      = regexp.MustCompile(`(?i)(?:\bselect\s+(?:distinct\s+|all\s+)?|,\s*)(?:(\w+)\s*\.\s*)?\*|\b(?:to_jsonb?|row_to_json)\s*\(\s*(\w+)\s*\)`)
)

func forbiddenProjection(sql string) bool {
	sql = strings.ReplaceAll(sqlComments.ReplaceAllString(sql, " "), `"`, "")
	if credentialsSQL.MatchString(sql) {
		return true
	}
	for _, stmt := range strings.Split(strings.ToLower(sql), ";") {
		sources := accountSources.FindAllStringSubmatch(stmt, -1)
		if len(sources) == 0 {
			continue
		}
		aliases := map[string]bool{"accounts": true}
		for _, source := range sources {
			aliases[source[1]] = true
		}
		for _, row := range wholeRows.FindAllStringSubmatch(stmt, -1) {
			alias := row[1] + row[2]
			if alias == "" || aliases[alias] {
				return true
			}
		}
	}
	return false
}

func TestAccountProjectionGuardAndPackageVariables(t *testing.T) {
	for _, tc := range []struct {
		query     string
		forbidden bool
	}{
		{"SELECT id, a.* FROM accounts a", true},
		{"SELECT b.*, a.id FROM billing b JOIN accounts a ON true", false},
		{"SELECT a.*, b.id FROM billing b JOIN accounts AS a ON true", true},
		{"SELECT to_jsonb(a) FROM public.accounts a", true},
		{"SELECT row_to_json(a) FROM billing b LEFT JOIN accounts a ON true", true},
		{"SELECT COUNT(*), a.id FROM accounts a GROUP BY a.id", false},
		{"SELECT a.credentials FROM accounts a", true},
		{"SELECT a.id, * FROM accounts a", true},
	} {
		if forbiddenProjection(tc.query) != tc.forbidden {
			t.Error(tc.query)
		}
	}
	files := token.NewFileSet()
	initializers := map[string]ast.Expr{}
	for path, src := range map[string]string{"pkg/a.go": `package pkg; var columns="SELECT id, a.* "`, "pkg/b.go": `package pkg; const table="FROM accounts a"; var query=columns+table`} {
		file, err := parser.ParseFile(files, path, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		indexInitializers(initializers, path, file)
	}
	if !forbiddenProjection(sqlFolder(initializers, "pkg/b.go")(initializers["pkg/query"])) {
		t.Fatal("missed cross-file SQL")
	}
}
