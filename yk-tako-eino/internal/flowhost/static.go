package flowhost

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	"go.starlark.net/resolve"
	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

// PredeclaredFlowNames is the complete capability surface visible to a Flow
// script. Keep this list in sync with newRuntime's predeclared dictionary.
var PredeclaredFlowNames = []string{
	"agent", "map_agent", "phase", "log", "print", "len", "range", "str",
	"json", "args",
}

// ValidateFlowScript performs parse, name resolution, compilation, and the
// additional Flow dialect checks without executing any script code.
func ValidateFlowScript(script string) error {
	_, err := CompileFlowScript(script)
	return err
}

// CompileFlowScript returns an immutable executable program after all static
// checks have passed. The Host evaluates this same frozen program later.
func CompileFlowScript(script string) (*starlark.Program, error) {
	if len(script) > MaxLineBytes {
		return nil, fmt.Errorf("flow script exceeds %d bytes", MaxLineBytes)
	}
	opts := &syntax.FileOptions{
		While:           false,
		TopLevelControl: true,
		GlobalReassign:  true,
		Recursion:       false,
	}
	file, err := opts.Parse("flow.star", script, 0)
	if err != nil {
		return nil, fmt.Errorf("flow script parse failed: %w", err)
	}
	if err := checkFlowAST(file); err != nil {
		return nil, err
	}
	predeclared := func(name string) bool {
		for _, allowed := range PredeclaredFlowNames {
			if name == allowed {
				return true
			}
		}
		return false
	}
	// Resolve against an empty universe first. The convenience SourceProgram
	// API otherwise admits all of starlark.Universe (str, dict, min, ...), which
	// is broader than the Flow capability contract.
	if err := resolve.File(file, predeclared, func(name string) bool {
		return name == "None" || name == "True" || name == "False"
	}); err != nil {
		return nil, fmt.Errorf("flow script name resolution failed: %w", err)
	}
	_, program, err := starlark.SourceProgramOptions(opts, "flow.star", script, predeclared)
	if err != nil {
		return nil, fmt.Errorf("flow script resolve/compile failed: %w", err)
	}
	return program, nil
}

func checkFlowAST(file *syntax.File) error {
	resultAssignments := 0
	var inspectStmt func(syntax.Stmt, bool) error
	inspectStmt = func(stmt syntax.Stmt, directTopLevel bool) error {
		switch s := stmt.(type) {
		case *syntax.LoadStmt:
			return errors.New("load is not allowed in Flow scripts")
		case *syntax.WhileStmt:
			return errors.New("while is not allowed in Flow scripts")
		case *syntax.AssignStmt:
			if assignsResult(s.LHS) {
				ident, isIdent := s.LHS.(*syntax.Ident)
				if !directTopLevel || s.Op != syntax.EQ || !isIdent || ident.Name != "result" {
					return errors.New("result must have exactly one direct top-level assignment")
				}
				resultAssignments++
			}
		case *syntax.DefStmt:
			for _, stmt := range s.Body {
				if err := inspectStmt(stmt, false); err != nil {
					return err
				}
			}
		case *syntax.IfStmt:
			for _, stmt := range s.True {
				if err := inspectStmt(stmt, false); err != nil {
					return err
				}
			}
			for _, stmt := range s.False {
				if err := inspectStmt(stmt, false); err != nil {
					return err
				}
			}
		case *syntax.ForStmt:
			for _, stmt := range s.Body {
				if err := inspectStmt(stmt, false); err != nil {
					return err
				}
			}
		}
		return nil
	}

	// Expressions cannot contain load/while statements. Reject recursive call
	// graphs explicitly: Starlark's Recursion option only catches direct
	// self-reference and does not reject mutual recursion.
	if err := checkFlowRecursion(file); err != nil {
		return err
	}
	for _, stmt := range file.Stmts {
		if err := inspectStmt(stmt, true); err != nil {
			return err
		}
	}
	if resultAssignments != 1 {
		return fmt.Errorf("flow script must assign result exactly once at top level (got %d)", resultAssignments)
	}
	return nil
}

func checkFlowRecursion(file *syntax.File) error {
	graph := make(map[string]map[string]bool)
	for _, stmt := range file.Stmts {
		def, ok := stmt.(*syntax.DefStmt)
		if !ok {
			continue
		}
		edges := make(map[string]bool)
		for _, bodyStmt := range def.Body {
			syntax.Walk(bodyStmt, func(n syntax.Node) bool {
				call, ok := n.(*syntax.CallExpr)
				if !ok {
					return true
				}
				if ident, ok := call.Fn.(*syntax.Ident); ok {
					edges[ident.Name] = true
				}
				return true
			})
		}
		graph[def.Name.Name] = edges
	}

	const (
		visiting = 1
		visited  = 2
	)
	state := make(map[string]int)
	var visit func(string) error
	visit = func(name string) error {
		switch state[name] {
		case visiting:
			return fmt.Errorf("recursive Flow function call involving %q is not allowed", name)
		case visited:
			return nil
		}
		state[name] = visiting
		for callee := range graph[name] {
			if _, defined := graph[callee]; !defined {
				continue
			}
			if err := visit(callee); err != nil {
				return err
			}
		}
		state[name] = visited
		return nil
	}
	for name := range graph {
		if err := visit(name); err != nil {
			return err
		}
	}
	return nil
}

func assignsResult(expr syntax.Expr) bool {
	switch e := expr.(type) {
	case *syntax.Ident:
		return e.Name == "result"
	case *syntax.TupleExpr:
		for _, item := range e.List {
			if assignsResult(item) {
				return true
			}
		}
	case *syntax.ListExpr:
		for _, item := range e.List {
			if assignsResult(item) {
				return true
			}
		}
	}
	return false
}

// FlowScriptSHA256 identifies the exact script bytes frozen for an execution.
func FlowScriptSHA256(script string) string {
	sum := sha256.Sum256([]byte(script))
	return fmt.Sprintf("%x", sum[:])
}

// StaticAgentChecks is intentionally small: runtime argument, allow-list, and
// schema checks still run immediately before a call is put on the wire.
func StaticAgentChecks(script string) error {
	if strings.Contains(script, "\x00") {
		return errors.New("flow script contains NUL")
	}
	return nil
}
