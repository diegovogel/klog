package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strings"
)

// A mutant is one change to one file: the bytes from start to end become repl.
type mutant struct {
	file       string // as given, from the module root
	line       int
	fn         string // the enclosing function, "Type.Method" for a method
	start, end int
	repl       string
	// old and new are the source line before and after, for the report and
	// for accepted.tsv: line numbers move, the text mostly does not.
	old, new string
}

// apply returns src with the mutant's change made.
func (m mutant) apply(src []byte) []byte {
	return slices.Concat(src[:m.start], []byte(m.repl), src[m.end:])
}

// A comparison is swapped with its neighbor at the boundary, or with its
// opposite; a logical or arithmetic operator with its counterpart.
var swaps = map[token.Token]token.Token{
	token.LSS: token.LEQ, token.LEQ: token.LSS,
	token.GTR: token.GEQ, token.GEQ: token.GTR,
	token.EQL: token.NEQ, token.NEQ: token.EQL,
	token.LAND: token.LOR, token.LOR: token.LAND,
	token.ADD: token.SUB, token.SUB: token.ADD,
	token.ADD_ASSIGN: token.SUB_ASSIGN, token.SUB_ASSIGN: token.ADD_ASSIGN,
	token.INC: token.DEC, token.DEC: token.INC,
}

// mutants lists every change this tool makes to one file, in source order.
// It works from the syntax alone, so some do not compile: the run counts
// those apart.
func mutants(name string, src []byte) ([]mutant, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	if ast.IsGenerated(f) {
		return nil, nil
	}
	m := &mutator{fset: fset, src: src, name: name, data: tables(f)}
	for _, decl := range f.Decls {
		m.fn = ""
		if fn, ok := decl.(*ast.FuncDecl); ok {
			m.fn = fn.Name.Name
			if fn.Recv != nil && len(fn.Recv.List) == 1 {
				m.fn = receiver(fn.Recv.List[0].Type) + "." + m.fn
			}
			m.returns(fn.Type, fn.Body)
		}
		ast.Inspect(decl, m.visit)
	}
	slices.SortStableFunc(m.out, func(a, b mutant) int { return a.start - b.start })
	return m.out, nil
}

func receiver(t ast.Expr) string {
	switch t := t.(type) {
	case *ast.StarExpr:
		return receiver(t.X)
	case *ast.IndexExpr:
		return receiver(t.X)
	case *ast.IndexListExpr:
		return receiver(t.X)
	case *ast.Ident:
		return t.Name
	}
	return "?"
}

type mutator struct {
	fset *token.FileSet
	src  []byte
	name string
	fn   string
	out  []mutant
	data map[*ast.BasicLit]bool
}

// tables marks the integers listed in a long table (the QR code's capacities,
// say). Those are data, not decisions: one wrong entry is found only by a test
// that happens to use it, so changing each says little about the tests.
func tables(f *ast.File) map[*ast.BasicLit]bool {
	data := map[*ast.BasicLit]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		list, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		var numbers []*ast.BasicLit
		ast.Inspect(list, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.INT {
				numbers = append(numbers, lit)
			}
			return true
		})
		if len(numbers) > 16 {
			for _, lit := range numbers {
				data[lit] = true
			}
		}
		return true
	})
	return data
}

func (m *mutator) offset(p token.Pos) int { return m.fset.Position(p).Offset }

func (m *mutator) text(n ast.Node) string { return string(m.src[m.offset(n.Pos()):m.offset(n.End())]) }

// add records a change. shown is what the report puts in place of the bytes,
// where that differs from repl.
func (m *mutator) add(start, end token.Pos, repl, shown string) {
	from, to := m.offset(start), m.offset(end)
	lineStart := strings.LastIndexByte(string(m.src[:from]), '\n') + 1
	lineEnd := len(m.src)
	if i := strings.IndexByte(string(m.src[to:]), '\n'); i >= 0 {
		lineEnd = to + i
	}
	oneLine := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	m.out = append(m.out, mutant{
		file: m.name, line: m.fset.Position(start).Line, fn: m.fn,
		start: from, end: to, repl: repl,
		old: oneLine(string(m.src[lineStart:lineEnd])),
		new: oneLine(string(m.src[lineStart:from]) + shown + string(m.src[to:lineEnd])),
	})
}

func (m *mutator) swap(at token.Pos, op token.Token) {
	if to, ok := swaps[op]; ok {
		m.add(at, at+token.Pos(len(op.String())), to.String(), to.String())
	}
}

func (m *mutator) visit(n ast.Node) bool {
	switch n := n.(type) {
	case *ast.BinaryExpr:
		// Adding strings has no subtraction. Without types only a literal
		// gives one away; the others just do not compile.
		if n.Op != token.ADD || !hasString(n) {
			m.swap(n.OpPos, n.Op)
		}
	case *ast.AssignStmt:
		if n.Tok != token.ADD_ASSIGN || !hasString(n.Rhs[0]) {
			m.swap(n.TokPos, n.Tok)
		}
	case *ast.ForStmt:
		// A loop counting the wrong way only ever runs into the time limit.
		if n.Cond != nil {
			ast.Inspect(n.Cond, m.visit)
		}
		if n.Init != nil {
			ast.Inspect(n.Init, m.visit)
		}
		ast.Inspect(n.Body, m.visit)
		return false
	case *ast.IncDecStmt:
		m.swap(n.TokPos, n.Tok)
	case *ast.IfStmt:
		m.negate(n.Cond)
	case *ast.BlockStmt:
		m.calls(n.List)
	case *ast.CaseClause:
		m.calls(n.Body)
	case *ast.CommClause:
		m.calls(n.Body)
	case *ast.FuncLit:
		m.returns(n.Type, n.Body)
	case *ast.Ident:
		switch n.Name {
		case "true":
			m.add(n.Pos(), n.End(), "false", "false")
		case "false":
			m.add(n.Pos(), n.End(), "true", "true")
		}
	case *ast.BasicLit:
		if n.Kind == token.INT && !m.data[n] {
			m.add(n.Pos(), n.End(), "("+n.Value+"+1)", "("+n.Value+"+1)")
			if strings.Trim(n.Value, "0xXoObB_") != "" {
				m.add(n.Pos(), n.End(), "("+n.Value+"-1)", "("+n.Value+"-1)")
			}
		}
	}
	return true
}

func hasString(e ast.Expr) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BasicLit:
			found = found || n.Kind == token.STRING
		case *ast.CallExpr, *ast.IndexExpr:
			// A string handed to a call says nothing of the call's result.
			return false
		}
		return !found
	})
	return found
}

// negate turns an if around. For == and != the operator swap already does.
func (m *mutator) negate(cond ast.Expr) {
	switch c := cond.(type) {
	case *ast.BinaryExpr:
		if c.Op == token.EQL || c.Op == token.NEQ {
			return
		}
	case *ast.UnaryExpr:
		if c.Op == token.NOT {
			not := m.text(c.X)
			m.add(c.Pos(), c.End(), not, not)
			return
		}
	}
	not := "!(" + m.text(cond) + ")"
	m.add(cond.Pos(), cond.End(), not, not)
}

// calls removes each statement that is only a call, deferred ones included.
// The call stays inside "if false", so what it names is still used.
func (m *mutator) calls(list []ast.Stmt) {
	for _, s := range list {
		switch s := s.(type) {
		case *ast.ExprStmt:
			if _, ok := s.X.(*ast.CallExpr); !ok {
				continue
			}
		case *ast.DeferStmt, *ast.GoStmt:
		default:
			continue
		}
		m.add(s.Pos(), s.End(), "if false {\n"+m.text(s)+"\n}", "(removed)")
	}
}

// returns replaces the error a function returns with nil.
func (m *mutator) returns(t *ast.FuncType, body *ast.BlockStmt) {
	if t.Results == nil || body == nil {
		return
	}
	n := 0
	for _, f := range t.Results.List {
		n += max(len(f.Names), 1)
	}
	if id, ok := t.Results.List[len(t.Results.List)-1].Type.(*ast.Ident); !ok || id.Name != "error" {
		return
	}
	ast.Inspect(body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncLit:
			return false // its returns are its own
		case *ast.ReturnStmt:
			if len(node.Results) != n {
				return true
			}
			last := node.Results[n-1]
			if id, ok := last.(*ast.Ident); ok && id.Name == "nil" {
				return true
			}
			var values []string
			for _, r := range node.Results[:n-1] {
				values = append(values, m.text(r))
			}
			ret := "return " + strings.Join(append(values, "nil"), ", ")
			// The error is still evaluated: what it calls still happens.
			m.add(node.Pos(), node.End(), "{\n_ = "+m.text(last)+"\n"+ret+"\n}", ret)
		}
		return true
	})
}
