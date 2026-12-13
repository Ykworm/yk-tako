// 本文件实现文件式子代理规格：agents/ 单目录，每个 *.md 文件定义一条子代理规格
// （YAML frontmatter 四字段 + 正文 = system prompt）。
//
// 装载时点 = run 起手的扫盘（BeforeAgent 每 Run 调一次）：改文件 → 下一条消息生效；run 中途不变。
// 装载路线 = BeforeAgent 换列表（不重建主 agent）：handler 逐条规格解析装配输入（工具池 / 模型 /
// 快照段）缓存进 subagentShell（静态壳，Info 直接给声明）后 append 进 runCtx.Tools；ADK 随后把
// 该列表重建进 toolInfos（声明面 model.WithTools）与 toolsNodeConf（执行面 WithToolList）。
// eino 实例（NewChatModelAgent）不在起手建：模型真正调用委派时才装配、每次委派新建即弃
// （动机与语义见 subagentShell 注释——#1177 保险，装载/观测面全部维持 run 级）。
// runCtx.Tools 每 run 从冻结基座克隆（chatmodel.go applyBeforeAgent），append 不跨 run 累积。
//
// T3-1b：model: 行按 ref 生效（19v6-05 §4 三种写法）——不写 / default|inherit|继承 = 继承主实例，
// 不进 ModelRegistry；其余 = ref 档，走 ModelResolver（进程内懒加载缓存表，实现归 config.ModelRegistry）。
// 装配同时产出「agent 名 → {生效 ref, translator}」表（agentModelTable，ctx 携带）：
// worker 写帧时查它取 model 值、drain 时按它选 translator。
//
// T3-3：委派工具出池前过 delegationTool 包壳——并发闸（sem，容量 = -subagent-concurrency）+
// 回传裁剪（capBytes = -subagent-return-cap）：模型侧回传有界、审计侧全量仍在子代理 runlog。
package runengine

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/components/tool"
	"gopkg.in/yaml.v3"
)

// AgentSpec 是一条子代理规格。Name 是唯一身份
// （= AgentTool 工具名 = runlog 的 agent 值；文件名不参与语义）。
// 工具面四态（操作定义真源 = doc/26 §3，本注释只给判据）：Tools 三态靠指针区分——
// nil = 缺席（继承父池）/ 指向空切片 = 空集 / 指向非空 = 白名单按名映射；第四态 =
// Tools 为 nil 且 ExcludeTools 非 nil = 继承父池减去列出的名字。两行同写在 parse 层拒载。
type AgentSpec struct {
	Name         string
	Description  string
	Tools        *[]string
	ExcludeTools *[]string // 继承父池减去这些名字（doc/26）；与 Tools 互斥
	// Skills/ExcludeSkills 是技能作用域（doc/52 E1）：与 Tools/ExcludeTools 同形、只认主助手。
	// 它们不改这只助手能看见哪些工具，只改 manager 的 <available_skills> 目录与三个技能工具
	// 当场能解析到哪些名字——普通子代理没有技能目录，写了就拒载（product_store 的 seed/import 与
	// 写入口三条路都判）。
	Skills        *[]string
	ExcludeSkills *[]string
	Model         string // frontmatter model: 行原文——parse 只认语法，写法分流在装配层（19v6-05 §4）
	Prompt        string // 正文 = system prompt
}

// hasSkillScope 报告这条规格是否声明了技能作用域。只用于「普通子代理规格不许写」的那道判。
func (sp AgentSpec) hasSkillScope() bool { return sp.Skills != nil || sp.ExcludeSkills != nil }

// agentNamePattern 是助手名的唯一合法形状。名字不只是标签：它同时是 AgentTool 的工具名、
// runlog 的 agent 值、厂商请求里 tools[i].function.name——厂商只收 [A-Za-z0-9_-]，
// 一个空格就让这一租户装配出的每次请求被 400 打回（2026-10-23 走查的 P0）。
var agentNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// errBadAgentName 是「名字形状不合法」的哨兵：导入把解析错误统一说成「格式不对」，
// 只有这一种要翻成点名规则的文案。
var errBadAgentName = errors.New("bad agent name")

const agentNameRuleMessage = "助手名字只能用字母、数字、下划线、连字符（1–64 个字符）"

func ValidAgentName(name string) bool { return agentNamePattern.MatchString(name) }

// agentSpecFront 是 frontmatter 的 YAML 形状。Model 原样带出：写了/没写、是关键词还是 ref，
// 都在装配层分流——parse 层不做语义判断（19v6-05 §4）。
type agentSpecFront struct {
	Name          string    `yaml:"name"`
	Description   string    `yaml:"description"`
	Tools         *[]string `yaml:"tools"`
	ExcludeTools  *[]string `yaml:"exclude_tools"`
	Skills        *[]string `yaml:"skills"`
	ExcludeSkills *[]string `yaml:"exclude_skills"`
	Model         string    `yaml:"model"`
}

// LoadAgentSpecs 扫 dir 下的 *.md（按文件名排序）逐个解析校验。拒载是逐条语义：
// 坏文件 log 一行、其余照载——单个规格绝不拖垮 run。目录不存在 = 0 规格（合法态：
// 移走文件/删目录 = 全部撤销委派，下一条消息生效）；只有目录本身读不了才返回 err，由调用方降级。
func LoadAgentSpecs(dir string) ([]AgentSpec, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".md") {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)

	var specs []AgentSpec
	seen := map[string]string{} // name → 来源文件（撞名报错指得出两处）
	for _, fn := range files {
		raw, err := os.ReadFile(filepath.Join(dir, fn))
		if err != nil {
			log.Printf("agents: %s: 拒载: %v", fn, err)
			continue
		}
		spec, err := parseAgentSpec(raw)
		if err != nil {
			log.Printf("agents: %s: 拒载: %v", fn, err)
			continue
		}
		if prev, dup := seen[spec.Name]; dup {
			log.Printf("agents: %s: 拒载: name %q 与 %s 撞名（文件名序在后者拒）", fn, spec.Name, prev)
			continue
		}
		seen[spec.Name] = fn
		specs = append(specs, spec)
	}
	return specs, nil
}

// parseAgentSpec 拆 frontmatter 与正文：文件须以独立一行 --- 开头，下一个独立一行 --- 收口；
// 中间是 YAML、之后是正文。KnownFields(true)：未知字段拒载——字段表是拍定的五字段
// （doc/26 加 exclude_tools 之前是四字段），拼写手误（如 tool:）没有「悄悄忽略」的通道。
func parseAgentSpec(raw []byte) (AgentSpec, error) {
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return AgentSpec{}, fmt.Errorf("缺 frontmatter（文件须以独立一行 --- 开头）")
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return AgentSpec{}, fmt.Errorf("frontmatter 未闭合（缺收口的独立一行 ---）")
	}
	frontRaw := strings.TrimSpace(strings.Join(lines[1:end], "\n"))
	if frontRaw == "" {
		return AgentSpec{}, fmt.Errorf("frontmatter 为空")
	}
	var f agentSpecFront
	dec := yaml.NewDecoder(strings.NewReader(frontRaw))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return AgentSpec{}, fmt.Errorf("frontmatter YAML 解析失败: %w", err)
	}
	f.Name = strings.TrimSpace(f.Name)
	f.Description = strings.TrimSpace(f.Description)
	if f.Name == "" {
		return AgentSpec{}, fmt.Errorf("缺必填字段 name")
	}
	if !ValidAgentName(f.Name) {
		return AgentSpec{}, fmt.Errorf("%w：%s", errBadAgentName, agentNameRuleMessage)
	}
	if f.Description == "" {
		return AgentSpec{}, fmt.Errorf("缺必填字段 description（模型决定委派与否的唯一入口）")
	}
	// 互斥在 parse 层判、不留给 resolveToolPool（doc/26 §3）：两行同写时「实际名单取决于代码里
	// 两个分支的先后」，改一次判断顺序就换一份能力面——那是护栏最不该有的性质。
	if f.Tools != nil && f.ExcludeTools != nil {
		return AgentSpec{}, fmt.Errorf("tools: 与 exclude_tools: 不能同时写（前者是「只给这些」，后者是「继承父池减去这些」）——二选一")
	}
	if f.Skills != nil && f.ExcludeSkills != nil {
		return AgentSpec{}, fmt.Errorf("skills: 与 exclude_skills: 不能同时写（前者是「只给这些」，后者是「从全集减去这些」）——二选一")
	}
	return AgentSpec{
		Name:          f.Name,
		Description:   f.Description,
		Tools:         f.Tools,
		ExcludeTools:  f.ExcludeTools,
		Skills:        f.Skills,
		ExcludeSkills: f.ExcludeSkills,
		Model:         f.Model,
		Prompt:        strings.TrimSpace(strings.Join(lines[end+1:], "\n")),
	}, nil
}

// ModelInstance 是解析器按 ref 交出的成品（T3-1b）：Chat = 客户端实例（子代理 loop 用它发请求）、
// Ref = 解析产物的规范 ref（帧/行的 model 值取它）、Protocol = 协议名（drain 按它选 translator——
// 子代理模型可能与主 worker 不同家）。
type ModelInstance struct {
	Chat     model.BaseChatModel
	Ref      string
	Protocol string
}

// ModelResolver 按 ref 解析模型实例。实现归 config.ModelRegistry（进程内懒加载缓存表，19v6-05 §4）；
// 接口定义在 runengine 侧、由 main 装配时适配——runengine 不 import config。
type ModelResolver interface {
	Get(ctx context.Context, ref string) (ModelInstance, error)
}

// isInheritRef 认「显式继承」的三种拼写（19v6-05 §4 写法二）：default / inherit / 继承；
// 比较前先 trim、ASCII 两词大小写不敏感（「继承」无大小写、原样比）。
func IsInheritRef(ref string) bool {
	switch strings.ToLower(ref) {
	case "default", "inherit", "继承":
		return true
	}
	return false
}

// agentModelEntry 是一个 agent 的模型身份（T3-1b）。ref = 生效 ref（帧/行 model 字段的值）；
// translate = 该 agent 协议对应的 chunk 翻译器——drain 按它翻译该 agent 的输出流：
// 厂商差异全在 translator 层，子代理与主 worker 不同家时各用各的（现三家翻译器同读 Content，
// 某家字段一旦分叉、只改对应那一个）。
type AgentModelEntry struct {
	Ref       string
	Translate Translator
}

// agentModelEntry 是旧名（包内调用方继续用未导出别名零改动成本高，直接改字段名）。
type agentModelEntry = AgentModelEntry

// agentModelTable 是本 run 的「agent 名 → 模型身份」表：BeforeAgent 扫盘装配时逐个写入装载成功的
// 规格；root（""）条目由 worker 建表时预置（主 ref + 主 translator）。worker 写帧 / drain 时按
// event.AgentName 查。传递形态 = ctx 携带：填与读同 goroutine——agent.Run 内 getRunFunc →
// applyBeforeAgent 是**同步**先跑的（eino v0.9.21 chatmodel.go），事件流出时表已齐；锁只是兜底，
// 防 eino 后续版本把装载挪出同步路径。
type agentModelTable struct {
	mu      sync.RWMutex
	entries map[string]agentModelEntry
}

func newAgentModelTable(rootRef string, rootTranslate Translator) *agentModelTable {
	return &agentModelTable{entries: map[string]agentModelEntry{"": {Ref: rootRef, Translate: rootTranslate}}}
}

func (t *agentModelTable) set(name string, e agentModelEntry) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.entries[name] = e
}

// entryFor 按 agent 名取条目（"" = root）；查不到回落 root 条目——子代理事件只可能来自装载成功的
// 规格（表条目与 AgentTool 同点写入），查不到即装配异常：translator 回落保帧不炸（异常态本身
// 仍可见于装载日志——该 agent 名不在 loaded 名单里）。
func (t *agentModelTable) entryFor(agent string) agentModelEntry {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if e, ok := t.entries[agent]; ok {
		return e
	}
	return t.entries[""]
}

// lookupStrict 按 agent 名取生效 ref，查不到不回落（ok=false）——web_search 的严格读
// （doc/22 §4）：表坏时走 entryFor 的回落会把子代理的搜索静默打去主模型厂商。
func (t *agentModelTable) lookupStrict(agent string) (string, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	e, ok := t.entries[agent]
	return e.Ref, ok
}

// agentModelTableKey 是 ctx 携带身份表的私有 key 类型（context key 的防撞车惯例）。
type agentModelTableKey struct{}

func withAgentModelTable(ctx context.Context, t *agentModelTable) context.Context {
	return context.WithValue(ctx, agentModelTableKey{}, t)
}

func agentModelTableFrom(ctx context.Context) *agentModelTable {
	t, _ := ctx.Value(agentModelTableKey{}).(*agentModelTable)
	return t
}

// agentSpecHandler 是装载 handler：BeforeAgent 每 Run 扫一次盘，把规格的装配输入解析进壳
// （subagentShell，实例推迟到每次委派）追加进 runCtx.Tools。
// 入口快照 base = runCtx.Tools：此刻池里只有基座工具（本 handler 是唯一往池里加委派工具的），
// 子代理继承父池时取它 = 天然禁嵌套。
// T3-3 起委派工具出池前过 delegationTool 包壳（并发闸 + 回传裁剪）——sem/returnCap 由 NewWorker 造好注入。
// M5 起规格正文后接笔记快照段（Instruction = spec.Prompt + "\n\n" + 快照段，与主代理同一份，
// 见 BeforeAgent 顶部的读一次说明）。

// resolveToolPool 按规格的工具面四态解析子代理的工具池（操作定义真源 doc/26 §3）：
//   - Tools == nil 且 ExcludeTools == nil（两行都没写）→ 继承父池快照（拷贝一份，调用方后续 append 不串扰）
//   - Tools 指向空切片（写了 tools: []）→ 空集
//   - Tools 指向非空切片（写了 tools: [a, b]）→ 按名映射，未知名报错带可选名单
//   - ExcludeTools 非 nil（写了 exclude_tools: [a]；与 tools: 互斥，同写已在 parse 层拒）→
//     继承父池减去列出的名字，见 excludeFromPool
//
// 名称空间四态同一个 = base（入口快照，此刻还没有任何委派工具 ⇒ 天然禁嵌套，
// 写 exclude_tools: [coder] 是未知名、拒载）。白名单档额外认保留名 tool_search：
// 它由子代理自己的 toolSearchHandler 装入，本函数只负责不把它当未知名。
func ResolveToolPool(ctx context.Context, spec AgentSpec, base []tool.BaseTool) ([]tool.BaseTool, error) {
	if spec.Tools == nil {
		if spec.ExcludeTools == nil {
			return append([]tool.BaseTool(nil), base...), nil
		}
		return excludeFromPool(ctx, base, *spec.ExcludeTools)
	}
	if len(*spec.Tools) == 0 {
		return nil, nil
	}
	byName, names := PoolIndex(ctx, base)
	pool := make([]tool.BaseTool, 0, len(*spec.Tools))
	for _, name := range *spec.Tools {
		if name == toolSearchToolName {
			continue // 保留名：不在 base，由子代理自己的 toolSearchHandler 装入
		}
		if name == TaskSubmitToolName {
			continue // 保留名：Task 执行者装配在规格过滤之后追加，不在 base
		}
		t, ok := byName[name]
		if !ok {
			options := append(append([]string(nil), names...), toolSearchToolName, TaskSubmitToolName)
			return nil, fmt.Errorf("tools 列了未知名 %q（可选: %s）", name, strings.Join(options, ", "))
		}
		pool = append(pool, t)
	}
	return pool, nil
}

// specWantsToolSearch 是子代理要 tool_search 的唯一判据：显式写进 tools:。
// 继承档与 exclude_tools 档不自动加——入口快照 base 本就不含 tool_search，
// 这类子代理拿不到检索工具，其 MCP 工具照旧全部 direct 声明，不出现「有目录无检索」的半边天。
func specWantsToolSearch(spec AgentSpec) bool {
	if spec.Tools == nil {
		return false
	}
	for _, name := range *spec.Tools {
		if name == toolSearchToolName {
			return true
		}
	}
	return false
}

// poolIndex 按 Info().Name 给父池建索引，同时保序带出名字表（两条「未知名」报错的可选名单用它）。
// 第三态与第四态共用这一份——两处各写一遍 Info() 循环就会各自腐化。
// Info 失败的工具跳过（与第三态既有行为一致：它进不了可选名单，也就无从被挑中或排除）。
func PoolIndex(ctx context.Context, base []tool.BaseTool) (map[string]tool.BaseTool, []string) {
	byName := make(map[string]tool.BaseTool, len(base))
	names := make([]string, 0, len(base))
	for _, t := range base {
		info, err := t.Info(ctx)
		if err != nil {
			continue
		}
		byName[info.Name] = t
		names = append(names, info.Name)
	}
	return byName, names
}

// excludeFromPool 是第四态：父池减去 drop 里的名字，其余**按父池顺序**原样带出
// （结果序是池序不是排除项序），元素与父池是同一个工具对象——不换壳，与 doc/21 H4 同判据。
// 空列表 = 零排除 = 与不写同结果（显式表态「已看过、一个不排除」是合法配置，不报错）。
// 排除项里有一个名字父池没有 → 报错：不报就是护栏最哑的失效方式——bash 拼成 bashh 被悄悄忽略，
// 规格文件看起来已经挡住了，子代理照旧能跑命令。
func excludeFromPool(ctx context.Context, base []tool.BaseTool, drop []string) ([]tool.BaseTool, error) {
	if len(drop) == 0 {
		return append([]tool.BaseTool(nil), base...), nil
	}
	byName, names := PoolIndex(ctx, base)
	skip := make(map[string]bool, len(drop))
	for _, name := range drop {
		if _, ok := byName[name]; !ok {
			return nil, fmt.Errorf("exclude_tools 列了未知名 %q（可选: %s）", name, strings.Join(names, ", "))
		}
		skip[name] = true
	}
	pool := make([]tool.BaseTool, 0, len(base))
	for _, t := range base {
		info, err := t.Info(ctx)
		if err != nil || skip[info.Name] {
			continue
		}
		pool = append(pool, t)
	}
	return pool, nil
}

// dropMemoryAndSearchTools 从子代理入口快照里剔掉 memory 与 search_memory。
// 工具名是记忆包的公开形状；过滤留在主循环，不 import 记忆包。
func dropMemoryAndSearchTools(ctx context.Context, tools []tool.BaseTool) []tool.BaseTool {
	out := make([]tool.BaseTool, 0, len(tools))
	for _, t := range tools {
		info, err := t.Info(ctx)
		if err != nil {
			out = append(out, t)
			continue
		}
		if info.Name == "memory" || info.Name == "search_memory" {
			continue
		}
		out = append(out, t)
	}
	return out
}
