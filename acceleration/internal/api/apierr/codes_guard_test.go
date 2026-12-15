package apierr

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
)

// module is the import path of the directory above internal.
const module = "github.com/GetStream/Vision-Agents/acceleration/"

// codeSource is a code expression in one file.
type codeSource struct {
	file string
	expr string
}

// codesElsewhere are the code uses that the guard does not check against internal/errcode.
// The key is the file and the code expression. Each entry has a reason.
var codesElsewhere = map[codeSource]string{
	{"api/apierr/constructors.go", "code"}:     "PaymentRequired sends the code that its caller gives. The guard checks each call",
	{"api/scheduled_tasks.go", "failure.Code"}: "a scheduling.Error has its code from internal/scheduling. Those codes stay in that package",
}

// codeArguments are the methods that store the code of an error, with the index of the code
// argument. The key is the method after the name of its repository, or the method alone.
var codeArguments = map[string]int{
	"KnowledgeDocuments.Fail": 5, "Recordings.Finish": 7, "Responses.Finish": 5, "endTurn": 3, "Responded": 4,
}

// codedFailures are the types of a failure with a reason and a code, in the packages that
// store the code.
var codedFailures = []string{"told", "unreadable"}

// codeUse is one failure in the router source that names a code.
type codeUse struct {
	position string
	// source is the file and the code expression, without the line.
	source codeSource
	// errorType is empty when the guard cannot read the type.
	errorType string
	code      string
	// resolved is false when the guard cannot read the code as a string.
	resolved bool
	// declared is true when the code names a constant of internal/errcode. The name can go through other names.
	declared bool
}

// scope is the package of one file. imports holds the packages that the file imports, by their
// names in the file.
type scope struct {
	dir     string
	imports map[string]string
}

// valued is the value of a package-level constant or variable. It also holds the scope and the
// name of its file.
type valued struct {
	expr ast.Expr
	in   *scope
	file string
}

// declaredFunc is a package-level function. It also holds the scope of its file.
type declaredFunc struct {
	decl *ast.FuncDecl
	in   *scope
}

// A 404 means that the resource does not exist. Another code on a 404 makes the
// caller read two codes for one case.
func (s *APIErrSuite) TestA404HasOnlyTheCodeNotFound() {
	uses := s.codeUses()

	var found []string
	for _, use := range uses {
		if use.errorType == "NotFound" && use.code != "not_found" {
			found = append(found, use.position+" "+use.code)
		}
	}
	slices.Sort(found)
	s.Empty(found, "a 404 has only the code not_found. A feature that is off is a 400 not_configured. A wrong state is a 409")
}

// A client selects what to do by the code. The same code with two statuses gives the client two answers for one case.
func (s *APIErrSuite) TestACodeHasOneType() {
	uses := s.codeUses()

	byCode := map[string]map[string][]string{}
	for _, use := range uses {
		if !use.resolved || use.errorType == "" {
			continue
		}
		if byCode[use.code] == nil {
			byCode[use.code] = map[string][]string{}
		}
		byCode[use.code][use.errorType] = append(byCode[use.code][use.errorType], use.position+" "+use.errorType)
	}
	var found []string
	for code, positions := range byCode {
		if len(positions) > 1 {
			var all []string
			for _, each := range positions {
				all = append(all, each...)
			}
			slices.Sort(all)
			found = append(found, code+": "+strings.Join(all, ", "))
		}
	}
	slices.Sort(found)
	s.Empty(found, "a code has only one type in all locations")
}

// The error codes page shows the status of each code. The status comes from the entry of the
// code. An answer with another status makes the page wrong.
func (s *APIErrSuite) TestACodeHasTheStatusOfItsEntry() {
	// The guard takes a type from the name of its constant after ErrorType, such as InvalidRequest.
	statusByTypeName := map[string]int{}
	for _, known := range errorTypes {
		typeName := ""
		for part := range strings.SplitSeq(string(known.errorType), "_") {
			typeName += strings.ToUpper(part[:1]) + part[1:]
		}
		statusByTypeName[typeName] = known.status
	}
	entryByCode := map[string]errcode.Entry{}
	for _, entry := range errcode.Entries {
		entryByCode[entry.Code] = entry
	}
	var found []string
	for _, use := range s.codeUses() {
		entry, hasEntry := entryByCode[use.code]
		if !use.resolved || use.errorType == "" || !hasEntry {
			continue
		}
		s.Require().Contains(statusByTypeName, use.errorType)
		if statusByTypeName[use.errorType] != entry.Status {
			found = append(found, fmt.Sprintf("%s %s: %s has the status %d. The entry has the status %d",
				use.position, use.code, use.errorType, statusByTypeName[use.errorType], entry.Status))
		}
	}
	slices.Sort(found)
	s.Empty(found, "the status of an answer is the status of the entry of its code in internal/errcode/entries.go")
}

// A caller reads feature to find the feature that the deployment does not have. Each not_configured must set feature.
func (s *APIErrSuite) TestEveryNotConfiguredSetsAFeature() {
	root, err := filepath.Abs("..")
	s.Require().NoError(err)
	files := token.NewFileSet()
	var empty []string
	err = filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(files, name, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			var called string
			switch fun := call.Fun.(type) {
			case *ast.Ident:
				called = fun.Name
			case *ast.SelectorExpr:
				called = fun.Sel.Name
			}
			if called != "NotConfigured" && called != "notConfigured" {
				return true
			}
			if feature, ok := call.Args[0].(*ast.BasicLit); ok && feature.Value == `""` {
				empty = append(empty, files.Position(call.Pos()).String())
			}
			return true
		})
		return nil
	})
	s.Require().NoError(err)
	s.Empty(empty, "name the feature the deployment lacks")
}

// The rules check the codes of internal/errcode only. A code with no constant there is not checked.
func (s *APIErrSuite) TestACodeIsDeclaredInErrcode() {
	matched := map[codeSource]bool{}
	var found []string
	for _, use := range s.codeUses() {
		if _, ok := codesElsewhere[use.source]; ok {
			matched[use.source] = true
			continue
		}
		switch {
		case !use.resolved:
			found = append(found, use.position+" a code that the guard cannot read")
		case !use.declared:
			found = append(found, use.position+" "+use.code+" is not a constant of internal/errcode")
		}
	}
	for source := range codesElsewhere {
		if !matched[source] {
			found = append(found, source.file+" "+source.expr+" is in codesElsewhere, but no code use has it")
		}
	}
	slices.Sort(found)
	s.Empty(found, "declare each code as a constant in internal/errcode. "+
		"Add a code that must stay in its own package to codesElsewhere, with the reason")
}

// codeUses finds each failure in the router source that names a code.
// A failure is an APIError literal with a Code, or a call to PaymentRequired.
// A failure is also an assignment to the Code of a failure in a function.
// A code can be a string literal, a constant or a package-level variable.
// The constant or the variable can be in an imported package of the module.
// A code can also be a sum of strings.
func (s *APIErrSuite) codeUses() []codeUse {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	s.Require().NoError(err)
	moduleDir := filepath.Dir(root)
	apierrDir := filepath.Join(root, "api", "apierr")
	codesFile := filepath.Join(root, "errcode", "errcode.go")
	files := token.NewFileSet()
	parsed := map[string]*ast.File{}
	packages := map[string]string{}
	err = filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(files, name, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		parsed[name] = file
		packages[filepath.Dir(name)] = file.Name.Name
		return nil
	})
	s.Require().NoError(err)

	scopes := map[string]*scope{}
	values := map[string]map[string]valued{}
	funcs := map[string]map[string]declaredFunc{}
	for name, file := range parsed {
		in := &scope{dir: filepath.Dir(name), imports: map[string]string{}}
		for _, spec := range file.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			s.Require().NoError(err)
			rest, ok := strings.CutPrefix(path, module)
			if !ok {
				continue
			}
			dir := filepath.Join(moduleDir, filepath.FromSlash(rest))
			local := packages[dir]
			if spec.Name != nil {
				local = spec.Name.Name
			}
			in.imports[local] = dir
		}
		scopes[name] = in
		if values[in.dir] == nil {
			values[in.dir] = map[string]valued{}
			funcs[in.dir] = map[string]declaredFunc{}
		}
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.GenDecl:
				if decl.Tok != token.CONST && decl.Tok != token.VAR {
					continue
				}
				for _, spec := range decl.Specs {
					value := spec.(*ast.ValueSpec)
					if len(value.Values) != len(value.Names) {
						continue
					}
					for i, ident := range value.Names {
						values[in.dir][ident.Name] = valued{expr: value.Values[i], in: in, file: name}
					}
				}
			case *ast.FuncDecl:
				if decl.Recv == nil && decl.Body != nil {
					funcs[in.dir][decl.Name.Name] = declaredFunc{decl: decl, in: in}
				}
			}
		}
	}

	// member returns the package and the name that a name or a selector pkg.Name refers to.
	member := func(in *scope, expr ast.Expr) (string, string, bool) {
		switch expr := expr.(type) {
		case *ast.Ident:
			return in.dir, expr.Name, true
		case *ast.SelectorExpr:
			if pkg, ok := expr.X.(*ast.Ident); ok {
				if dir, ok := in.imports[pkg.Name]; ok {
					return dir, expr.Sel.Name, true
				}
			}
		}
		return "", "", false
	}
	// resolve returns the string value of a code expression.
	// declared is true when the expression names a constant of internal/errcode.
	var resolve func(in *scope, expr ast.Expr) (code string, declared, ok bool)
	resolve = func(in *scope, expr ast.Expr) (string, bool, bool) {
		switch expr := expr.(type) {
		case *ast.BasicLit:
			if expr.Kind != token.STRING {
				return "", false, false
			}
			code, err := strconv.Unquote(expr.Value)
			return code, false, err == nil
		case *ast.ParenExpr:
			return resolve(in, expr.X)
		case *ast.BinaryExpr:
			if expr.Op != token.ADD {
				return "", false, false
			}
			left, _, ok := resolve(in, expr.X)
			if !ok {
				return "", false, false
			}
			right, _, ok := resolve(in, expr.Y)
			return left + right, false, ok
		case *ast.Ident, *ast.SelectorExpr:
			if dir, name, ok := member(in, expr); ok {
				if value, ok := values[dir][name]; ok {
					code, declared, ok := resolve(value.in, value.expr)
					return code, declared || value.file == codesFile, ok
				}
			}
		}
		return "", false, false
	}
	isAPIError := func(in *scope, expr ast.Expr) bool {
		dir, name, ok := member(in, expr)
		_, local := expr.(*ast.Ident)
		return ok && name == "APIError" && (local || dir == apierrDir)
	}
	errorType := func(in *scope, expr ast.Expr) (string, bool) {
		if _, name, ok := member(in, expr); ok {
			return strings.CutPrefix(name, "ErrorType")
		}
		return "", false
	}
	field := func(literal *ast.CompositeLit, key string) ast.Expr {
		for _, element := range literal.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				if name, ok := pair.Key.(*ast.Ident); ok && name.Name == key {
					return pair.Value
				}
			}
		}
		return nil
	}
	// typeOf returns the type of the failure that expr makes.
	// The failure can be an APIError literal with a Type.
	// It can be a call with an ErrorType as its first argument, such as New.
	// It can be a call to a function that only returns one of these, such as NotFound.
	var typeOf func(in *scope, expr ast.Expr) (string, bool)
	typeOf = func(in *scope, expr ast.Expr) (string, bool) {
		switch expr := expr.(type) {
		case *ast.CompositeLit:
			if typeExpr := field(expr, "Type"); typeExpr != nil && isAPIError(in, expr.Type) {
				return errorType(in, typeExpr)
			}
		case *ast.CallExpr:
			if len(expr.Args) > 0 {
				if kind, ok := errorType(in, expr.Args[0]); ok {
					return kind, true
				}
			}
			dir, name, ok := member(in, expr.Fun)
			if !ok {
				return "", false
			}
			fn, ok := funcs[dir][name]
			if !ok || len(fn.decl.Body.List) != 1 {
				return "", false
			}
			if result, ok := fn.decl.Body.List[0].(*ast.ReturnStmt); ok && len(result.Results) == 1 {
				return typeOf(fn.in, result.Results[0])
			}
		}
		return "", false
	}

	var uses []codeUse
	for name, file := range parsed {
		in := scopes[name]
		relative, err := filepath.Rel(root, name)
		s.Require().NoError(err)
		relative = filepath.ToSlash(relative)
		use := func(pos token.Pos, kind string, codeExpr ast.Expr) {
			code, declared, resolved := resolve(in, codeExpr)
			uses = append(uses, codeUse{
				position:  fmt.Sprintf("%s:%d", relative, files.Position(pos).Line),
				source:    codeSource{file: relative, expr: types.ExprString(codeExpr)},
				errorType: kind, code: code, resolved: resolved, declared: declared,
			})
		}
		// assignments finds each failure that a function body gives a name.
		// It then finds each Code that the body sets on that name.
		// A function literal in the body is a different body.
		assignments := func(body *ast.BlockStmt) {
			failures := map[string]string{}
			ast.Inspect(body, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.FuncLit:
					return false
				case *ast.ValueSpec:
					for i, ident := range node.Names {
						if i < len(node.Values) {
							if kind, ok := typeOf(in, node.Values[i]); ok {
								failures[ident.Name] = kind
							}
						}
					}
				case *ast.AssignStmt:
					if len(node.Lhs) != len(node.Rhs) {
						return true
					}
					for i, target := range node.Lhs {
						switch target := target.(type) {
						case *ast.Ident:
							if kind, ok := typeOf(in, node.Rhs[i]); ok {
								failures[target.Name] = kind
							}
						case *ast.SelectorExpr:
							if owner, ok := target.X.(*ast.Ident); ok && target.Sel.Name == "Code" {
								if kind, ok := failures[owner.Name]; ok {
									use(target.Pos(), kind, node.Rhs[i])
								}
							}
						}
					}
				}
				return true
			})
		}
		// stored is the code of a stored error, an ErrorCode field. The guard does not check a
		// code that the program computes at run time, for example a code from a vendor. An empty
		// code clears the field and is not checked.
		stored := func(pos token.Pos, codeExpr ast.Expr) {
			if code, declared, resolved := resolve(in, codeExpr); resolved && code != "" {
				uses = append(uses, codeUse{
					position: fmt.Sprintf("%s:%d", relative, files.Position(pos).Line),
					source:   codeSource{file: relative, expr: types.ExprString(codeExpr)},
					code:     code, resolved: true, declared: declared,
				})
			}
		}
		// returned finds each code that a function returns as its result named code. A function
		// literal in the body is a different function.
		returned := func(signature *ast.FuncType, body *ast.BlockStmt) {
			if signature.Results == nil {
				return
			}
			at, count := -1, 0
			for _, result := range signature.Results.List {
				for _, name := range result.Names {
					if name.Name == "code" {
						at = count
					}
					count++
				}
			}
			if at < 0 {
				return
			}
			ast.Inspect(body, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.FuncLit:
					return false
				case *ast.ReturnStmt:
					if len(node.Results) == count {
						stored(node.Pos(), node.Results[at])
					}
				}
				return true
			})
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.FuncDecl:
				if node.Body != nil {
					assignments(node.Body)
					returned(node.Type, node.Body)
				}
			case *ast.FuncLit:
				assignments(node.Body)
				returned(node.Type, node.Body)
			case *ast.AssignStmt:
				if len(node.Lhs) == len(node.Rhs) {
					for i, target := range node.Lhs {
						if selector, ok := target.(*ast.SelectorExpr); ok && selector.Sel.Name == "ErrorCode" {
							stored(target.Pos(), node.Rhs[i])
						}
					}
				}
			case *ast.CompositeLit:
				if codeExpr := field(node, "ErrorCode"); codeExpr != nil {
					stored(node.Pos(), codeExpr)
				}
				if name, ok := node.Type.(*ast.Ident); ok && slices.Contains(codedFailures, name.Name) {
					if codeExpr := field(node, "code"); codeExpr != nil {
						stored(node.Pos(), codeExpr)
					}
				}
				if !isAPIError(in, node.Type) {
					return true
				}
				codeExpr := field(node, "Code")
				if codeExpr == nil {
					return true
				}
				kind, _ := typeOf(in, node)
				use(node.Pos(), kind, codeExpr)
			case *ast.CallExpr:
				if method, ok := node.Fun.(*ast.SelectorExpr); ok {
					key := method.Sel.Name
					if repository, ok := method.X.(*ast.SelectorExpr); ok {
						if _, known := codeArguments[repository.Sel.Name+"."+key]; known {
							key = repository.Sel.Name + "." + key
						}
					}
					if at, ok := codeArguments[key]; ok && at < len(node.Args) {
						stored(node.Pos(), node.Args[at])
					}
					// A bun update that sets error_code. In a CASE, the value after THEN or ELSE is a
					// code, and the other values are conditions. Otherwise each value is a code.
					if key == "Set" && len(node.Args) > 1 {
						if sql, _, resolved := resolve(in, node.Args[0]); resolved && strings.HasPrefix(sql, "error_code =") {
							before := strings.Split(sql, "?")
							for i, codeExpr := range node.Args[1:] {
								said := strings.TrimSpace(before[min(i, len(before)-1)])
								if !strings.Contains(sql, "CASE") || strings.HasSuffix(said, "THEN") || strings.HasSuffix(said, "ELSE") {
									stored(node.Pos(), codeExpr)
								}
							}
						}
					}
				}
				dir, name, ok := member(in, node.Fun)
				if !ok || dir != apierrDir || name != "PaymentRequired" || len(node.Args) == 0 {
					return true
				}
				use(node.Pos(), "PaymentRequired", node.Args[0])
			}
			return true
		})
	}
	s.Require().True(slices.ContainsFunc(uses, func(use codeUse) bool {
		return use.code == "missing_customer" && use.errorType == "Authentication" && use.declared
	}), "the guard did not find ErrMissingCustomer in the source")
	return uses
}
