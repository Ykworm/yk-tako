//go:build ignore

// 批次 1（doc/104 §4.8）：用 go/types 扫域包的生产代码与测试，
// 禁止 runengine.Store / Server / Worker 出现在任何类型位置（参数、返回值、结构体
// 字段、变量、别名——go/types 解析后的真实类型，AST 文本匹配抓不到的别名/嵌入也逃不掉）。
//
// 用法：`go run scripts/check-dialogue-boundary-types.go [域目录名...]`
// （相对 yk-tako-eino/internal 的目录名；不给参数 = 只扫 dialogue，与文件名同源的旧行为）。
// runengine 结构重组第 1 步起，check-package-boundaries.sh 传 `dialogue media` 两个域。
//
// 做法：`go list -export -json -test` 拿到目标包（含测试变体）全部依赖的导出
// 数据文件，用 go/importer 的 gc 导出数据查找器喂给 go/types 做完整类型检查，
// 再遍历类型图找 banned 具名类型。只依赖标准库，离线可跑。
package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// targetPkgs 是本次要扫的域（相对 internal 的目录名）；命令行参数覆盖默认的 dialogue。
func targetPkgs() []string {
	if len(os.Args) > 1 {
		return os.Args[1:]
	}
	return []string{"dialogue"}
}

var bannedPattern = regexp.MustCompile(`\brunengine\.(Store|Server|Worker)\b`)

// listEntry 是 `go list -export -json` 输出里本检查关心的字段。
type listEntry struct {
	ImportPath string
	Export     string
	Dir        string
	GoFiles    []string
	TestGoFiles []string
	XTestGoFiles []string
	Deps       []string
	DepOnly    bool
}

func main() {
	einoRoot := filepath.Join("yk-tako-eino")
	if _, err := os.Stat(einoRoot); err != nil {
		// 允许从 yk-tako-eino/ 目录内直接 go run。
		einoRoot = "."
	}

	// 1. go list -export -json -test -deps：目标包（含测试变体）与全部依赖的导出数据。
	pkgs := targetPkgs()
	patterns := make([]string, 0, len(pkgs))
	wanted := map[string]bool{}
	for _, name := range pkgs {
		patterns = append(patterns, "./internal/"+name)
		wanted["yk-tako-eino/internal/"+name] = true
	}
	listArgs := append([]string{"list", "-export", "-json", "-test", "-deps"}, patterns...)
	cmd := exec.Command("go", listArgs...)
	cmd.Dir = einoRoot
	out, err := cmd.Output()
	if err != nil {
		fmt.Fprintf(os.Stderr, "go list 失败: %v\n", err)
		os.Exit(2)
	}

	exportByPath := map[string]string{}
	var variants []*listEntry
	dec := json.NewDecoder(strings.NewReader(string(out)))
	for {
		var e listEntry
		if err := dec.Decode(&e); err != nil {
			if err == io.EOF {
				break
			}
			fmt.Fprintf(os.Stderr, "解析 go list 输出失败: %v\n", err)
			os.Exit(2)
		}
		entry := e
		if entry.Export != "" {
			// go list 的 Export 是构建缓存里的绝对路径，原样使用。
			exportByPath[entry.ImportPath] = entry.Export
		}
		// 测试增强变体的 ImportPath 带「 […test]」后缀；`.test` 主程序不扫。
		base := strings.SplitN(entry.ImportPath, " ", 2)[0]
		if wanted[base] && !strings.HasSuffix(entry.ImportPath, ".test") {
			variants = append(variants, &entry)
		}
	}
	if len(variants) == 0 {
		fmt.Fprintf(os.Stderr, "找不到目标包（go list -test 无结果）: %s\n", strings.Join(pkgs, " "))
		os.Exit(2)
	}

	// 2. gc 导出数据查找器：import path → 导出数据文件。
	lookup := func(path string) (io.ReadCloser, error) {
		f, ok := exportByPath[path]
		if !ok {
			return nil, fmt.Errorf("没有 %s 的导出数据", path)
		}
		return os.Open(f)
	}
	imp := importer.ForCompiler(token.NewFileSet(), "gc", lookup)

	// 3. 逐变体类型检查并扫描。生产变体（无 TestGoFiles）与测试变体都扫。
	fail := 0
	for _, v := range variants {
		fail += checkVariant(einoRoot, v, imp)
	}
	if fail > 0 {
		fmt.Fprintf(os.Stderr, "FAIL: %s 出现 banned 具名类型 %d 处\n", strings.Join(pkgs, " / "), fail)
		os.Exit(1)
	}
	fmt.Printf("OK: go/types 扫描 %s 生产代码与测试，无 *Store/*Server/*Worker\n", strings.Join(pkgs, " / "))
}

func checkVariant(root string, v *listEntry, imp types.Importer) int {
	fset := token.NewFileSet()
	seen := map[string]bool{}
	var files []string
	for _, name := range append(append(append([]string{}, v.GoFiles...), v.TestGoFiles...), v.XTestGoFiles...) {
		if seen[name] {
			continue
		}
		seen[name] = true
		files = append(files, name)
	}
	var astFiles []*ast.File
	for _, name := range files {
		path := name
		if !filepath.IsAbs(path) {
			path = filepath.Join(v.Dir, name)
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			fmt.Fprintf(os.Stderr, "parse %s: %v\n", path, err)
			return 1
		}
		astFiles = append(astFiles, f)
	}
	if len(astFiles) == 0 {
		return 0
	}
	pkgPath := strings.SplitN(v.ImportPath, " ", 2)[0]
	conf := types.Config{Importer: imp, Error: func(error) {}}
	info := &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	pkg, err := conf.Check(pkgPath, fset, astFiles, info)
	if pkg == nil {
		fmt.Fprintf(os.Stderr, "类型检查 %s 失败: %v\n", v.ImportPath, err)
		return 1
	}

	fail := 0
	reported := map[string]bool{}
	report := func(pos token.Position, typeStr string) {
		key := fmt.Sprintf("%s:%s", pos, typeStr)
		if reported[key] {
			return
		}
		reported[key] = true
		fmt.Printf("FAIL %s: banned 类型 %s\n", pos, typeStr)
		fail++
	}
	qualifier := func(p *types.Package) string {
		if p == nil {
			return ""
		}
		if p.Path() == "yk-tako-eino/internal/runengine" {
			return "runengine"
		}
		return p.Name()
	}
	scanType := func(pos token.Position, t types.Type) {
		if t == nil {
			return
		}
		s := types.TypeString(t, qualifier)
		if bannedPattern.MatchString(s) {
			report(pos, s)
		}
	}

	// 遍历全部类型化表达式与定义（覆盖参数、返回值、字段、变量、别名、嵌入）。
	for expr, tv := range info.Types {
		scanType(fset.Position(expr.Pos()), tv.Type)
	}
	for ident, obj := range info.Defs {
		if obj == nil {
			continue
		}
		scanType(fset.Position(ident.Pos()), obj.Type())
	}
	return fail
}