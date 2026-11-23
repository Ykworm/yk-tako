// 本文件是 Flow 终态结果的发布器（方案真源 = doc/89 §2.1/§2.2）。
//
// 业务链路：Flow succeeded 的终态事务（flow_steps.go flowFinishSucceeded）同事务置
// result_publish_status='pending' → 本文件把它发布成项目 content/ 下一个人话命名的
// .md 文件（元信息头 + 正文：终值 JSON 顶层非空字符串 report_md 用它，否则 pretty-printed
// JSON 兜底）→ published + result_path；写盘失败落 blocked + result_publish_error，
// 等详情页「重新发布」（POST /api/flows/:id/republish → pending，reconcile 领走）。
//
// 多副本纪律（AGENTS.md「闸放数据库不放进程」）：并发双发布的防重靠单行 CAS
// （pending/blocked → publishing 的 UPDATE，RowsAffected 就是闸），不是靠进程互斥；
// 两个副本同时 reconcile 也只有一个能抢到。幂等靠文件头第 3 行
// `Flow: \`<flowId>\`` 的逐字比对——同一 flowId 的文件已存在 = 已发布，直接置
// published 复用该路径，不重复建文件。文件写入走 atomicWriteFile（temp+rename），
// 读者只见完整旧版或完整新版。
package runengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// errFlowResultNameExhausted：同日同标题的候选名 -1…-99 全被别的 Flow（或无 flowId 头
// 的用户文件）占住。落 blocked 等人工处理（挪走文件后 republish），不无限递增。
var errFlowResultNameExhausted = errors.New("结果文件名候选耗尽（-99）")

// flowResultHeaderIDRE 从已发布文件的头里找回 flowId（doc/89 §2.2：第 3 行
// `Flow: \`<flowId>\``）。幂等判定与「这份文件是不是本 Flow 发的」都靠它。
var flowResultHeaderIDRE = regexp.MustCompile("(?m)^Flow: `(fl_[0-9A-Za-z]+)`")

// fileRefLogText 是交付 run 的 file_ref 日志行 text（doc/89 §2.3，键序 path→title 即契约）。
// 已发布写 {"path":…,"title":…}；未发布（pending/blocked/空，罕见竞态）只写 {"status":"pending"}，
// 前端不渲染文件行，reply 照常说明结果在详情页。
type fileRefLogText struct {
	Path   string `json:"path,omitempty"`
	Title  string `json:"title,omitempty"`
	Status string `json:"status,omitempty"`
}

// flowResultTitle 把 Flow 目标变成文件标题（doc/89 §2.2）：truncateTitle 截 80 字
// （与会话标题、Flow 卡同一来源，三处一致）→ 删掉文件名非法字符（路径分隔符、跨平台
// 保留字、反引号）与控制字符 → 连续空白合一并 trim → 去点开头（. 开头是隐藏文件）；
// 空结果回退 flow-result。标题永不进路径分隔符——物理路径永远由程序从 content 根拼出。
func flowResultTitle(goal string) string {
	title := truncateTitle(goal)
	var b strings.Builder
	space := false
	for _, r := range title {
		if r < 0x20 || r == 0x7f {
			space = true
			continue
		}
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|', '`':
			space = true
			continue
		}
		if r == ' ' || r == '\t' {
			space = true
			continue
		}
		if b.Len() == 0 && space {
			space = false // 前导空白不变成分隔符，直接丢弃
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	out := strings.TrimLeft(b.String(), ".")
	out = strings.TrimSpace(out)
	if out == "" {
		return "flow-result"
	}
	return out
}

// flowResultFileName 是发布文件的逻辑路径：<完成日本地日期>-<标题>.md（doc/89 §2.2）。
// 日期取 finishedAt 的本地日期（与 finishedAt 展示口径一致，不做 UTC 换算）。
func flowResultFileName(finishedAt time.Time, title string) string {
	return finishedAt.Format("2006-01-02") + "-" + title + ".md"
}

// flowResultMarkdown 生成发布文件的全部字节（doc/89 §2.2，两段）：
//
//  1. 固定元信息头（字节逐字钉住——第 3 行的 flowId 是幂等判定与溯源的依据）；
//  2. 正文：终值先过 parseStrictJSONText（与终态事务同一严格校验）；顶层对象的非空
//     字符串 report_md 用它（脚本作者的人话报告约定），否则 ```json 代码块包
//     MarshalIndent 全量兜底——任何形状的结果都能落成文件，只是好看程度不同。
func flowResultMarkdown(f FlowRun) ([]byte, error) {
	if f.FinalResult == nil || *f.FinalResult == "" {
		return nil, fmt.Errorf("flow %s 没有最终结果，不能发布", f.ID)
	}
	v, _, err := parseStrictJSONText(*f.FinalResult, flowMaxJSONDepth)
	if err != nil {
		return nil, fmt.Errorf("flow %s 最终结果不是合法 JSON：%w", f.ID, err)
	}
	body := ""
	if m, ok := v.(map[string]any); ok {
		if rm, ok := m["report_md"].(string); ok && strings.TrimSpace(rm) != "" {
			body = strings.TrimSpace(rm)
		}
	}
	if body == "" {
		pretty, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return nil, fmt.Errorf("flow %s 结果编码失败：%w", f.ID, err)
		}
		body = "```json\n" + string(pretty) + "\n```"
	}
	finishedAt := time.Now()
	if f.FinishedAt != nil && !f.FinishedAt.IsZero() {
		finishedAt = *f.FinishedAt
	}
	// 目标原文单行化（换行/制表折成空格），保证头 5 行结构不被 goal 里的换行打破。
	goal := strings.Join(strings.Fields(f.Goal), " ")
	return []byte("# " + flowResultTitle(f.Goal) + "\n\n" +
		"Flow: `" + f.ID + "`\n" +
		"目标: " + goal + "\n" +
		"终态: " + f.Status + "\n" +
		"完成时间: " + finishedAt.Format(time.RFC3339) + "\n" +
		"来源 run: `" + string(f.SourceRunID) + "`\n\n" +
		"---\n\n" +
		body + "\n"), nil
}

// flowResultUniqueName 从候选基名起步找空位（doc/89 §2.2 同日同名冲突规则）：
// taken(name) 返回 (头里的 flowId, 是否已存在)；已存在且 flowId 相同 = 本 Flow 已发布
// （幂等，already=true）；已存在但不同（或没有 flowId 头，那是用户文件）→ 追加 -2、-3…
// 永不覆盖已有文件。99 个候选全占 → errFlowResultNameExhausted（落 blocked）。
func flowResultUniqueName(taken func(name string) (string, bool), base, flowID string) (name string, already bool, err error) {
	const maxCandidates = 99
	stem := strings.TrimSuffix(base, ".md")
	for i := 1; i <= maxCandidates; i++ {
		candidate := base
		if i > 1 {
			candidate = fmt.Sprintf("%s-%d.md", stem, i)
		}
		id, exists := taken(candidate)
		if !exists {
			return candidate, false, nil
		}
		if id == flowID {
			return candidate, true, nil
		}
	}
	return "", false, errFlowResultNameExhausted
}

// publishFlowResult 把 succeeded Flow 的结果发布进项目 content/（doc/89 §2.1）。
//
// 返回约定（调用方据 changed 决定要不要发 flows_changed）：
//
//	(false, "", nil)：CAS 没抢到（他人已领/已发布），调用方静默退出；
//	(true, path, nil)：落 published（新写或幂等复用），path 是逻辑路径；
//	(true, "", err)：落 blocked，err 是已入库的单行原因（调用方只记日志，不上抛）。
//
//	失败路径（读不到行、状态非 succeeded、无结果、写盘失败、候选耗尽）一律落 blocked——
//	除了前置校验在 CAS 之前的：那些还没抢到发布权，直接回错不变态。
func (s *Store) publishFlowResult(ctx context.Context, flowID string) (changed bool, path string, err error) {
	var f FlowRun
	if err := s.db.WithContext(ctx).Where("id = ?", flowID).Take(&f).Error; err != nil {
		return false, "", err
	}
	if f.Status != flowStatusSucceeded {
		return false, "", fmt.Errorf("flow %s 状态是 %s，不能发布结果", flowID, f.Status)
	}
	if f.FinalResult == nil || *f.FinalResult == "" {
		return false, "", fmt.Errorf("flow %s 没有最终结果，不能发布", flowID)
	}
	// CAS 抢占（多副本防重闸）：只有从 pending/blocked 翻到 publishing 的执行者写文件。
	res := s.db.WithContext(ctx).Exec(
		`UPDATE flow_runs SET result_publish_status = 'publishing', result_publish_error = '', updated_at = now()
		  WHERE id = ? AND result_publish_status IN ('pending', 'blocked')`, flowID)
	if res.Error != nil {
		return false, "", res.Error
	}
	if res.RowsAffected == 0 {
		return false, "", nil
	}
	md, err := flowResultMarkdown(f)
	if err != nil {
		return s.blockFlowResult(ctx, flowID, err)
	}
	contentDir, _, err := ensureProjectLayout(s.workspaceRoot, f.TenantID, f.WorkspaceID)
	if err != nil {
		return s.blockFlowResult(ctx, flowID, err)
	}
	finishedAt := time.Now()
	if f.FinishedAt != nil && !f.FinishedAt.IsZero() {
		finishedAt = *f.FinishedAt
	}
	base := flowResultFileName(finishedAt, flowResultTitle(f.Goal))
	taken := func(name string) (string, bool) {
		b, rerr := os.ReadFile(filepath.Join(contentDir, name))
		if rerr != nil {
			return "", false // 不存在（或暂时读不到）= 空位；真写不进会在写盘时报 blocked
		}
		m := flowResultHeaderIDRE.FindSubmatch(b)
		if m == nil {
			return "", true // 占了名但没有 flowId 头——那是用户文件，永不去覆盖
		}
		return string(m[1]), true
	}
	name, already, err := flowResultUniqueName(taken, base, f.ID)
	if err != nil {
		return s.blockFlowResult(ctx, flowID, err)
	}
	if already {
		// 幂等命中：目标文件已存在且头里的 flowId 是本 Flow——重复驱动不重复建文件。
		if err := s.db.WithContext(ctx).Exec(
			`UPDATE flow_runs SET result_publish_status = 'published', result_path = ?, result_publish_error = '', updated_at = now()
			  WHERE id = ? AND result_publish_status = 'publishing'`, name, flowID).Error; err != nil {
			return false, "", err
		}
		log.Printf("flow %s result publish: 已存在同 flowId 文件，复用 %s", flowID, name)
		return true, name, nil
	}
	if err := atomicWriteFile(filepath.Join(contentDir, name), md, 0o644); err != nil {
		return s.blockFlowResult(ctx, flowID, err)
	}
	if err := s.db.WithContext(ctx).Exec(
		`UPDATE flow_runs SET result_publish_status = 'published', result_path = ?, result_publish_error = '', updated_at = now()
		  WHERE id = ? AND result_publish_status = 'publishing'`, name, flowID).Error; err != nil {
		return false, "", err
	}
	log.Printf("flow %s result published: %s", flowID, name)
	return true, name, nil
}

// blockFlowResult 把发布失败落 blocked（doc/89 §2.1：失败可见、不重试死循环）：
// 原因是单行、≤200 字符的机器文案；调用方只记日志。CAS 条件挂 'publishing'——
// 没抢到发布权的行不该被别人的失败改写。
func (s *Store) blockFlowResult(ctx context.Context, flowID string, cause error) (bool, string, error) {
	reason := oneLineReason(cause, 200)
	if err := s.db.WithContext(ctx).Exec(
		`UPDATE flow_runs SET result_publish_status = 'blocked', result_publish_error = ?, updated_at = now()
		  WHERE id = ? AND result_publish_status = 'publishing'`, reason, flowID).Error; err != nil {
		return false, "", err
	}
	log.Printf("flow %s result publish blocked: %s", flowID, reason)
	return true, "", errors.New(reason)
}

// oneLineReason 把错误原因收成单行短文案（换行/制表折空格、按 rune 截断）：
// result_publish_error 进详情页展示，多行会打破错误体的展示结构。
func oneLineReason(cause error, maxRunes int) string {
	one := strings.Join(strings.Fields(cause.Error()), " ")
	r := []rune(one)
	if len(r) <= maxRunes {
		return one
	}
	return string(r[:maxRunes])
}
