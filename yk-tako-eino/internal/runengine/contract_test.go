package runengine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"

	"yk-tako-eino/internal/httpapi"
)

// 这个文件是**契约字节的快闸**：钉住信封、session/frames/log 三个响应体、帧 kind 词表、
// 关键业务码、工具分档现状。
//
// 为什么要有它：19v6-04 的期望字节原先只有一份人读散文，改契约字节后「跑歪了不会红」——
// go test 里没有这份断言，唯一的防线是人当时在不在场。现在分两层：
//
//	快闸（本文件）：不打模型、不用 API Key、不依赖 PG/Redis —— 每拍收尾的 go test 就跑它；
//	活体（scripts/acceptance/）：真起引擎、真跑一轮 —— 见 scripts/acceptance/README.md。
//
// 下面的期望字节**不是手写的**，是 2026-10-22 从活引擎实跑抄下来的：
//
//	GET /api/sessions/{sid}
//	{"code":0,"message":"","data":{"liveRunId":"","runlogOffset":2,"lastRunStatus":"complete","lastRunId":"r_…","workspaceId":null}}
//	GET /api/runs/{rid}/frames?eventOffset=0
//	{"code":0,"message":"","data":{"frames":[{"eventOffset":1,"kind":"start","agent":"","model":"","messageId":"m_v6"},…],"nextOffset":4,"status":"done"}}
//	GET /api/sessions/{sid}/log?runlogOffset=0
//	{"code":0,"message":"","data":{"rows":[{"runlogOffset":1,"runId":"r_…","role":"user","agent":"","model":"","messageId":"m_v6","text":"只回复 ok"},…],"nextOffset":2}}

// mustJSON 在 worker_test.go 里已有（同包共用），这里不重复定义。

// TestContractEnvelopeBytes 钉住信封三字段的**顺序**（code → message → data）与失败体形状。
//
// 顺序是契约的一部分：页面拦截器按 code 分支，前端「拆包跟着改」只拆一次（doc/40 §1）。
func TestContractEnvelopeBytes(t *testing.T) {
	got := mustJSON(t, httpapi.Envelope{Code: 0, Message: "", Data: nil})
	const want = `{"code":0,"message":"","data":null}`
	if got != want {
		t.Fatalf("信封字节 = %s\nwant %s", got, want)
	}
	// 失败体：data 为 null 时**键仍然在**（页面按 code 分支，不靠字段在不在）。
	got = mustJSON(t, httpapi.Envelope{Code: 112001, Message: "找不到这场会话", Data: nil})
	const wantFail = `{"code":112001,"message":"找不到这场会话","data":null}`
	if got != wantFail {
		t.Fatalf("失败信封字节 = %s\nwant %s", got, wantFail)
	}
}

// TestContractSessionResponseBytes 钉住 GET /api/sessions/{id} 的 data 字段序。
//
// 五字段顺序 = doc/30 §8.4 契约字节序（liveRunId → runlogOffset → lastRunStatus → lastRunId → workspaceId）。
// 少一个、多一个、换个位置，都是契约漂移。
func TestContractSessionResponseBytes(t *testing.T) {
	got := mustJSON(t, sessionResponse{
		LiveRunID:     "",
		RunlogOffset:  2,
		LastRunStatus: "complete",
		LastRunID:     "r_01M5FWGHGYFKM836A692ZB7F31",
		WorkspaceID:   nil,
	})
	const want = `{"liveRunId":"","runlogOffset":2,"lastRunStatus":"complete","lastRunId":"r_01M5FWGHGYFKM836A692ZB7F31","workspaceId":null}`
	if got != want {
		t.Fatalf("session 字节 = %s\nwant %s", got, want)
	}
}

// TestContractFramesResponseBytes 钉住 frames 响应体与单帧的字节（19v6-01 §2）。
func TestContractFramesResponseBytes(t *testing.T) {
	got := mustJSON(t, framesResponse{
		Frames: []Frame{
			{EventOffset: 1, Kind: "start", MessageID: "m_v6"},
			{EventOffset: 2, Kind: "delta", Model: "deepseek/deepseek-flash", Text: "ok"},
			{EventOffset: 4, Kind: "terminal", Status: "complete"},
		},
		NextOffset: 4,
		Status:     "done",
	})
	const want = `{"frames":[{"eventOffset":1,"kind":"start","agent":"","model":"","messageId":"m_v6"},` +
		`{"eventOffset":2,"kind":"delta","agent":"","model":"deepseek/deepseek-flash","text":"ok"},` +
		`{"eventOffset":4,"kind":"terminal","agent":"","model":"","status":"complete"}],"nextOffset":4,"status":"done"}`
	if got != want {
		t.Fatalf("frames 字节 = %s\nwant %s", got, want)
	}
}

// TestContractUsageFrameBytes 钉住 usage 帧的五个数值列与顺序（doc/27 §4a）。
//
// 账单缺失不发帧、不发 0 —— 所以这里是「有值时」的形状。
func TestContractUsageFrameBytes(t *testing.T) {
	got := mustJSON(t, Frame{
		EventOffset: 3, Kind: "usage", Model: "deepseek/deepseek-flash",
		PromptTokens: 3932, CompletionTokens: 2, TotalTokens: 3934, Window: 256000,
	})
	const want = `{"eventOffset":3,"kind":"usage","agent":"","model":"deepseek/deepseek-flash",` +
		`"promptTokens":3932,"completionTokens":2,"totalTokens":3934,"window":256000}`
	if got != want {
		t.Fatalf("usage 帧字节 = %s\nwant %s", got, want)
	}
}

// TestContractReasoningFrameBytes 钉住 reasoning 帧的字节形状（19v6-01 §2，2026-11-23 新增）。
//
// 期望字节取自一次真实运行（deepseek/deepseek-reasoner，2026-11-23 隔离引擎 8943 实跑）里的一条真帧：
// 字段序与 delta 同款（eventOffset → kind → agent → model → text），无 messageId；
// agent 空 = root，model = 产思考的生效 ref。text 是**增量片段**（客户端 += 追加），
// 只进 runlive、不落库、不计入 box.addFrames（见 19v6-04 用例 97）。
func TestContractReasoningFrameBytes(t *testing.T) {
	got := mustJSON(t, Frame{
		EventOffset: 2, Kind: "reasoning", Model: "deepseek/deepseek-reasoner", Text: "The",
	})
	const want = `{"eventOffset":2,"kind":"reasoning","agent":"","model":"deepseek/deepseek-reasoner","text":"The"}`
	if got != want {
		t.Fatalf("reasoning 帧字节 = %s\nwant %s", got, want)
	}
}

// TestContractLogResponseBytes 钉住 runlog 响应体与行字节（19v6-01 §3）。
func TestContractLogResponseBytes(t *testing.T) {
	rows := []Row{
		{RunlogOffset: 1, RunID: "r_01M5FWGHGYFKM836A692ZB7F31", Role: "user", MessageID: "m_v6", Text: "只回复 ok"},
		{RunlogOffset: 2, RunID: "r_01M5FWGHGYFKM836A692ZB7F31", Role: "assistant", Model: "deepseek/deepseek-flash", Text: "ok",
			Usage: &UsageBill{PromptTokens: 3932, CompletionTokens: 2, TotalTokens: 3934, Window: 256000}},
	}
	got := mustJSON(t, logResponse{Rows: rows, NextOffset: 2})
	const want = `{"rows":[{"runlogOffset":1,"runId":"r_01M5FWGHGYFKM836A692ZB7F31","role":"user","agent":"","model":"","messageId":"m_v6","text":"只回复 ok"},` +
		`{"runlogOffset":2,"runId":"r_01M5FWGHGYFKM836A692ZB7F31","role":"assistant","agent":"","model":"deepseek/deepseek-flash","text":"ok",` +
		`"usage":{"promptTokens":3932,"completionTokens":2,"totalTokens":3934,"window":256000}}],"nextOffset":2}`
	if got != want {
		t.Fatalf("log 字节 = %s\nwant %s", got, want)
	}
}

// TestContractLogQuestionSegmentsBytes 钉住含提问 run 的 assistant 行分段形状（planning §3.1）：
// segments 紧跟账单字段；无分段的行字节见上一条（不写该键）。
func TestContractLogQuestionSegmentsBytes(t *testing.T) {
	got := mustJSON(t, Row{
		RunlogOffset: 3, RunID: "r_1", Role: "assistant", Model: "deepseek/deepseek-flash",
		Text:     "先问一下。好的。",
		Usage:    &UsageBill{PromptTokens: 1, CompletionTokens: 2, TotalTokens: 3},
		Segments: []RunlogSegment{{End: 5, ToolCallID: "call_ask_1"}},
	})
	const want = `{"runlogOffset":3,"runId":"r_1","role":"assistant","agent":"","model":"deepseek/deepseek-flash",` +
		`"text":"先问一下。好的。","usage":{"promptTokens":1,"completionTokens":2,"totalTokens":3},` +
		`"segments":[{"end":5,"toolCallId":"call_ask_1"}]}`
	if got != want {
		t.Fatalf("分段行字节 = %s\nwant %s", got, want)
	}
}

// TestContractQuestionViewBytes 钉住 questions 响应行的字段序与新增字段（planning §3.3）：
// toolCallId 在 runId 之后；answer 对所有 kind 回放。
func TestContractQuestionViewBytes(t *testing.T) {
	got := mustJSON(t, questionView{
		QuestionID: "qs_1", RunID: "r_1", ToolCallID: "call_ask_1", Kind: "question",
		Question: "选 A 还是 B？", Status: "answered", Answer: "A",
		CreatedAt: time.Unix(0, 0).UTC(),
	})
	const want = `{"questionId":"qs_1","runId":"r_1","toolCallId":"call_ask_1","kind":"question",` +
		`"question":"选 A 还是 B？","status":"answered","answer":"A","createdAt":"1970-01-01T00:00:00Z"}`
	if got != want {
		t.Fatalf("question 行字节 = %s\nwant %s", got, want)
	}
	// Task 问题设了截止时间才多出 expiresAt（doc/72 §4.5）；普通会话行字节不变。
	exp := time.Unix(86400, 0).UTC()
	got = mustJSON(t, questionView{
		QuestionID: "qs_2", RunID: "r_1", ToolCallID: "call_ask_2", Kind: "question",
		Question: "选 A 还是 B？", Status: "pending", CreatedAt: time.Unix(0, 0).UTC(), ExpiresAt: &exp,
	})
	const wantExpires = `{"questionId":"qs_2","runId":"r_1","toolCallId":"call_ask_2","kind":"question",` +
		`"question":"选 A 还是 B？","status":"pending","createdAt":"1970-01-01T00:00:00Z",` +
		`"expiresAt":"1970-01-02T00:00:00Z"}`
	if got != wantExpires {
		t.Fatalf("Task 问题行字节 = %s\nwant %s", got, wantExpires)
	}
}

// TestContractBusinessCodes 钉住 doc/40 §4 业务码表里的关键码值。
//
// 码值是**契约**：前端按 code 分支（登录过期 111104、会话忙 112101、找不到会话 112001……）。
// 码值变了而页面没跟着改，页面会静默走进错分支——所以这里逐个钉死。
func TestContractBusinessCodes(t *testing.T) {
	cases := []struct {
		name string
		got  int
		want int
	}{
		{"成功", codeOK, 0},
		{"请求格式不对", codeBadJSON, 111001},
		{"请求参数不对", codeBadInput, 111002},
		{"联网方式不合法", codeBadNetworkMode, 111006},
		{"缺 token", codeMissingToken, 111102},
		{"token 过期", codeTokenExpired, 111104},
		{"模型不可用", codeModelUnavailable, 111408},
		{"找不到会话", codeSessionMissing, 112001},
		{"找不到 run", codeRunMissing, 112002},
		{"会话正在跑", codeSessionRunning, 112101},
		{"不可续跑", codeNotResumable, 112102},
		{"续跑次数用尽", codeResumeExhausted, 112104},
		{"找不到项目", codeWorkspaceMissing, 114001},
		{"找不到提问", codeQuestionMissing, 115002},
		{"提问已答过", codeQuestionAnswered, 115101},
		// 114004「项目正忙」已退役（2026-10-22，项目闸随跨成员共享项目一起取消，doc/42）——
		// 同项目并发不再被拒，改由文件级防护兜（flock + 写前指纹比对）。
		{"默认项目不能删", codeWorkspaceDefault, 114005},
		{"活 run 不能删", codeSessionBusy, 114007},
		{"记忆模式不提供观测口", codeMemoryMode, 118001},
		{"找不到任务", codeTaskMissing, 117001},
		{"找不到编排组", codeOrchMissing, 117002},
		{"计划不合法", codePlanInvalid, 117101},
		{"幂等键冲突", codePlanConflict, 117102},
		{"任务不可恢复", codeTaskNotResumable, 117103},
		{"任务已结束", codeTaskFinished, 117104},
		{"编排组已结束", codeOrchFinished, 117105},
		{"计划版本过期", codeRevisionStale, 117106},
		{"编排组不可修订", codeNotRevisable, 117107},
		{"修订键命令冲突", codeRevisionConflict, 117108},
		{"提问已过期", codeQuestionExpired, 115102},
		{"工作区配置不合法", codeWorkspaceConfigInvalid, 117111},
		{"任务不可重新发布", codeTaskNotRepublishable, 117112},
		{"项目正在发布结果", codeWorkspacePublishing, 117113},
		{"项目还有未完成的工作", codeWorkspaceUnfinishedFlow, 120205},
		{"找不到联网审批", codeNetApprovalMissing, 120301},
		{"联网审批 decision 不合法", codeNetDecisionBad, 120302},
		{"联网审批已决定", codeNetApprovalDecided, 120303},
		{"找不到命令", codeJobMissing, 117117},
		{"命令不可停止", codeJobNotStoppable, 117118},
		{"供应商不合法", codeProviderUnknown, 121010},
		{"档位不在档位表", codeReasoningBadLevel, 121011},
		{"网络工具配置不合法", codeWebToolsBad, 121012},
		{"内部错误", codeInternal, 111901},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s 码 = %d, want %d", c.name, c.got, c.want)
		}
	}
}

// TestContractFrameKindVocabulary 钉住帧 kind 的**词表**：十种，不多不少。
//
// kind 是事件流的基本词汇表（19v6-01 §2）：客户端按 kind 分派渲染。
// 加一种 kind 而不同步契约文档，客户端就会撞上没见过的分支——所以这里扫生产代码里
// 所有 `Kind: "…"` 字面量，跟词表对账。少了（改没了）或多了一种都红。
// 只认 Frame 字面量上的 kind —— 别的结构体也有 Kind 字段（租户的 kind = personal/team，
// 那不是帧 kind）。
var frameKindRE = regexp.MustCompile(`Frame\{Kind:\s*"([a-z_]+)"`)

func TestContractFrameKindVocabulary(t *testing.T) {
	want := []string{"delta", "question", "reasoning", "resume", "start", "task", "terminal", "tool_call", "tool_result", "usage"}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("读包目录失败：%v", err)
	}
	found := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("读 %s 失败：%v", name, err)
		}
		for _, m := range frameKindRE.FindAllStringSubmatch(string(b), -1) {
			found[m[1]] = true
		}
	}
	got := make([]string, 0, len(found))
	for k := range found {
		got = append(got, k)
	}
	sort.Strings(got)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("帧 kind 词表 = %v\nwant %v（加了一种 kind 或改没了，都得同步 19v6-01 §2 与本测试）", got, want)
	}
}

// TestContractToolTiering 钉住工具分档的**现状**：deferred 档只收 mcp__ 前缀，一手工具每轮全量声明。
//
// 这不是「已完成」的断言，是「现状如此」的断言——它防的是
// 那条「进度误会」记录第 1 条记的误会：以为工具说明已经隔着 tool_search 检索，
// 其实只有 MCP 档隔着，一手工具（get_time、文件工具族、bash、memory、search_history、web_search…）
// 仍是 direct 档，每轮全量声明（19v6-06 §3）。
//
// 要改成「一手工具也进 deferred 档」时，先改 19v6-06 与那份「进度误会」记录，再改这里。
func TestContractToolTiering(t *testing.T) {
	if deferredToolPrefix != "mcp__" {
		t.Fatalf("deferred 前缀 = %q, want \"mcp__\"", deferredToolPrefix)
	}
	deferred := []string{"mcp__fs__read_file", "mcp__anything__tool"}
	for _, n := range deferred {
		if !isDeferredTool(n) {
			t.Errorf("%s 应属 deferred 档", n)
		}
	}
	direct := []string{
		"get_time", "bash",
		"write_file", "read_text_file", "edit_file", "list_directory", "search_files",
		"memory", "search_memory", "search_dialogue", "search_history", "web_search", "web_fetch",
	}
	for _, n := range direct {
		if isDeferredTool(n) {
			t.Errorf("%s 应属 direct 档（每轮全量声明）", n)
		}
	}
}

// TestContractStreamEventBytes 钉住 SSE 事件帧的 data 字节（doc/46 §3.3 用例 9）。
//
// 键序 seq → type → id → at 是契约的一部分：前端 EventSource 收到后按 type 分派失效
// （web/src/mutation.ts 的 dispatch）。下面的字节不是手写的，是 2026-10-23 从活引擎实跑抄的：
//
//	GET /api/events（curl -N 挂读）后 DELETE /api/sessions/{sid}，收到的帧：
//	id: 1792737898948-0
//	data: {"seq":"1792737898948-0","type":"session_deleted","id":"s_01M5J5VGJ6VWG1DBCW0R8WA4JG","at":"2026-10-23T06:44:58Z"}
//
// 挂读型端点的活体断言在 scripts/acceptance/events_live.sh；这里只钉可纯函数判定的字节。
func TestContractStreamEventBytes(t *testing.T) {
	got := mustJSON(t, streamEvent{
		Seq:  "1792737898948-0",
		Type: "session_deleted",
		ID:   "s_01M5J5VGJ6VWG1DBCW0R8WA4JG",
		At:   "2026-10-23T06:44:58Z",
	})
	const want = `{"seq":"1792737898948-0","type":"session_deleted","id":"s_01M5J5VGJ6VWG1DBCW0R8WA4JG","at":"2026-10-23T06:44:58Z"}`
	if got != want {
		t.Fatalf("事件帧字节 = %s\nwant %s", got, want)
	}
}

// TestContractRunViewsBytes 钉住对话页右侧工作区两个读口（doc/78 §4）的 data 字段序：
//
//	changed-files：runId → files →（每项）path → op
//	run tasks：runId → rows →（每行）no → subject → status → description → result → skillName → updatedAt → total → done
//
// 下面的字节不是手写的，是 2026-11-13 从隔离引擎（8943 / tako_acc78）实跑抄下来的；
// 时间在实跑里带 +08:00 偏移，这里固定成 UTC 只为让字节可复现（时间自带时区，不是契约）。
func TestContractRunViewsBytes(t *testing.T) {
	got := mustJSON(t, httpapi.Envelope{Code: 0, Message: "", Data: runChangedFilesData{
		RunID: "r_acc65",
		Files: []runChangedFile{
			{Path: "quote.py", Op: "write"},
			{Path: "test_quote.py", Op: "edit"},
		},
	}})
	const wantChanged = `{"code":0,"message":"","data":{"runId":"r_acc65","files":[{"path":"quote.py","op":"write"},{"path":"test_quote.py","op":"edit"}]}}`
	if got != wantChanged {
		t.Fatalf("改动文件字节序漂移：\n得到 %s\n期望 %s", got, wantChanged)
	}

	at := time.Date(2026, 11, 13, 6, 32, 26, 503178000, time.UTC)
	got = mustJSON(t, httpapi.Envelope{Code: 0, Message: "", Data: runTasksData{
		RunID: "r_acc65",
		Rows: []runTaskRow{
			{No: 1, Subject: "实现报价计算", Status: "completed", Description: "", Result: "读取两份文件并生成 quote.py", SkillName: "", UpdatedAt: at},
			{No: 2, Subject: "跑单测", Status: "in_progress", Description: "", Result: "", SkillName: "", UpdatedAt: at},
		},
		Total: 2, Done: 1,
	}})
	const wantTasks = `{"code":0,"message":"","data":{"runId":"r_acc65","rows":[{"no":1,"subject":"实现报价计算","status":"completed","description":"","result":"读取两份文件并生成 quote.py","skillName":"","updatedAt":"2026-11-13T06:32:26.503178Z"},{"no":2,"subject":"跑单测","status":"in_progress","description":"","result":"","skillName":"","updatedAt":"2026-11-13T06:32:26.503178Z"}],"total":2,"done":1}}`
	if got != wantTasks {
		t.Fatalf("看板字节序漂移：\n得到 %s\n期望 %s", got, wantTasks)
	}

	// 空清单/空看板：数组恒在（不是 null），前端 .map 才不炸。
	got = mustJSON(t, httpapi.Envelope{Code: 0, Message: "", Data: runChangedFilesData{RunID: "r_e", Files: []runChangedFile{}}})
	const wantEmptyFiles = `{"code":0,"message":"","data":{"runId":"r_e","files":[]}}`
	if got != wantEmptyFiles {
		t.Fatalf("空改动清单字节 = %s\n期望 %s", got, wantEmptyFiles)
	}
	got = mustJSON(t, httpapi.Envelope{Code: 0, Message: "", Data: runTasksData{RunID: "r_e", Rows: []runTaskRow{}, Total: 0, Done: 0}})
	const wantEmptyRows = `{"code":0,"message":"","data":{"runId":"r_e","rows":[],"total":0,"done":0}}`
	if got != wantEmptyRows {
		t.Fatalf("空看板字节 = %s\n期望 %s", got, wantEmptyRows)
	}

	// 两个失败体与 /skills 同字节：看不见与不存在不区分。
	got = mustJSON(t, httpapi.Envelope{Code: codeRunMissing, Message: "找不到这次运行", Data: nil})
	const wantMissing = `{"code":112002,"message":"找不到这次运行","data":null}`
	if got != wantMissing {
		t.Fatalf("404 字节 = %s\n期望 %s", got, wantMissing)
	}
	got = mustJSON(t, httpapi.Envelope{Code: codeMissingToken, Message: "请先登录", Data: nil})
	const want401 = `{"code":111102,"message":"请先登录","data":null}`
	if got != want401 {
		t.Fatalf("401 字节 = %s\n期望 %s", got, want401)
	}
}

// TestContractWorkspaceFilesBytes 钉住 GET /api/workspaces/{id}/files 的 data 字段序
// （doc/48 B1）：path → entries；entry = name → kind →（**只有文件**才有）size → modifiedAt。
//
// 目录**不出现** size / modifiedAt 这两个键（不是 0）——加字段忘了同步、或把目录写成 0，
// 这里就红。下面的字节不是手写的，是 2026-10-23 从活引擎实跑抄下来的。
func TestContractWorkspaceFilesBytes(t *testing.T) {
	size := int64(14)
	mod := time.Date(2026, 10, 23, 0, 7, 12, 0, time.UTC)
	got := mustJSON(t, workspaceFilesData{
		Path: ".",
		Entries: []fileEntry{
			{Name: "sub", Kind: "dir"},
			{Name: "hello.txt", Kind: "file", Size: &size, ModifiedAt: &mod},
		},
	})
	const want = `{"path":".","entries":[{"name":"sub","kind":"dir"},{"name":"hello.txt","kind":"file","size":14,"modifiedAt":"2026-10-23T00:07:12Z"}]}`
	if got != want {
		t.Fatalf("文件清单字节序漂移：\n得到 %s\n期望 %s", got, want)
	}
}

// TestContractWorkspaceBodyBytes 钉住项目对象的字段序（doc/48 C1 + doc/50 右键菜单）。
//
// isDefault 加在**最后**（既有字段序不动）；icon 跟在 name 后（2026-11-28 起，doc/50）；
// updatedAt 跟在 isDefault 后（2026-11-30 起，侧栏按「最近动过」排序，doc/50 §2）。
// 默认项目不可删（服务端 114005）——页面靠这个字段把删除按钮藏起来，
// 别让用户点一个必然失败的按钮。icon 是侧栏右键挑的 emoji（icons.go 白名单），空串 = 没设。
func TestContractWorkspaceBodyBytes(t *testing.T) {
	got := mustJSON(t, workspaceBody{
		ID: "ws_01M5J00E5X3AH3DVKX5QA0647Q", Name: "验收项目",
		CreatedAt:  time.Date(2026, 10, 22, 14, 24, 0, 0, time.UTC),
		Visibility: "private", Owner: true, IsDefault: false,
		UpdatedAt: time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC),
	})
	const want = `{"id":"ws_01M5J00E5X3AH3DVKX5QA0647Q","name":"验收项目","icon":"","createdAt":"2026-10-22T14:24:00Z","visibility":"private","owner":true,"isDefault":false,"updatedAt":"2026-11-30T10:00:00Z"}`
	if got != want {
		t.Fatalf("项目对象字节序漂移：\n得到 %s\n期望 %s", got, want)
	}
}

// TestContractSessionListRowAndIconBytes 钉住会话列表行与 icon 端点的请求/响应字节（doc/50 右键菜单）。
//
// 列表行在 title 后带 icon：空串 = 没设图标，**键仍在**（页面按「有没有值」决定渲染，
// 不靠键在不在——与信封 data:null 的同一纪律）。icon 端点的请求体与成功响应体同形
// {"icon":…}；详情响应 GET /api/sessions/{id} 不带 icon（用例 1/2 的 data_keys 钉死五键）。
func TestContractSessionListRowAndIconBytes(t *testing.T) {
	got := mustJSON(t, sessionListItem{
		ID: "s_01", Title: "调研", Icon: "🎯", Visibility: "private", Owner: true,
		CreatedAt: time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC), WorkspaceID: nil,
	})
	const want = `{"id":"s_01","title":"调研","icon":"🎯","visibility":"private","owner":true,"createdAt":"2026-11-28T10:00:00Z","workspaceId":null}`
	if got != want {
		t.Fatalf("会话列表行字节 = %s\nwant %s", got, want)
	}
	// 没设图标：空串照写，不省键。
	got = mustJSON(t, sessionListItem{
		ID: "s_02", Title: "闲聊", Icon: "", Visibility: "private", Owner: true,
		CreatedAt:   time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC),
		WorkspaceID: func() *string { v := "ws_1"; return &v }(),
	})
	const wantNoIcon = `{"id":"s_02","title":"闲聊","icon":"","visibility":"private","owner":true,"createdAt":"2026-11-28T10:00:00Z","workspaceId":"ws_1"}`
	if got != wantNoIcon {
		t.Fatalf("无图标列表行字节 = %s\nwant %s", got, wantNoIcon)
	}
	got = mustJSON(t, iconData{Icon: "🎯"})
	const wantIcon = `{"icon":"🎯"}`
	if got != wantIcon {
		t.Fatalf("icon 端点请求/响应字节 = %s\nwant %s", got, wantIcon)
	}
}

// TestContractMemoryObserveBytes 钉住记忆观测口（doc/65 §6.5）的契约字节。
//
// 下面的字节不是手写的，是 2026-11-10 从活引擎实跑抄下来的（两个模式各起一台）：
//
//	markdown 引擎：GET /api/memory/items、/jobs、/recall?q=x 三连 409，同一份守卫体；
//	pipeline 引擎空库：items/jobs 的 data 是空数组（不是 null，页面 .map 才不炸）；
//	recall 无命中回四键全零。
//
// recall 的 data 是 gin.H（map）——字节序由 encoding/json 按键名字典序定，服务端写键的
// 顺序不作数，所以这里用同一个 gin.H 复现：block → dialogueHits → injectedRunes → memoryHits。
// 模式门控的活体断言在 expected.json 用例 35–38（needs=markdown-mode / pipeline-mode）。
func TestContractMemoryObserveBytes(t *testing.T) {
	got := mustJSON(t, httpapi.Envelope{Code: codeMemoryMode, Message: ErrMemoryModeUnsupported.Error(), Data: nil})
	const wantGuard = `{"code":118001,"message":"当前记忆模式不提供这个观测口","data":null}`
	if got != wantGuard {
		t.Fatalf("记忆模式守卫字节 = %s\nwant %s", got, wantGuard)
	}
	got = mustJSON(t, gin.H{"items": []memoryItemResponse{}})
	if got != `{"items":[]}` {
		t.Fatalf("items 空库字节 = %s, want {\"items\":[]}", got)
	}
	got = mustJSON(t, gin.H{"jobs": []memoryJobResponse{}})
	if got != `{"jobs":[]}` {
		t.Fatalf("jobs 空库字节 = %s, want {\"jobs\":[]}", got)
	}
	got = mustJSON(t, gin.H{"block": "", "memoryHits": 0, "dialogueHits": 0, "injectedRunes": 0})
	const wantRecall = `{"block":"","dialogueHits":0,"injectedRunes":0,"memoryHits":0}`
	if got != wantRecall {
		t.Fatalf("recall 空命中字节 = %s\nwant %s", got, wantRecall)
	}
	got = mustJSON(t, httpapi.Envelope{Code: codeBadInput, Message: "state 只能是 active、superseded、removed 或 archived", Data: nil})
	const wantState = `{"code":111002,"message":"state 只能是 active、superseded、removed 或 archived","data":null}`
	if got != wantState {
		t.Fatalf("state 校验字节 = %s\nwant %s", got, wantState)
	}
	got = mustJSON(t, httpapi.Envelope{Code: codeBadJSON, Message: "请求格式不对", Data: nil})
	const wantEmptyQ = `{"code":111001,"message":"请求格式不对","data":null}`
	if got != wantEmptyQ {
		t.Fatalf("recall 空 q 字节 = %s\nwant %s", got, wantEmptyQ)
	}
}

// TestContractMemoryEvidenceAtBytes 钉住记忆行上的**证据时间**字段（施工包「证据时间落地」§7.3）。
//
// 证据时间 = 这条原话**被说出**的时刻（区别于 createdAt 的提交时刻）。
// 这条断言钉三件事：①键序（evidenceAt 排在 createdAt 之后）；②RFC3339 格式；
// ③没有证据时间的行回 null（**不许拿 createdAt 冒充**）。
//
// 期望字节是实跑抄下来的（下面两行 want 就是引擎真跑出来的字节），不是手写的。
func TestContractMemoryEvidenceAtBytes(t *testing.T) {
	at := time.Date(2023, 5, 1, 0, 32, 0, 0, time.UTC)
	got := mustJSON(t, gin.H{"items": []memoryItemResponse{{
		ID: "mem_evi_01", Layer: "recall", Scope: "user", State: "active",
		Content: "用户帮忙组织过一场慈善瑜伽活动，筹集了 600 美元",
		Quote:   "raised $600",
		Source:  "extracted", SourceSessionID: "ses_1", SourceRunID: "run_1", SourceSeq: 3,
		CreatedAt: at, EvidenceAt: &at,
	}}})
	const want = `{"items":[{"id":"mem_evi_01","layer":"recall","scope":"user","state":"active","content":"用户帮忙组织过一场慈善瑜伽活动，筹集了 600 美元","quote":"raised $600","source":"extracted","sourceSessionId":"ses_1","sourceRunId":"run_1","sourceSeq":3,"createdAt":"2023-05-01T00:32:00Z","evidenceAt":"2023-05-01T00:32:00Z"}]}`
	if got != want {
		t.Fatalf("带证据时间的记忆行字节 = %s\nwant %s", got, want)
	}
	// 没有证据时间的行：回 null（不是零值时间，也不是省略键）。
	got = mustJSON(t, gin.H{"items": []memoryItemResponse{{
		ID: "mem_evi_02", Layer: "recall", Scope: "user", State: "active",
		Content: "用户喜欢喝手冲咖啡",
		Quote:   "手冲咖啡", Source: "extracted",
		CreatedAt: at,
	}}})
	const wantNull = `{"items":[{"id":"mem_evi_02","layer":"recall","scope":"user","state":"active","content":"用户喜欢喝手冲咖啡","quote":"手冲咖啡","source":"extracted","sourceSessionId":"","sourceRunId":"","sourceSeq":0,"createdAt":"2023-05-01T00:32:00Z","evidenceAt":null}]}`
	if got != wantNull {
		t.Fatalf("没有证据时间的记忆行字节 = %s\nwant %s", got, wantNull)
	}
}

func TestContractDevMemoryItemsBytes(t *testing.T) {
	at := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	superseded, conflict := "mem_old", "mem_conflict"
	item := devMemoryItemResponse{
		ID: "mem_01", Layer: "resident", Scope: "workspace", State: "active", Workspace: "ws_1",
		Content: "当前项目常驻", Quote: "常驻原文", Source: "user", SourceSessionID: "ses_1", SourceRunID: "run_1", SourceSeq: 2,
		SupersededBy: &superseded, ConflictWith: &conflict, ValidFrom: &at, ExpiresAt: &at,
		CreatedAt: at, UpdatedAt: at, LeftActiveAt: &at, RemovedAt: &at,
	}
	got := mustJSON(t, httpapi.Envelope{Code: codeOK, Message: "", Data: devMemoryItemsData{
		WorkspaceID: "ws_1", Mode: "pipeline", Items: []devMemoryItemResponse{item}, Total: 1,
	}})
	const want = `{"code":0,"message":"","data":{"workspaceId":"ws_1","mode":"pipeline","items":[{"id":"mem_01","layer":"resident","scope":"workspace","state":"active","workspace":"ws_1","content":"当前项目常驻","quote":"常驻原文","source":"user","sourceSessionId":"ses_1","sourceRunId":"run_1","sourceSeq":2,"supersededBy":"mem_old","conflictWith":"mem_conflict","validFrom":"2026-11-29T10:00:00Z","expiresAt":"2026-11-29T10:00:00Z","createdAt":"2026-11-29T10:00:00Z","updatedAt":"2026-11-29T10:00:00Z","leftActiveAt":"2026-11-29T10:00:00Z","removedAt":"2026-11-29T10:00:00Z"}],"total":1}}`
	if got != want {
		t.Fatalf("项目记忆成功字节 = %s\nwant %s", got, want)
	}
	got = mustJSON(t, httpapi.Envelope{Code: codeOK, Message: "", Data: devMemoryItemsData{
		WorkspaceID: "ws_1", Mode: "pipeline", Items: []devMemoryItemResponse{}, Total: 0,
	}})
	const wantEmpty = `{"code":0,"message":"","data":{"workspaceId":"ws_1","mode":"pipeline","items":[],"total":0}}`
	if got != wantEmpty {
		t.Fatalf("项目记忆空页字节 = %s\nwant %s", got, wantEmpty)
	}
	got = mustJSON(t, httpapi.Envelope{Code: codeBadInput, Message: "offset 必须是非负整数", Data: nil})
	const wantOffset = `{"code":111002,"message":"offset 必须是非负整数","data":null}`
	if got != wantOffset {
		t.Fatalf("项目记忆 offset 守卫字节 = %s\nwant %s", got, wantOffset)
	}
}

// TestContractAgentTaskViewBytes 钉住 Task 视图的字段序（doc/70 §4.3；施工包 §4.3）：
// taskId → orchestrationId → key → content → agent → modelRef → workspaceId → status
// → currentRunId → result → error → resultRevision → createdAt → startedAt → finishedAt → updatedAt。
// 未提交时 result 为 null；失败时 error = {code, message}（机器原因与展示文案分开）。
func TestContractAgentTaskViewBytes(t *testing.T) {
	rev := mustJSON(t, agentTaskView{
		TaskID: "at_1", OrchestrationID: "or_1", Key: "C", Content: "汇总成报告",
		Agent: "coder", ModelRef: "", WorkspaceID: "ws_1", Status: "succeeded",
		CurrentRunID: "r_1",
		Result: &TaskResult{
			Summary:   "报告写好了",
			Artifacts: []TaskArtifact{{Path: "reports/a.md", Kind: "report"}},
		},
		ResultRevision: 1,
		CreatedAt:      time.Unix(0, 0).UTC(),
		StartedAt:      ptrTime(time.Unix(1, 0).UTC()),
		FinishedAt:     ptrTime(time.Unix(2, 0).UTC()),
		UpdatedAt:      time.Unix(0, 0).UTC(),
	})
	const wantRev = `{"taskId":"at_1","orchestrationId":"or_1","key":"C","content":"汇总成报告","agent":"coder","modelRef":"","planCheckpoint":false,"createdRevision":0,"workspaceId":"ws_1","status":"succeeded","currentRunId":"r_1",` +
		`"result":{"summary":"报告写好了","artifacts":[{"path":"reports/a.md","kind":"report"}],"metadata":null},"error":null,"resultRevision":1,` +
		`"createdAt":"1970-01-01T00:00:00Z","startedAt":"1970-01-01T00:00:01Z","finishedAt":"1970-01-01T00:00:02Z","updatedAt":"1970-01-01T00:00:00Z"}`
	if rev != wantRev {
		t.Fatalf("Task 视图字节序漂移：\n得到 %s\n期望 %s", rev, wantRev)
	}
	failed := mustJSON(t, agentTaskView{
		TaskID: "at_2", OrchestrationID: "or_1", Key: "A", Content: "调研", Agent: "researcher",
		WorkspaceID: "ws_1", Status: "failed",
		Error:      &taskError{Code: taskErrRunError, Message: "执行 run 失败"},
		CreatedAt:  time.Unix(0, 0).UTC(),
		UpdatedAt:  time.Unix(0, 0).UTC(),
		FinishedAt: ptrTime(time.Unix(2, 0).UTC()),
	})
	const wantFail = `{"taskId":"at_2","orchestrationId":"or_1","key":"A","content":"调研","agent":"researcher","modelRef":"","planCheckpoint":false,"createdRevision":0,"workspaceId":"ws_1","status":"failed","currentRunId":"",` +
		`"result":null,"error":{"code":"run_error","message":"执行 run 失败"},"resultRevision":0,` +
		`"createdAt":"1970-01-01T00:00:00Z","startedAt":null,"finishedAt":"1970-01-01T00:00:02Z","updatedAt":"1970-01-01T00:00:00Z"}`
	if failed != wantFail {
		t.Fatalf("失败 Task 字节漂移：\n得到 %s\n期望 %s", failed, wantFail)
	}
}

// TestContractOrchestrationViewBytes 钉住编排组视图的字段序（doc/70 §4.3；doc/73 §4.4）：
// 组体 orchestrationId → goal → workspaceId → sourceSessionId → status → finalTaskId
// → planRevision → planHold → deliveryStatus → deliveryRunId → deliveryErrorCode
// → createdAt → finishedAt → deliveredAt → updatedAt；
// 外层 orchestration → tasks → links；边 = parentTaskId → childTaskId。
func TestContractOrchestrationViewBytes(t *testing.T) {
	got := mustJSON(t, orchestrationView{
		Orchestration: orchestrationBody{
			OrchestrationID: "or_1", Goal: "调研 A、B 后汇总", WorkspaceID: "ws_1",
			SourceSessionID: "s_1", Status: "active", FinalTaskID: "at_1",
			DeliveryStatus: "", DeliveryRunID: "", DeliveryErrorCode: "",
			CreatedAt: time.Unix(0, 0).UTC(), UpdatedAt: time.Unix(0, 0).UTC(),
		},
		Tasks: []agentTaskView{{
			TaskID: "at_1", OrchestrationID: "or_1", Key: "C", Content: "汇总成报告",
			Agent: "coder", WorkspaceID: "ws_1", Status: "ready",
			CreatedAt: time.Unix(0, 0).UTC(), UpdatedAt: time.Unix(0, 0).UTC(),
		}},
		Links: []taskLinkView{{ParentTaskID: "at_2", ChildTaskID: "at_1"}},
	})
	const want = `{"orchestration":{"orchestrationId":"or_1","goal":"调研 A、B 后汇总","workspaceId":"ws_1","sourceSessionId":"s_1","status":"active","finalTaskId":"at_1","planRevision":0,"planHold":false,"deliveryStatus":"","deliveryRunId":"","deliveryErrorCode":"",` +
		`"createdAt":"1970-01-01T00:00:00Z","finishedAt":null,"deliveredAt":null,"updatedAt":"1970-01-01T00:00:00Z"},` +
		`"tasks":[{"taskId":"at_1","orchestrationId":"or_1","key":"C","content":"汇总成报告","agent":"coder","modelRef":"","planCheckpoint":false,"createdRevision":0,"workspaceId":"ws_1","status":"ready","currentRunId":"",` +
		`"result":null,"error":null,"resultRevision":0,"createdAt":"1970-01-01T00:00:00Z","startedAt":null,"finishedAt":null,"updatedAt":"1970-01-01T00:00:00Z"}],` +
		`"links":[{"parentTaskId":"at_2","childTaskId":"at_1"}]}`
	if got != want {
		t.Fatalf("编排组视图字节序漂移：\n得到 %s\n期望 %s", got, want)
	}
}

// TestContractWorkspaceViewBytes 钉住隔离组的工作区读面字节（doc/74 §4.3）。
// 真实字节来自 2026-11-12 隔离引擎 curl（tmp/74 探针 P9/P14）：workspace 恒在视图**末尾**，
// 键序 mode → provider → verification(configured → status，收尾证据追加 exitCode → outputPath)
// → publication(status → errorCode → epoch)。
// shared 组不带 workspace 键——那半由 TestContractAgentTaskViewBytes / TestContractOrchestrationViewBytes
// 的既有字节钉着（它们就是 doc/74 之前的形状，一个字节都不能动）。
func TestContractWorkspaceViewBytes(t *testing.T) {
	ws := &taskWorkspaceView{
		Mode: "isolated", Provider: "pending",
		Verification: workspaceVerificationView{Configured: true, Status: ""},
		Publication:  workspacePublicationView{Status: "", ErrorCode: "", Epoch: 0},
	}
	got := mustJSON(t, agentTaskView{
		TaskID: "at_1", OrchestrationID: "or_1", Key: "main", Content: "探针单件",
		Agent: "coder", WorkspaceID: "ws_1", Status: "ready",
		CreatedAt: time.Unix(0, 0).UTC(), UpdatedAt: time.Unix(0, 0).UTC(),
		Workspace: ws,
	})
	const wantTask = `{"taskId":"at_1","orchestrationId":"or_1","key":"main","content":"探针单件","agent":"coder","modelRef":"","planCheckpoint":false,"createdRevision":0,"workspaceId":"ws_1","status":"ready","currentRunId":"","result":null,"error":null,"resultRevision":0,` +
		`"createdAt":"1970-01-01T00:00:00Z","startedAt":null,"finishedAt":null,"updatedAt":"1970-01-01T00:00:00Z",` +
		`"workspace":{"mode":"isolated","provider":"pending","verification":{"configured":true,"status":""},"publication":{"status":"","errorCode":"","epoch":0}}}`
	if got != wantTask {
		t.Fatalf("隔离 Task 视图字节漂移：\n得到 %s\n期望 %s", got, wantTask)
	}
	got = mustJSON(t, orchestrationBody{
		OrchestrationID: "or_1", Goal: "探针组", WorkspaceID: "ws_1",
		SourceSessionID: "s_1", Status: "active", FinalTaskID: "at_1",
		CreatedAt: time.Unix(0, 0).UTC(), UpdatedAt: time.Unix(0, 0).UTC(),
		Workspace: ws,
	})
	const wantOrch = `{"orchestrationId":"or_1","goal":"探针组","workspaceId":"ws_1","sourceSessionId":"s_1","status":"active","finalTaskId":"at_1","planRevision":0,"planHold":false,"deliveryStatus":"","deliveryRunId":"","deliveryErrorCode":"",` +
		`"createdAt":"1970-01-01T00:00:00Z","finishedAt":null,"deliveredAt":null,"updatedAt":"1970-01-01T00:00:00Z",` +
		`"workspace":{"mode":"isolated","provider":"pending","verification":{"configured":true,"status":""},"publication":{"status":"","errorCode":"","epoch":0}}}`
	if got != wantOrch {
		t.Fatalf("隔离组体字节漂移：\n得到 %s\n期望 %s", got, wantOrch)
	}
	// 发布 blocked 的形状（errorCode/epoch 有值时键序不变）。
	blocked := mustJSON(t, taskWorkspaceView{
		Mode: "isolated", Provider: "git",
		Verification: workspaceVerificationView{Configured: true, Status: "passed"},
		Publication:  workspacePublicationView{Status: "blocked", ErrorCode: "workspace_changed", Epoch: 3},
	})
	const wantBlocked = `{"mode":"isolated","provider":"git","verification":{"configured":true,"status":"passed"},"publication":{"status":"blocked","errorCode":"workspace_changed","epoch":3}}`
	if blocked != wantBlocked {
		t.Fatalf("blocked 工作区字节漂移：\n得到 %s\n期望 %s", blocked, wantBlocked)
	}
	// 验证证据收尾后追加 exitCode → outputPath（真实字节来自 tmp/74 探针 probe7.out V1/V3）；
	// 无证据/running 时这两键不出现——上面几段字节就是无证据形状，保持不变。
	exit3 := 3
	failed := mustJSON(t, workspaceVerificationView{
		Configured: true, Status: "failed", ExitCode: &exit3,
		OutputPath: "verification/at_01M7784TJ59P82HYAR3V44YV19.out",
	})
	const wantFailed = `{"configured":true,"status":"failed","exitCode":3,"outputPath":"verification/at_01M7784TJ59P82HYAR3V44YV19.out"}`
	if failed != wantFailed {
		t.Fatalf("验证失败证据字节漂移：\n得到 %s\n期望 %s", failed, wantFailed)
	}
	exit0 := 0
	passed := mustJSON(t, workspaceVerificationView{
		Configured: true, Status: "passed", ExitCode: &exit0,
		OutputPath: "verification/at_01M7784YT324ZSZ6AG3PJXY4XN.out",
	})
	const wantPassed = `{"configured":true,"status":"passed","exitCode":0,"outputPath":"verification/at_01M7784YT324ZSZ6AG3PJXY4XN.out"}`
	if passed != wantPassed {
		t.Fatalf("验证通过证据字节漂移：\n得到 %s\n期望 %s", passed, wantPassed)
	}
}

// TestContractTaskCreateRespBytes 钉住创建端点的 data（doc/70 §4.1；doc/82 §6）：
// 单件 taskId → orchestrationId → status → currentRunId；
// 整组 orchestrationId → status → finalTaskId（finalTaskId 只追加在末尾，旧字段顺序不变）。
func TestContractTaskCreateRespBytes(t *testing.T) {
	got := mustJSON(t, createTaskResp{TaskID: "at_1", OrchestrationID: "or_1", Status: "ready", CurrentRunID: ""})
	const wantTask = `{"taskId":"at_1","orchestrationId":"or_1","status":"ready","currentRunId":""}`
	if got != wantTask {
		t.Fatalf("创建 Task 字节 = %s\nwant %s", got, wantTask)
	}
	got = mustJSON(t, createOrchestrationResp{OrchestrationID: "or_1", Status: "active", FinalTaskID: "at_1"})
	const wantOrch = `{"orchestrationId":"or_1","status":"active","finalTaskId":"at_1"}`
	if got != wantOrch {
		t.Fatalf("创建编排组字节 = %s\nwant %s", got, wantOrch)
	}
}

// TestContractJobBytes 钉住后台命令（doc/82 §6.3）四个端点的 data 字节与失败信封。
// 真实字节来自 2026-11-15 隔离引擎（8943）实打：一条真实 bash 工具调用（echo hello-82）
// 登记成一行 job，再分别读详情/输出/停止。
//
//   - jobView（列表行与详情同形）：键序 jobId → workspaceId → sourceSessionId → sourceRunId
//     → sourceTaskId → sourceOrchestrationId → status → exitCode → stopRequested → backgrounded
//     → command → stdoutPath → stderrPath → createdAt → startedAt → endedAt；
//     非终态 exitCode/endedAt 是 null（不省略），chat 来源 sourceTaskId/sourceOrchestrationId 是空串。
//   - jobOutputView（/output 与 bash_output 同形）：jobId → status → exitCode → stdout → stderr
//     → stdoutPath → stderrPath。
//   - jobStopView：jobId → status → stopRequested（running → stopping+true；
//     已终态 → 当前态+false；仍 stopping → 409 117118，不是 200）。
func TestContractJobBytes(t *testing.T) {
	cst := time.FixedZone("CST", 8*3600)
	started := time.Date(2026, 11, 15, 12, 20, 44, 801376000, cst)
	ended := time.Date(2026, 11, 15, 12, 20, 44, 822077000, cst)
	zero := 0
	base := jobView{
		JobID:           "bj_01M7EPZA41EEWV0G90BGEZFBN8",
		WorkspaceID:     "ws_01M7EPZ8F3ANYRAJMW6EVDCCF1",
		SourceSessionID: "s_01M7EPZ8F3ANYRAJMW6EVDCCF1",
		SourceRunID:     "r_01M7EPZ8HFRNRJ5ZE8VYNVM9XX",
		Command:         "echo hello-82",
		StdoutPath:      "runtime/tmp/bash/jobs/bj_01M7EPZA41EEWV0G90BGEZFBN8/stdout.out",
		StderrPath:      "runtime/tmp/bash/jobs/bj_01M7EPZA41EEWV0G90BGEZFBN8/stderr.out",
		CreatedAt:       started,
		StartedAt:       &started,
	}

	// 运行中（后台身份）：exitCode/endedAt 为 null，键序不变。
	running := base
	running.Status = jobStatusRunning
	running.Backgrounded = true
	const wantRunning = `{"jobId":"bj_01M7EPZA41EEWV0G90BGEZFBN8","workspaceId":"ws_01M7EPZ8F3ANYRAJMW6EVDCCF1","sourceSessionId":"s_01M7EPZ8F3ANYRAJMW6EVDCCF1","sourceRunId":"r_01M7EPZ8HFRNRJ5ZE8VYNVM9XX","sourceTaskId":"","sourceOrchestrationId":"","status":"running","exitCode":null,"stopRequested":false,"backgrounded":true,"command":"echo hello-82","stdoutPath":"runtime/tmp/bash/jobs/bj_01M7EPZA41EEWV0G90BGEZFBN8/stdout.out","stderrPath":"runtime/tmp/bash/jobs/bj_01M7EPZA41EEWV0G90BGEZFBN8/stderr.out","createdAt":"2026-11-15T12:20:44.801376+08:00","startedAt":"2026-11-15T12:20:44.801376+08:00","endedAt":null}`
	if got := mustJSON(t, running); got != wantRunning {
		t.Fatalf("命令详情（运行中）字节 = %s\nwant %s", got, wantRunning)
	}

	// 停止中（中间态，非终态）：stopRequested=true，exitCode/endedAt 仍是 null。
	stopping := running
	stopping.Status = jobStatusStopping
	stopping.StopRequested = true
	const wantStopping = `{"jobId":"bj_01M7EPZA41EEWV0G90BGEZFBN8","workspaceId":"ws_01M7EPZ8F3ANYRAJMW6EVDCCF1","sourceSessionId":"s_01M7EPZ8F3ANYRAJMW6EVDCCF1","sourceRunId":"r_01M7EPZ8HFRNRJ5ZE8VYNVM9XX","sourceTaskId":"","sourceOrchestrationId":"","status":"stopping","exitCode":null,"stopRequested":true,"backgrounded":true,"command":"echo hello-82","stdoutPath":"runtime/tmp/bash/jobs/bj_01M7EPZA41EEWV0G90BGEZFBN8/stdout.out","stderrPath":"runtime/tmp/bash/jobs/bj_01M7EPZA41EEWV0G90BGEZFBN8/stderr.out","createdAt":"2026-11-15T12:20:44.801376+08:00","startedAt":"2026-11-15T12:20:44.801376+08:00","endedAt":null}`
	if got := mustJSON(t, stopping); got != wantStopping {
		t.Fatalf("命令详情（停止中）字节 = %s\nwant %s", got, wantStopping)
	}

	// 前台短命令（Backgrounded=false）终态：succeeded=0、endedAt 有值。
	done := base
	done.Status = jobStatusSucceeded
	done.ExitCode = &zero
	done.EndedAt = &ended
	const wantDone = `{"jobId":"bj_01M7EPZA41EEWV0G90BGEZFBN8","workspaceId":"ws_01M7EPZ8F3ANYRAJMW6EVDCCF1","sourceSessionId":"s_01M7EPZ8F3ANYRAJMW6EVDCCF1","sourceRunId":"r_01M7EPZ8HFRNRJ5ZE8VYNVM9XX","sourceTaskId":"","sourceOrchestrationId":"","status":"succeeded","exitCode":0,"stopRequested":false,"backgrounded":false,"command":"echo hello-82","stdoutPath":"runtime/tmp/bash/jobs/bj_01M7EPZA41EEWV0G90BGEZFBN8/stdout.out","stderrPath":"runtime/tmp/bash/jobs/bj_01M7EPZA41EEWV0G90BGEZFBN8/stderr.out","createdAt":"2026-11-15T12:20:44.801376+08:00","startedAt":"2026-11-15T12:20:44.801376+08:00","endedAt":"2026-11-15T12:20:44.822077+08:00"}`
	if got := mustJSON(t, done); got != wantDone {
		t.Fatalf("命令详情（终态）字节 = %s\nwant %s", got, wantDone)
	}

	// /output（运行中）：exitCode null，stdout 是当前尾部，两个路径恒在。
	outRunning := mustJSON(t, jobOutputView{
		JobID: running.JobID, Status: jobStatusRunning,
		Stdout: "hello-82\n", Stderr: "",
		StdoutPath: running.StdoutPath, StderrPath: running.StderrPath,
	})
	const wantOutRunning = `{"jobId":"bj_01M7EPZA41EEWV0G90BGEZFBN8","status":"running","exitCode":null,"stdout":"hello-82\n","stderr":"","stdoutPath":"runtime/tmp/bash/jobs/bj_01M7EPZA41EEWV0G90BGEZFBN8/stdout.out","stderrPath":"runtime/tmp/bash/jobs/bj_01M7EPZA41EEWV0G90BGEZFBN8/stderr.out"}`
	if outRunning != wantOutRunning {
		t.Fatalf("命令输出（运行中）字节 = %s\nwant %s", outRunning, wantOutRunning)
	}
	outDone := mustJSON(t, jobOutputView{
		JobID: done.JobID, Status: jobStatusSucceeded, ExitCode: &zero,
		Stdout: "hello-82\n", Stderr: "",
		StdoutPath: done.StdoutPath, StderrPath: done.StderrPath,
	})
	const wantOutDone = `{"jobId":"bj_01M7EPZA41EEWV0G90BGEZFBN8","status":"succeeded","exitCode":0,"stdout":"hello-82\n","stderr":"","stdoutPath":"runtime/tmp/bash/jobs/bj_01M7EPZA41EEWV0G90BGEZFBN8/stdout.out","stderrPath":"runtime/tmp/bash/jobs/bj_01M7EPZA41EEWV0G90BGEZFBN8/stderr.out"}`
	if outDone != wantOutDone {
		t.Fatalf("命令输出（终态）字节 = %s\nwant %s", outDone, wantOutDone)
	}

	// 停止端点三态：running → stopping+true；已终态 → 当前态+false。
	stopRunning := mustJSON(t, jobStopView{JobID: done.JobID, Status: jobStatusStopping, StopRequested: true})
	const wantStopRunning = `{"jobId":"bj_01M7EPZA41EEWV0G90BGEZFBN8","status":"stopping","stopRequested":true}`
	if stopRunning != wantStopRunning {
		t.Fatalf("停止（运行中）字节 = %s\nwant %s", stopRunning, wantStopRunning)
	}
	stopDone := mustJSON(t, jobStopView{JobID: done.JobID, Status: jobStatusSucceeded, StopRequested: false})
	const wantStopDone = `{"jobId":"bj_01M7EPZA41EEWV0G90BGEZFBN8","status":"succeeded","stopRequested":false}`
	if stopDone != wantStopDone {
		t.Fatalf("停止（终态）字节 = %s\nwant %s", stopDone, wantStopDone)
	}

	// 失败信封（实打）：未知/不可见 404 117117、不可停止 409 117118、项目不见 404 114001、缺 token 401 111102。
	envCases := []struct {
		code    int
		message string
		want    string
	}{
		{codeJobMissing, "找不到这条命令", `{"code":117117,"message":"找不到这条命令","data":null}`},
		{codeJobNotStoppable, "这条命令正在停止中，不能重复请求", `{"code":117118,"message":"这条命令正在停止中，不能重复请求","data":null}`},
		{codeWorkspaceMissing, "找不到这个项目", `{"code":114001,"message":"找不到这个项目","data":null}`},
		{codeMissingToken, "请先登录", `{"code":111102,"message":"请先登录","data":null}`},
	}
	for _, c := range envCases {
		got := mustJSON(t, httpapi.Envelope{Code: c.code, Message: c.message, Data: nil})
		if got != c.want {
			t.Fatalf("命令失败信封字节 = %s\nwant %s", got, c.want)
		}
	}
}

// TestContractTaskResumeStopBytes 钉住 resume 与 stop 的 data 字节（doc/70 §4.3/§4.4）。
// resume 是结构体（taskId → runId → status → resumeCount）；stop 是 gin.H——
// encoding/json 对 map 按键名字典序输出（status < taskId），前端拆包时键序照这个来。
func TestContractTaskResumeStopBytes(t *testing.T) {
	got := mustJSON(t, resumeTaskResponse{TaskID: "at_1", RunID: "r_9", Status: "running", ResumeCount: 1})
	const wantResume = `{"taskId":"at_1","runId":"r_9","status":"running","resumeCount":1}`
	if got != wantResume {
		t.Fatalf("resume 字节 = %s\nwant %s", got, wantResume)
	}
	got = mustJSON(t, gin.H{"taskId": "at_1", "status": "cancelled"})
	const wantStop = `{"status":"cancelled","taskId":"at_1"}`
	if got != wantStop {
		t.Fatalf("stop 字节 = %s\nwant %s", got, wantStop)
	}
}

// TestContractPlanRevisionBytes 钉住计划修订三个端点的 data 字节（doc/72 §4.2–§4.4）。
// 真实字节来自隔离引擎 curl（revision 201 / continue 200 / 修订历史 200）：
// 成功体字段序 revisionId → orchestrationId → revision → finalTaskId → planHold → addedTaskIds；
// 继续体 orchestrationId → revision → planHold；审计行的三个数组恒为数组（空时输出 []，不是 null）。
func TestContractPlanRevisionBytes(t *testing.T) {
	got := mustJSON(t, revisionResp{
		RevisionID: "pr_1", OrchestrationID: "or_1", Revision: 1,
		FinalTaskID: "at_1", PlanHold: false, AddedTaskIDs: []string{"at_9"},
	})
	const wantResp = `{"revisionId":"pr_1","orchestrationId":"or_1","revision":1,"finalTaskId":"at_1","planHold":false,"addedTaskIds":["at_9"]}`
	if got != wantResp {
		t.Fatalf("修订成功体字节 = %s\nwant %s", got, wantResp)
	}
	got = mustJSON(t, revisionResp{
		RevisionID: "pr_1", OrchestrationID: "or_1", Revision: 1,
		FinalTaskID: "at_1", PlanHold: false, AddedTaskIDs: []string{},
	})
	const wantEmpty = `{"revisionId":"pr_1","orchestrationId":"or_1","revision":1,"finalTaskId":"at_1","planHold":false,"addedTaskIds":[]}`
	if got != wantEmpty {
		t.Fatalf("修订空 addedTaskIds 字节 = %s\nwant %s", got, wantEmpty)
	}

	got = mustJSON(t, revisionView{
		RevisionID: "pr_1", Revision: 1, BaseRevision: 0,
		Reason: "A 的结果表明必须补充 D",
		AddTasks: []revisionTaskView{{
			Key: "D", Content: "补充调研 D，写入 d.md", Agent: "researcher",
			ModelRef: "", PlanCheckpoint: false,
		}},
		AddLinks: []planLink{{Parent: "D", Child: "B"}}, CancelTasks: []string{},
		FinalTaskKey: "", SourceRunID: "", CreatedAt: time.Unix(0, 0).UTC(),
	})
	const wantView = `{"revisionId":"pr_1","revision":1,"baseRevision":0,"reason":"A 的结果表明必须补充 D",` +
		`"addTasks":[{"key":"D","content":"补充调研 D，写入 d.md","agent":"researcher","modelRef":"","planCheckpoint":false}],` +
		`"addLinks":[{"parent":"D","child":"B"}],"cancelTasks":[],"finalTaskKey":"","sourceRunId":"",` +
		`"createdAt":"1970-01-01T00:00:00Z"}`
	if got != wantView {
		t.Fatalf("修订历史行字节 = %s\nwant %s", got, wantView)
	}

	got = mustJSON(t, continueResp{OrchestrationID: "or_1", Revision: 1, PlanHold: false})
	const wantContinue = `{"orchestrationId":"or_1","revision":1,"planHold":false}`
	if got != wantContinue {
		t.Fatalf("继续字节 = %s\nwant %s", got, wantContinue)
	}
}

// TestContractAttentionItemBytes 钉住「需要我处理」每行的字段序（doc/72 §4.6；doc/73 §4.4）：
// 十个字段恒出现（runId 后是 notificationId）；不适用处是 "" / 0，前端不按缺字段分支。
func TestContractAttentionItemBytes(t *testing.T) {
	got := mustJSON(t, attentionItem{
		Kind: "question", TaskID: "at_1", OrchestrationID: "or_1", Title: "A",
		Count: 3, QuestionID: "qs_1", RunID: "r_1", Status: "running",
		UpdatedAt: time.Unix(0, 0).UTC(),
	})
	const want = `{"kind":"question","taskId":"at_1","orchestrationId":"or_1","title":"A","count":3,` +
		`"questionId":"qs_1","runId":"r_1","notificationId":"","status":"running","updatedAt":"1970-01-01T00:00:00Z"}`
	if got != want {
		t.Fatalf("处理项字节 = %s\nwant %s", got, want)
	}
	got = mustJSON(t, attentionItem{
		Kind: "delivery_failed", OrchestrationID: "or_1", Title: "调研",
		Count: 1, RunID: "r_2", NotificationID: "an_1", Status: "failed",
		UpdatedAt: time.Unix(0, 0).UTC(),
	})
	const wantNotif = `{"kind":"delivery_failed","taskId":"","orchestrationId":"or_1","title":"调研","count":1,` +
		`"questionId":"","runId":"r_2","notificationId":"an_1","status":"failed","updatedAt":"1970-01-01T00:00:00Z"}`
	if got != wantNotif {
		t.Fatalf("交付失败处理项字节 = %s\nwant %s", got, wantNotif)
	}
}

// TestContractNotificationDetailBytes 钉住通知详情的字段序（doc/73 §4.1；施工包 §4.1；doc/82 §6.5）。
// 真实字节来自隔离引擎 curl（2026-11-11，-task-interval=-1s 起法）：
// notificationId → orchestrationId → taskId → kind → status → runId → attempt → errorCode
// → result → createdAt → claimedAt → failedAt → consumedAt → updatedAt → attempts → backgroundJobId
// → flowId；
// 无认领时 runId=""、attempt=0、attempts=[]、三个时间 null；非整组交付通知的 result 为 null。
// backgroundJobId 是 doc/82 §6.5 追加的末位字段：编排类通知恒空串，bash_job_finished 才带命令号。
// flowId 是 doc/85 §12.1 追加的末位字段（2026-11-21）：仅 flow_finished 带，其他通知恒空串。
func TestContractNotificationDetailBytes(t *testing.T) {
	first := time.Unix(9, 0).UTC()
	got := mustJSON(t, agentNotificationView{
		NotificationID: "an_1", OrchestrationID: "or_1", TaskID: "at_1",
		Kind: notifKindOrchFinished, Status: notifStatusFailed, RunID: "r_1", Attempt: 1,
		ErrorCode: deliveryErrRunError,
		Result: &notificationResultView{
			FinalTaskID: "at_1", ResultRevision: 1, Summary: "交付摘要正文", Artifacts: []TaskArtifact{},
		},
		CreatedAt: time.Unix(0, 0).UTC(), ClaimedAt: ptrTime(time.Unix(1, 0).UTC()),
		FailedAt: ptrTime(time.Unix(2, 0).UTC()), UpdatedAt: time.Unix(2, 0).UTC(),
		Attempts: []notificationAttemptView{{RunID: "r_1", Attempt: 1, Status: "error", CreatedAt: first}},
	})
	const want = `{"notificationId":"an_1","orchestrationId":"or_1","taskId":"at_1","kind":"orchestration_finished","status":"failed","runId":"r_1","attempt":1,"errorCode":"delivery_run_error",` +
		`"result":{"finalTaskId":"at_1","resultRevision":1,"summary":"交付摘要正文","artifacts":[]},` +
		`"createdAt":"1970-01-01T00:00:00Z","claimedAt":"1970-01-01T00:00:01Z","failedAt":"1970-01-01T00:00:02Z","consumedAt":null,"updatedAt":"1970-01-01T00:00:02Z",` +
		`"attempts":[{"runId":"r_1","attempt":1,"status":"error","createdAt":"1970-01-01T00:00:09Z"}],"backgroundJobId":"","flowId":""}`
	if got != want {
		t.Fatalf("通知详情字节 = %s\nwant %s", got, want)
	}
	got = mustJSON(t, agentNotificationView{
		NotificationID: "an_2", OrchestrationID: "or_1", TaskID: "at_1",
		Kind: "task_failed", Status: notifStatusPending,
		CreatedAt: time.Unix(0, 0).UTC(), UpdatedAt: time.Unix(0, 0).UTC(),
		Attempts: []notificationAttemptView{},
	})
	const wantPending = `{"notificationId":"an_2","orchestrationId":"or_1","taskId":"at_1","kind":"task_failed","status":"pending","runId":"","attempt":0,"errorCode":"",` +
		`"result":null,"createdAt":"1970-01-01T00:00:00Z","claimedAt":null,"failedAt":null,"consumedAt":null,"updatedAt":"1970-01-01T00:00:00Z","attempts":[],"backgroundJobId":"","flowId":""}`
	if got != wantPending {
		t.Fatalf("无认领通知详情字节 = %s\nwant %s", got, wantPending)
	}
	// bash 来源（doc/82 §6.5）：orchestrationId 与 taskId 为空串，末位 backgroundJobId 带命令号，
	// 前端据此打开命令详情；result 恒 null（结果走 job 的输出端点，不走 Task 结果视图）。
	got = mustJSON(t, agentNotificationView{
		NotificationID: "an_3", Kind: "bash_job_finished", Status: notifStatusPending,
		BackgroundJobID: "bj_1",
		CreatedAt:       time.Unix(0, 0).UTC(), UpdatedAt: time.Unix(0, 0).UTC(),
		Attempts: []notificationAttemptView{},
	})
	const wantBash = `{"notificationId":"an_3","orchestrationId":"","taskId":"","kind":"bash_job_finished","status":"pending","runId":"","attempt":0,"errorCode":"",` +
		`"result":null,"createdAt":"1970-01-01T00:00:00Z","claimedAt":null,"failedAt":null,"consumedAt":null,"updatedAt":"1970-01-01T00:00:00Z","attempts":[],"backgroundJobId":"bj_1","flowId":""}`
	if got != wantBash {
		t.Fatalf("bash 通知详情字节 = %s\nwant %s", got, wantBash)
	}
}

// TestContractNotificationRetryBytes 钉住人工重试的 data 与失败信封（doc/73 §4.2；施工包 §4.2）。
// 202 新尝试 / 200 已有处理中的 run：notificationId → runId → status → attempt；
// 404 117003、409 117109／117110／112101、403 111203 的文案逐字。
func TestContractNotificationRetryBytes(t *testing.T) {
	got := mustJSON(t, notificationRetryView{
		NotificationID: "an_1", RunID: "r_2", Status: notifStatusClaimed, Attempt: 2,
	})
	const wantNew = `{"notificationId":"an_1","runId":"r_2","status":"claimed","attempt":2}`
	if got != wantNew {
		t.Fatalf("重试新尝试字节 = %s\nwant %s", got, wantNew)
	}
	got = mustJSON(t, notificationRetryView{
		NotificationID: "an_1", RunID: "r_1", Status: notifStatusClaimed, Attempt: 1,
	})
	const wantExisting = `{"notificationId":"an_1","runId":"r_1","status":"claimed","attempt":1}`
	if got != wantExisting {
		t.Fatalf("重试已有尝试字节 = %s\nwant %s", got, wantExisting)
	}

	cases := []struct {
		code    int
		message string
		want    string
	}{
		{codeNotifMissing, "找不到这条通知", `{"code":117003,"message":"找不到这条通知","data":null}`},
		{codeNotifNotRetryable, "这条通知现在不能重新处理", `{"code":117109,"message":"这条通知现在不能重新处理","data":null}`},
		{codeArtifactInvalid, "结果产物已不可读取", `{"code":117110,"message":"结果产物已不可读取","data":null}`},
		{codeSessionRunning, "这场会话正在生成，请稍后再试", `{"code":112101,"message":"这场会话正在生成，请稍后再试","data":null}`},
		{codeForbidden, "没有权限做这件事", `{"code":111203,"message":"没有权限做这件事","data":null}`},
	}
	for _, c := range cases {
		got = mustJSON(t, httpapi.Envelope{Code: c.code, Message: c.message, Data: nil})
		if got != c.want {
			t.Fatalf("重试失败信封字节 = %s\nwant %s", got, c.want)
		}
	}
}

// TestContractPublicationRetryBytes 钉住 retry-publication 的 data 与两个端点的失败信封
// （doc/74 §4.4/§4.5；施工包 §4.4/§4.5）。真实字节来自 2026-11-12 隔离引擎 curl
// （tmp/74 探针 probe6.out B3/B4/A2–A9/B5/B6/C3）：
// data 字段序 taskId → runId → status → publicationEpoch；202 新处理 run 与 200 幂等命中同形。
func TestContractPublicationRetryBytes(t *testing.T) {
	got := mustJSON(t, publicationRetryView{
		TaskID: "at_01M777EHF1QR09R69TKCWKY7Y5", RunID: "r_01M777EQG8HF8W38GDJPZZGRG5",
		Status: "running", PublicationEpoch: 2,
	})
	const want = `{"taskId":"at_01M777EHF1QR09R69TKCWKY7Y5","runId":"r_01M777EQG8HF8W38GDJPZZGRG5","status":"running","publicationEpoch":2}`
	if got != want {
		t.Fatalf("重新发布字节 = %s\nwant %s", got, want)
	}

	cases := []struct {
		code    int
		message string
		want    string
	}{
		{codeArtifactInvalid, "结果产物已不可读取", `{"code":117110,"message":"结果产物已不可读取","data":null}`},
		{codeTaskMissing, "找不到这件任务", `{"code":117001,"message":"找不到这件任务","data":null}`},
		{codeMissingToken, "请先登录", `{"code":111102,"message":"请先登录","data":null}`},
		{codeTaskNotRepublishable, "这件任务现在不能重新发布", `{"code":117112,"message":"这件任务现在不能重新发布","data":null}`},
		{codeForbidden, "没有权限做这件事", `{"code":111203,"message":"没有权限做这件事","data":null}`},
	}
	for _, c := range cases {
		got = mustJSON(t, httpapi.Envelope{Code: c.code, Message: c.message, Data: nil})
		if got != c.want {
			t.Fatalf("产物/重新发布失败信封字节 = %s\nwant %s", got, c.want)
		}
	}
}

// TestContractWorkspaceConfigErrBytes 钉住工作区配置/发布准入的失败信封（doc/74 §4.1/§4.3）。
// 真实字节来自隔离引擎 curl（8948，2026-11-12）：117111 的 data 是 gin.H{"reason":…}（map 按键序），
// 117113 在 POST /api/runs 准入处挡下（workspaces.publication_orchestration_id 非空），data 恒 null。
func TestContractWorkspaceConfigErrBytes(t *testing.T) {
	reasons := []string{
		"workspaceMode 只允许 shared 或 isolated",
		"共享工作区不接受 verifyCommand",
		"verifyCommand 超过 4000 字节",
	}
	for _, r := range reasons {
		got := mustJSON(t, httpapi.Envelope{Code: codeWorkspaceConfigInvalid, Message: "工作区配置不合法", Data: gin.H{"reason": r}})
		want := `{"code":117111,"message":"工作区配置不合法","data":{"reason":"` + r + `"}}`
		if got != want {
			t.Fatalf("工作区配置失败信封字节 = %s\nwant %s", got, want)
		}
	}
	got := mustJSON(t, httpapi.Envelope{Code: codeWorkspacePublishing, Message: "项目正在发布结果，请稍后再试", Data: nil})
	const wantPublishing = `{"code":117113,"message":"项目正在发布结果，请稍后再试","data":null}`
	if got != wantPublishing {
		t.Fatalf("发布准入失败信封字节 = %s\nwant %s", got, wantPublishing)
	}
}

// TestContractSuccessorBytes 钉住继任组创建／交接／组详情尾字段与项目删除成功体
// （doc/75 §4.1/§4.3/§4.4；doc/76 §4/§6.4）。真实字节来自 2026-11-12 隔离引擎 curl
// （expected.json 的 61-goal-replan / 62-project-layout / 63-project-delete-cleanup）：
// 创建 202 四键序；handoff 200 五键序；组详情只在继任组末尾追加 replanOf/replanDepth；
// 删除成功体在 status 后加 cleanup；旧布局入口统一 409 117116。
func TestContractSuccessorBytes(t *testing.T) {
	got := mustJSON(t, successorResp{
		OrchestrationID: "or_s", Status: "active", ReplanOf: "or_o", ReplanDepth: 1,
	})
	const wantCreate = `{"orchestrationId":"or_s","status":"active","replanOf":"or_o","replanDepth":1}`
	if got != wantCreate {
		t.Fatalf("继任创建字节 = %s\nwant %s", got, wantCreate)
	}

	got = mustJSON(t, handoffView{
		OrchestrationID: "or_s", ReplanOf: "or_o", ReplanDepth: 1,
		Reuse: []handoffReuseEntry{{TaskID: "at_a", ResultRevision: 1}},
		Body:  "\n# 为什么重规划\n\n局部换路\n",
	})
	const wantHandoff = `{"orchestrationId":"or_s","replanOf":"or_o","replanDepth":1,"reuse":[{"taskId":"at_a","resultRevision":1}],"body":"\n# 为什么重规划\n\n局部换路\n"}`
	if got != wantHandoff {
		t.Fatalf("交接读取字节 = %s\nwant %s", got, wantHandoff)
	}

	t0 := time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)
	base := orchestrationBody{
		OrchestrationID: "or_o", Goal: "g", Status: "active", CreatedAt: t0, UpdatedAt: t0,
	}
	const wantBase = `{"orchestrationId":"or_o","goal":"g","workspaceId":"","sourceSessionId":"","status":"active","finalTaskId":"","planRevision":0,"planHold":false,"deliveryStatus":"","deliveryRunId":"","deliveryErrorCode":"","createdAt":"2026-11-12T00:00:00Z","finishedAt":null,"deliveredAt":null,"updatedAt":"2026-11-12T00:00:00Z"}`
	got = mustJSON(t, base)
	if got != wantBase {
		t.Fatalf("非继任组详情字节 = %s\nwant %s", got, wantBase)
	}
	succ := base
	succ.ReplanOf, succ.ReplanDepth = "or_g", 1
	const wantSuccTail = `,"updatedAt":"2026-11-12T00:00:00Z","replanOf":"or_g","replanDepth":1}`
	got = mustJSON(t, succ)
	if !strings.HasSuffix(got, wantSuccTail) {
		t.Fatalf("继任组详情尾字节 = %s\nwant 尾 %s", got, wantSuccTail)
	}

	// 删除成功体是 handler 内的匿名结构（字段序 status → cleanup）。
	type deleteResult struct {
		Status  string `json:"status"`
		Cleanup string `json:"cleanup"`
	}
	got = mustJSON(t, deleteResult{Status: "deleted", Cleanup: "done"})
	const wantDone = `{"status":"deleted","cleanup":"done"}`
	if got != wantDone {
		t.Fatalf("删除成功体字节 = %s\nwant %s", got, wantDone)
	}
	got = mustJSON(t, deleteResult{Status: "deleted", Cleanup: "pending"})
	const wantPending = `{"status":"deleted","cleanup":"pending"}`
	if got != wantPending {
		t.Fatalf("删除待补偿体字节 = %s\nwant %s", got, wantPending)
	}

	cases := []struct {
		code    int
		message string
		want    string
	}{
		{codeLayoutUnmigrated, "这个项目还需要迁移目录后才能使用", `{"code":117116,"message":"这个项目还需要迁移目录后才能使用","data":null}`},
		{codeHandoffMissing, "找不到这次重规划交接", `{"code":117004,"message":"找不到这次重规划交接","data":null}`},
		{codeSuccessorNotAllowed, "这个编排组现在不能创建继任组", `{"code":117114,"message":"这个编排组现在不能创建继任组","data":null}`},
	}
	for _, c := range cases {
		got = mustJSON(t, httpapi.Envelope{Code: c.code, Message: c.message, Data: nil})
		if got != c.want {
			t.Fatalf("继任/布局失败信封字节 = %s\nwant %s", got, c.want)
		}
	}
	// 117115 的 data 是 gin.H{"reason":…}（map 按键序）；真实原因来自 store 的纯校验。
	reason := `目标可行性判定必须是 feasible 才能创建继任组（当前 "不确定"）`
	got = mustJSON(t, httpapi.Envelope{Code: codeSuccessorInvalid, Message: "继任方案不合法", Data: gin.H{"reason": reason}})
	want := `{"code":117115,"message":"继任方案不合法","data":{"reason":"` + `目标可行性判定必须是 feasible 才能创建继任组（当前 \"不确定\"）` + `"}}`
	if got != want {
		t.Fatalf("117115 失败信封字节 = %s\nwant %s", got, want)
	}
}

// doc/84 对话诊断契约字节见 internal/dialogue/contract_bytes_test.go（git mv 后随 DTO 迁入）。

// ── doc/92 Flow v2（用例 87–98）────────────────────────────────────────────
// 期望字节取自 2026-11-27 隔离引擎 8943 的真实 curl；取证文件：
// tmp/92-Flow项目进程与用户触发恢复/flow-v2-contract-curl-evidence.txt。
// 这里只 marshal DTO/信封，不打模型、不连 PG/Redis。

// TestContractFlowV2DetailBytes 钉住详情 32 键顺序，以及 calls/executions 的嵌套顺序。
// resource 没有快照时必须是显式 null，不能省略；result 保留脚本终值的 JSON 键序。
func TestContractFlowV2DetailBytes(t *testing.T) {
	t0 := time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)
	got := mustJSON(t, httpapi.Envelope{Code: 0, Message: "", Data: FlowDetail{
		FlowID: "fl_1", WorkspaceID: "ws_1", SourceSessionID: "s_1", SourceRunID: "r_1",
		Goal: "Flow 契约 b", Status: "succeeded", Health: "normal", CurrentPhase: "",
		Script: "result = {}", Args: json.RawMessage(`{}`), AllowAgents: []string{}, StopIntent: "",
		Calls: []FlowCallView{{
			CallID: "fc_1", CallSeq: 1, ExecutionID: "fe_1", AttemptNo: 1,
			Key: "a", Label: "调用甲", Agent: "researcher", Prompt: "调研",
			OutputSchema: json.RawMessage(`null`), Status: "succeeded", Resource: nil,
			CreatedAt: t0, StartedAt: &t0, FinishedAt: &t0,
		}},
		Executions: []FlowExecutionView{{
			ExecutionID: "fe_1", AttemptNo: 1, Status: "succeeded", Health: "normal",
			Resource: nil, StartedAt: &t0, FinishedAt: &t0,
		}},
		HasResult: true, Result: json.RawMessage(`{"report_md":"# 发布验收甲","ok":true}`),
		RecoveryDepth: 0, LinkedTaskIDs: []string{},
		CreatedAt: t0, StartedAt: &t0, FinishedAt: &t0, UpdatedAt: t0,
		ResultPath: "2026-11-23-发布验收甲.md", ResultPublishStatus: "blocked",
		ResultPublishError: "mkdir content: 只读文件系统",
	}})
	const want = `{"code":0,"message":"","data":{"flowId":"fl_1","workspaceId":"ws_1","sourceSessionId":"s_1","sourceRunId":"r_1","goal":"Flow 契约 b","status":"succeeded","health":"normal","currentPhase":"","script":"result = {}","args":{},"allowAgents":[],"stopIntent":"","calls":[{"callId":"fc_1","callSeq":1,"executionId":"fe_1","attemptNo":1,"key":"a","label":"调用甲","phase":"","agent":"researcher","prompt":"调研","outputSchema":null,"status":"succeeded","modelRounds":0,"inputTokens":0,"outputTokens":0,"lastProgress":"","activeCommand":"","activeCommandCount":0,"activeCommandStartedAt":null,"activeCommandOutputPath":"","resource":null,"resultPath":"","error":null,"createdAt":"2026-11-27T00:00:00Z","startedAt":"2026-11-27T00:00:00Z","finishedAt":"2026-11-27T00:00:00Z"}],"executions":[{"executionId":"fe_1","attemptNo":1,"status":"succeeded","binaryBuildId":"","driverInstanceId":"","health":"normal","resource":null,"error":null,"startedAt":"2026-11-27T00:00:00Z","finishedAt":"2026-11-27T00:00:00Z"}],"hasResult":true,"result":{"report_md":"# 发布验收甲","ok":true},"error":null,"settleError":null,"recoveryOf":"","recoveryDepth":0,"chainProcessCount":0,"chainProcessReserved":0,"linkedTaskIds":[],"handoffFlowId":"","lastHeartbeatAt":null,"createdAt":"2026-11-27T00:00:00Z","startedAt":"2026-11-27T00:00:00Z","finishedAt":"2026-11-27T00:00:00Z","updatedAt":"2026-11-27T00:00:00Z","resultPath":"2026-11-23-发布验收甲.md","resultPublishStatus":"blocked","resultPublishError":"mkdir content: 只读文件系统"}}`
	if got != want {
		t.Fatalf("Flow v2 详情字节 = %s\nwant %s", got, want)
	}
}

// TestContractFlowV2ListHistoryBytes 钉住列表行（含 counts 八键）与历史事件行。
// 真实历史按 eventSeq 倒序；nextCursor 是不透明字节，这里只钉它在 data 中的位置。
func TestContractFlowV2ListHistoryBytes(t *testing.T) {
	t0 := time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)
	item := FlowListItem{
		FlowID: "fl_1", Goal: "Flow 契约 w", Status: "waiting_user", CurrentPhase: "",
		Counts: FlowCounts{Attention: 1}, SourceSessionID: "s_1", SourceRunID: "r_1",
		CreatedAt: t0, UpdatedAt: t0,
	}
	got := mustJSON(t, httpapi.Envelope{Code: 0, Message: "", Data: FlowListData{Flows: []FlowListItem{item}, NextCursor: "cursor"}})
	const wantList = `{"code":0,"message":"","data":{"flows":[{"flowId":"fl_1","goal":"Flow 契约 w","status":"waiting_user","currentPhase":"","counts":{"total":0,"queued":0,"running":0,"succeeded":0,"failed":0,"interrupted":0,"cancelled":0,"attention":1},"sourceSessionId":"s_1","sourceRunId":"r_1","recoveryOf":"","recoveryDepth":0,"chainProcessCount":0,"resultPath":"","resultPublishStatus":"","createdAt":"2026-11-27T00:00:00Z","updatedAt":"2026-11-27T00:00:00Z"}],"nextCursor":"cursor"}}`
	if got != wantList {
		t.Fatalf("Flow v2 列表字节 = %s\nwant %s", got, wantList)
	}

	got = mustJSON(t, httpapi.Envelope{Code: 0, Message: "", Data: FlowHistoryData{
		Events: []FlowEventView{
			{EventSeq: 3, Kind: "log", Text: "事件 3", Payload: json.RawMessage(`{"n":3}`), CreatedAt: t0},
			{EventSeq: 2, Kind: "log", Text: "事件 2", Payload: json.RawMessage(`{"n":2}`), CreatedAt: t0},
		},
		NextCursor: "eyJzZXEiOjJ9",
	}})
	const wantHistory = `{"code":0,"message":"","data":{"events":[{"eventSeq":3,"kind":"log","executionId":"","callId":"","text":"事件 3","payload":{"n":3},"createdAt":"2026-11-27T00:00:00Z"},{"eventSeq":2,"kind":"log","executionId":"","callId":"","text":"事件 2","payload":{"n":2},"createdAt":"2026-11-27T00:00:00Z"}],"nextCursor":"eyJzZXEiOjJ9"}}`
	if got != wantHistory {
		t.Fatalf("Flow v2 历史字节 = %s\nwant %s", got, wantHistory)
	}
}

// TestContractFlowV2ControlAndErrorBytes 钉住 stop/abandon/republish 的 data 与 HTTP 状态，
// 以及 retired、未知 id、坏游标等失败信封。状态迁移本身由活体断言，不在这里连存储。
func TestContractFlowV2ControlAndErrorBytes(t *testing.T) {
	assertEnvelope := func(httpStatus, code int, message string, data any, want string) {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		writeEnvelope(c, httpStatus, code, message, data)
		if w.Code != httpStatus || w.Body.String() != want {
			t.Fatalf("Flow 信封 = HTTP %d %s\nwant HTTP %d %s", w.Code, w.Body.String(), httpStatus, want)
		}
	}
	assertEnvelope(http.StatusOK, 0, "", FlowControlData{FlowID: "fl_1", Status: "stopped"},
		`{"code":0,"message":"","data":{"flowId":"fl_1","status":"stopped"}}`)
	assertEnvelope(http.StatusAccepted, 0, "", FlowControlData{FlowID: "fl_1", Status: "stopping"},
		`{"code":0,"message":"","data":{"flowId":"fl_1","status":"stopping"}}`)
	assertEnvelope(http.StatusOK, 0, "", FlowRepublishData{FlowID: "fl_1", ResultPublishStatus: "pending"},
		`{"code":0,"message":"","data":{"flowId":"fl_1","resultPublishStatus":"pending"}}`)
	assertEnvelope(http.StatusGone, 120204, "这个 Flow 操作已下线", nil,
		`{"code":120204,"message":"这个 Flow 操作已下线","data":null}`)
	assertEnvelope(http.StatusNotFound, 120001, "找不到这个 Flow", nil,
		`{"code":120001,"message":"找不到这个 Flow","data":null}`)
	assertEnvelope(http.StatusBadRequest, 120101, "Flow 请求不合法", gin.H{"reason": "游标不合法"},
		`{"code":120101,"message":"Flow 请求不合法","data":{"reason":"游标不合法"}}`)
	assertEnvelope(http.StatusConflict, 120103, "这个 Flow 现在不能执行这个操作", nil,
		`{"code":120103,"message":"这个 Flow 现在不能执行这个操作","data":null}`)
	assertEnvelope(http.StatusConflict, 120205, "项目还有未完成的工作", nil,
		`{"code":120205,"message":"项目还有未完成的工作","data":null}`)
	assertEnvelope(http.StatusConflict, 117113, "项目正在发布结果，请稍后再试", nil,
		`{"code":117113,"message":"项目正在发布结果，请稍后再试","data":null}`)
	assertEnvelope(http.StatusBadRequest, 120106, "Flow 结果当前状态不可重新发布", nil,
		`{"code":120106,"message":"Flow 结果当前状态不可重新发布","data":null}`)
}

// TestContractFlowV2NotificationBytes 钉住通知 DTO 的十二键顺序与显式 null。
// 真实 dismiss 返回完整 DTO（不是两键投影）；列表外层为 items→nextCursor→pendingCount。
func TestContractFlowV2NotificationBytes(t *testing.T) {
	t0 := time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)
	item := FlowNotificationDTO{
		NotificationID: "fn_1", FlowID: "fl_1", Kind: "flow_waiting", Status: "dismissed",
		Title: "Flow 契约 w", CreatedAt: t0, UpdatedAt: t0,
	}
	got := mustJSON(t, httpapi.Envelope{Code: 0, Message: "", Data: item})
	const want = `{"code":0,"message":"","data":{"notificationId":"fn_1","flowId":"fl_1","relatedFlowId":"","taskId":"","kind":"flow_waiting","status":"dismissed","executionId":"","title":"Flow 契约 w","createdAt":"2026-11-27T00:00:00Z","updatedAt":"2026-11-27T00:00:00Z","resolvedAt":null}}`
	if got != want {
		t.Fatalf("Flow 通知 DTO 字节 = %s\nwant %s", got, want)
	}
	got = mustJSON(t, httpapi.Envelope{Code: 0, Message: "", Data: FlowNotificationListData{
		Items: []FlowNotificationDTO{item}, NextCursor: "", PendingCount: 0,
	}})
	const wantList = `{"code":0,"message":"","data":{"items":[{"notificationId":"fn_1","flowId":"fl_1","relatedFlowId":"","taskId":"","kind":"flow_waiting","status":"dismissed","executionId":"","title":"Flow 契约 w","createdAt":"2026-11-27T00:00:00Z","updatedAt":"2026-11-27T00:00:00Z","resolvedAt":null}],"nextCursor":"","pendingCount":0}}`
	if got != wantList {
		t.Fatalf("Flow 通知列表字节 = %s\nwant %s", got, wantList)
	}
}

// —— Cookie 会话契约（施工包 auth-cookie-session §8.1）——
//
// 期望字节不是手写的：2026-12-03 从隔离引擎（127.0.0.1:8943，PG tako_cookie）实跑抄下：
//
//	POST /api/auth/login 响应头新增
//	Set-Cookie: tako_session=64hex; Path=/; Max-Age=604800; HttpOnly; Secure; SameSite=Lax
//	body data 字段序不变：accessToken→tokenType→expiresIn→refreshToken→user→activeTenant→memberships
//	cookie 无效/过期/被撤一律 401 {"code":111102,"message":"请先登录","data":null}
//	异源 Origin 的 POST → 403 {"code":111106,"message":"请求来源不被信任","data":null}
//
// 这一组要真库（PG+Redis）——newTestStore 与 identity_test.go 同一套底座；
// 纯信封字节断言在文件开头，不打库。

// newCookieAuthRouter 起一套带真实 Auth 的路由（PG/Redis 隔离库）。
func newCookieAuthRouter(t *testing.T) (*gin.Engine, *Store) {
	t.Helper()
	s := newTestStore(t, testLease, testTTL)
	t.Setenv("TAKO_JWT_SECRET", "contract-test-jwt-secret-32bytes-ok!")
	a, err := NewAuth(s, false)
	if err != nil {
		t.Fatal(err)
	}
	return NewRouter(s, 200, false, nil, 3, a, ""), s
}

// seedCookieUser 直插一套账号（signup 等价物），返回登录邮箱与租户 id。
func seedCookieUser(t *testing.T, s *Store, email string) (string, string) {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte("strong-pass-1"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	user, tenant, _, err := s.Signup(context.Background(), email, string(hash))
	if err != nil {
		t.Fatal(err)
	}
	return user.Email, tenant.ID
}

func cookieLogin(t *testing.T, r *gin.Engine, email string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login",
		strings.NewReader(`{"identifier":"`+email+`","password":"strong-pass-1"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	return w
}

// sessionCookieValue 取 login 响应里 tako_session 的值。
func sessionCookieValue(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	for _, ck := range w.Result().Cookies() {
		if ck.Name == webSessionCookie {
			return ck.Value
		}
	}
	t.Fatalf("login 响应没有 %s cookie", webSessionCookie)
	return ""
}

// TestContractCookieLoginSetCookieBytes 钉住 login 的 Set-Cookie 属性与 body 字段序。
// body 字段序 = 2026-12-03 隔离引擎实跑（改造前也是这个序——§4 要求 body 一字不动）；
// cookie 值是 32 字节 crypto/rand 的 hex（64 个十六进制字符），属性四件套逐项断言。
func TestContractCookieLoginSetCookieBytes(t *testing.T) {
	r, s := newCookieAuthRouter(t)
	email, _ := seedCookieUser(t, s, "cookie-login@example.com")
	w := cookieLogin(t, r, email)
	if w.Code != http.StatusOK {
		t.Fatalf("login = %d %s", w.Code, w.Body.String())
	}
	var ck *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == webSessionCookie {
			ck = c
			break
		}
	}
	if ck == nil {
		t.Fatal("login 响应没有 tako_session Set-Cookie")
	}
	if len(ck.Value) != 64 {
		t.Fatalf("cookie 值长度 = %d，want 64（32 字节 hex）", len(ck.Value))
	}
	if !ck.HttpOnly || !ck.Secure || ck.SameSite != http.SameSiteLaxMode || ck.Path != "/" {
		t.Fatalf("cookie 属性 = %+v（要 HttpOnly/Secure/Lax/Path=/）", ck)
	}
	// body data 字段序（实跑字节）：accessToken→tokenType→expiresIn→refreshToken→
	// user→activeTenant→memberships。字段换个位置就是契约漂移。
	body := w.Body.String()
	order := []string{`"accessToken"`, `"tokenType"`, `"expiresIn"`, `"refreshToken"`,
		`"user"`, `"activeTenant"`, `"memberships"`}
	pos := -1
	for _, k := range order {
		i := strings.Index(body, k)
		if i < 0 || i < pos {
			t.Fatalf("login data 字段序漂移：%s 出现在 %d（前一个 %d）\nbody=%s", k, i, pos, body)
		}
		pos = i
	}
}

// TestContractCookieAuthGate 钉住 cookie 路径鉴权的多种拒绝态与放行态：
// 携带有效 cookie → 200；无 cookie / 伪造 sid / 被撤销 sid / 过期 sid / 会话租户失效
// → 一律 401 {"code":111102,"message":"请先登录","data":null}（浏览器端不区分原因，施工包 §4）。
func TestContractCookieAuthGate(t *testing.T) {
	r, s := newCookieAuthRouter(t)
	email, _ := seedCookieUser(t, s, "cookie-gate@example.com")

	w := cookieLogin(t, r, email)
	sid := sessionCookieValue(t, w)

	me := func(cookieVal string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
		if cookieVal != "" {
			req.AddCookie(&http.Cookie{Name: webSessionCookie, Value: cookieVal})
		}
		r.ServeHTTP(w, req)
		return w
	}
	const want401 = `{"code":111102,"message":"请先登录","data":null}`

	if got := me(sid); got.Code != http.StatusOK {
		t.Fatalf("有效 cookie → me = %d %s", got.Code, got.Body.String())
	}
	for name, val := range map[string]string{
		"无cookie": "",
		"伪造sid":   "deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef",
	} {
		if got := me(val); got.Code != http.StatusUnauthorized || got.Body.String() != want401 {
			t.Fatalf("%s → me = %d %s\nwant %s", name, got.Code, got.Body.String(), want401)
		}
	}
	// 撤销 sid → 401
	if err := s.RevokeWebSession(context.Background(), sid); err != nil {
		t.Fatal(err)
	}
	if got := me(sid); got.Code != http.StatusUnauthorized || got.Body.String() != want401 {
		t.Fatalf("撤销sid → me = %d %s", got.Code, got.Body.String())
	}
	// 过期 sid → 401（行还在，expires_at 已过）
	sid2 := sessionCookieValue(t, cookieLogin(t, r, email))
	if err := s.db.Model(&WebSession{}).Where("id = ?", sid2).
		Update("expires_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	if got := me(sid2); got.Code != http.StatusUnauthorized || got.Body.String() != want401 {
		t.Fatalf("过期sid → me = %d %s", got.Code, got.Body.String())
	}
	// 会话行 tenant 失效（被移出工作区）→ 401：规则 4，不等业务端点炸
	sid3 := sessionCookieValue(t, cookieLogin(t, r, email))
	var row WebSession
	if err := s.db.Where("id = ?", sid3).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Where("tenant_id = ? AND user_id = ?", row.TenantID, row.UserID).
		Delete(&TenantMember{}).Error; err != nil {
		t.Fatal(err)
	}
	if got := me(sid3); got.Code != http.StatusUnauthorized || got.Body.String() != want401 {
		t.Fatalf("租户失效 → me = %d %s", got.Code, got.Body.String())
	}
}

// TestContractOriginGuardBytes 钉住 Origin 校验（施工包 §8.1）：
// 异源 Origin 的 POST → 403 111106；同源 / 无 Origin 放行；GET 不校验；
// 同站不同端口（Lax 拦不住的 same-site）也必须拦。
func TestContractOriginGuardBytes(t *testing.T) {
	r, s := newCookieAuthRouter(t)
	email, _ := seedCookieUser(t, s, "origin-guard@example.com")
	post := func(origin string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login",
			strings.NewReader(`{"identifier":"`+email+`","password":"strong-pass-1"}`))
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		r.ServeHTTP(w, req)
		return w
	}
	const want403 = `{"code":111106,"message":"请求来源不被信任","data":null}`
	// httptest.NewRequest 的默认 Host 是 example.com（无端口 → http 缺省 80）。
	if got := post("http://evil.example"); got.Code != http.StatusForbidden || got.Body.String() != want403 {
		t.Fatalf("异源 Origin → %d %s\nwant %s", got.Code, got.Body.String(), want403)
	}
	// Origin 解析不出（"null"，沙箱 iframe）→ 不信任。
	if got := post("null"); got.Code != http.StatusForbidden || got.Body.String() != want403 {
		t.Fatalf("Origin=null → %d %s", got.Code, got.Body.String())
	}
	if got := post("http://example.com"); got.Code != http.StatusOK {
		t.Fatalf("同源 Origin → %d %s", got.Code, got.Body.String())
	}
	if got := post(""); got.Code != http.StatusOK {
		t.Fatalf("无 Origin（curl）→ %d %s", got.Code, got.Body.String())
	}
	// GET 不校验：带异源 Origin 的 GET 照常走到鉴权（无凭证 401 111102）。
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	req.Header.Set("Origin", "http://evil.example")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized || w.Body.String() != `{"code":111102,"message":"请先登录","data":null}` {
		t.Fatalf("GET+异源Origin → %d %s", w.Code, w.Body.String())
	}
	// 同站不同端口（example.com:9999 打 example.com）——Lax 拦不住的 same-site，这里必须拦。
	if got := post("http://example.com:9999"); got.Code != http.StatusForbidden {
		t.Fatalf("同站不同端口 → %d %s", got.Code, got.Body.String())
	}
}

// TestContractCookieSwitchTenantRotation 钉住 switch-tenant 的 cookie 路径：
// 成功 = sid 轮换（旧 sid 立即 401、新 sid 200）且响应 data 与 login 同形；
// 非成员 → 403 111201（codeNotMember）不变；Bearer 路径（带 Authorization 头）行为不变。
func TestContractCookieSwitchTenantRotation(t *testing.T) {
	r, s := newCookieAuthRouter(t)
	ctx := context.Background()
	email, personalID := seedCookieUser(t, s, "cookie-switch@example.com")
	var user User
	if err := s.db.Where("email = ?", email).Take(&user).Error; err != nil {
		t.Fatal(err)
	}
	team, _, err := s.CreateTeamTenant(ctx, user.ID, "Acme")
	if err != nil {
		t.Fatal(err)
	}
	// CreateTeamTenant 已把创建者设为 owner；这里的成员行是它的自然产物，不必再插。

	w := cookieLogin(t, r, email)
	sid1 := sessionCookieValue(t, w)

	switchReq := func(cookieVal string, body string, bearerToken string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/auth/switch-tenant", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if cookieVal != "" {
			req.AddCookie(&http.Cookie{Name: webSessionCookie, Value: cookieVal})
		}
		if bearerToken != "" {
			req.Header.Set("Authorization", "Bearer "+bearerToken)
		}
		r.ServeHTTP(w, req)
		return w
	}

	// cookie 路径：换到团队工作区 → 200 + 新 Set-Cookie + data 与 login 同形。
	got := switchReq(sid1, `{"tenantId":"`+team.ID+`"}`, "")
	if got.Code != http.StatusOK {
		t.Fatalf("switch(cookie) = %d %s", got.Code, got.Body.String())
	}
	sid2 := sessionCookieValue(t, got)
	if sid2 == sid1 || sid2 == "" {
		t.Fatalf("sid 没有轮换：old=%s new=%s", sid1, sid2)
	}
	if i, j := strings.Index(got.Body.String(), `"activeTenant"`), strings.Index(got.Body.String(), `"memberships"`); i < 0 || j < i {
		t.Fatalf("switch 响应 data 字段序漂移：%s", got.Body.String())
	}
	meWith := func(cookieVal string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
		req.AddCookie(&http.Cookie{Name: webSessionCookie, Value: cookieVal})
		r.ServeHTTP(w, req)
		return w
	}
	if m := meWith(sid1); m.Code != http.StatusUnauthorized {
		t.Fatalf("旧 sid 应 401，got %d %s", m.Code, m.Body.String())
	}
	if m := meWith(sid2); m.Code != http.StatusOK {
		t.Fatalf("新 sid 应 200，got %d %s", m.Code, m.Body.String())
	}
	// 非成员 → 403 codeNotMember=111201 不变（施工包 §4 写的「111204」是笔误：
	// 111204 是 codeNotOwner；既有字节以代码与实跑为准，一字不动）。
	if _, _, _, err := s.Signup(ctx, "stranger-switch@example.com", user.PasswordHash); err != nil {
		t.Fatal(err)
	}
	sidS := sessionCookieValue(t, cookieLogin(t, r, "stranger-switch@example.com"))
	got = switchReq(sidS, `{"tenantId":"`+team.ID+`"}`, "")
	if got.Code != http.StatusForbidden || got.Body.String() != `{"code":111201,"message":"你不是这个工作区的成员","data":null}` {
		t.Fatalf("非成员 switch = %d %s", got.Code, got.Body.String())
	}
	// Bearer 路径行为不变：带 Authorization 头 + body.refreshToken → 200（形状同 login）。
	bearerBody := cookieLogin(t, r, email).Body.String()
	rt := refreshTokenFromBody(t, bearerBody)
	got = switchReq("", `{"tenantId":"`+personalID+`","refreshToken":"`+rt+`"}`, bearerTokenFromBody(t, bearerBody))
	if got.Code != http.StatusOK {
		t.Fatalf("switch(Bearer) = %d %s", got.Code, got.Body.String())
	}
}

// bearerTokenFromBody / refreshTokenFromBody：从 login 响应体里抠 token（Bearer 路径
// 回归断言用）。字段序契约由 TestContractCookieLoginSetCookieBytes 钉住。
func bearerTokenFromBody(t *testing.T, body string) string {
	t.Helper()
	var parsed struct {
		Data struct {
			AccessToken string `json:"accessToken"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatal(err)
	}
	return parsed.Data.AccessToken
}

func refreshTokenFromBody(t *testing.T, body string) string {
	t.Helper()
	var parsed struct {
		Data struct {
			RefreshToken string `json:"refreshToken"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatal(err)
	}
	return parsed.Data.RefreshToken
}

// —— 模型配置面（doc/109 第一包 M4；契约 tmp/109-tako-mem/契约-模型配置面.md）——
//
// 期望字节不是手写的：2026-12-06 从隔离引擎（127.0.0.1:8952，PG tako_mem109）实跑抄下：
//
//	GET /api/me/model-slots
//	{"code":0,"message":"","data":{"slots":{"agent":null,"memory.extract":null,"embedding":null}}}
//	GET /api/me/model-slots/effective
//	{"code":0,"message":"","data":{"slots":{"agent":{"slot":"agent","level":"instance","ref":"deepseek/deepseek-flash","baseUrl":"","protocol":"","keyFP":"","origin":"i"},…}}}
//	PUT /api/me/model-slots/agent
//	{"code":0,"message":"","data":{"ref":"deepseek/deepseek-chat","baseUrl":"","protocol":"","keyFP":"889811770cb3","updatedAt":"2026-12-06T11:29:43Z"}}
//	DELETE /api/me/model-slots/agent
//	{"code":0,"message":"","data":null}
//
// 这一组不依赖 PG/Redis：只钉**响应形状**（字段序与键名），业务值由 runengine 的端点测试与活体断言兜。

// TestContractModelSlotViewBytes 钉住用户级一格的视图字段序：
// ref → baseUrl → protocol → keyFP → updatedAt。密钥明文不在里面。
func TestContractModelSlotViewBytes(t *testing.T) {
	got := mustJSON(t, modelSlotViewBody{
		Ref:       "deepseek/deepseek-chat",
		BaseURL:   "",
		Protocol:  "",
		KeyFP:     "889811770cb3",
		UpdatedAt: "2026-12-06T11:29:43Z",
	})
	const want = `{"ref":"deepseek/deepseek-chat","baseUrl":"","protocol":"","keyFP":"889811770cb3","updatedAt":"2026-12-06T11:29:43Z"}`
	if got != want {
		t.Fatalf("一格视图字节序漂移：\n得到 %s\n期望 %s", got, want)
	}
}

// TestContractModelSlotViewsBytes 钉住三格视图的**键序**：agent → memory.extract → embedding。
//
// 为什么用结构体不用 map：map 会被 JSON 编码器按字典序排（agent → embedding → memory.extract），
// 契约要求的顺序就变了。
func TestContractModelSlotViewsBytes(t *testing.T) {
	got := mustJSON(t, modelSlotViewsBody{})
	const want = `{"agent":null,"memory.extract":null,"embedding":null}`
	if got != want {
		t.Fatalf("三格视图键序漂移：\n得到 %s\n期望 %s", got, want)
	}
	one := mustJSON(t, modelSlotViewsBody{
		Agent: &modelSlotViewBody{Ref: "deepseek/deepseek-chat", KeyFP: "889811770cb3", UpdatedAt: "2026-12-06T11:29:43Z"},
	})
	const wantOne = `{"agent":{"ref":"deepseek/deepseek-chat","baseUrl":"","protocol":"","keyFP":"889811770cb3","updatedAt":"2026-12-06T11:29:43Z"},"memory.extract":null,"embedding":null}`
	if one != wantOne {
		t.Fatalf("三格视图（填了一格）字节漂移：\n得到 %s\n期望 %s", one, wantOne)
	}
}

// TestContractModelSlotEffectiveBytes 钉住生效视图的字段序：
// slot → level → ref → baseUrl → protocol → keyFP → origin。
func TestContractModelSlotEffectiveBytes(t *testing.T) {
	got := mustJSON(t, modelSlotEffectivesBody{
		Agent: modelSlotEffectiveBody{
			Slot: "agent", Level: "instance", Ref: "deepseek/deepseek-flash",
			BaseURL: "", Protocol: "", KeyFP: "", Origin: "i",
		},
		MemoryExtract: modelSlotEffectiveBody{
			Slot: "memory.extract", Level: "none", Ref: "", BaseURL: "", Protocol: "", KeyFP: "", Origin: "",
		},
		Embedding: modelSlotEffectiveBody{
			Slot: "embedding", Level: "none", Ref: "", BaseURL: "", Protocol: "", KeyFP: "", Origin: "",
		},
	})
	const want = `{"agent":{"slot":"agent","level":"instance","ref":"deepseek/deepseek-flash","baseUrl":"","protocol":"","keyFP":"","origin":"i"},` +
		`"memory.extract":{"slot":"memory.extract","level":"none","ref":"","baseUrl":"","protocol":"","keyFP":"","origin":""},` +
		`"embedding":{"slot":"embedding","level":"none","ref":"","baseUrl":"","protocol":"","keyFP":"","origin":""}}`
	if got != want {
		t.Fatalf("生效视图字节序漂移：\n得到 %s\n期望 %s", got, want)
	}
}

// TestContractRuntimeConfigOrgSlotsBytes 钉住组织级两格在 runtime-config 里的位置与形状。
//
// 老字段（modelRef / mcpServers / secrets / sandbox / teamInstructions / memory）**逐字节不变**，
// 两个新键是加法：没配是 null，配了是 {ref,baseUrl,protocol,keyFP}——**没有密钥**。
func TestContractRuntimeConfigOrgSlotsBytes(t *testing.T) {
	got := mustJSON(t, runtimeConfigView{
		ModelRef:   "deepseek/deepseek-flash",
		McpServers: map[string]McpServerConfig{},
		Sandbox:    runtimeSandbox{Network: false},
		Memory:     memoryRuntimeConfig{},
		MemoryExtract: &runtimeSlotView{
			Ref: "deepseek/deepseek-chat", BaseURL: "", Protocol: "", KeyFP: "6021ffa5485c",
		},
	})
	const want = `{"modelRef":"deepseek/deepseek-flash","mcpServers":{},"sandbox":{"network":false},"memory":{},` +
		`"memoryExtract":{"ref":"deepseek/deepseek-chat","baseUrl":"","protocol":"","keyFP":"6021ffa5485c"},"embedding":null}`
	if got != want {
		t.Fatalf("runtime-config 字节序漂移：\n得到 %s\n期望 %s", got, want)
	}
}

// ===== 用例 117：换票端点（tm 第二包 M6）=====

// TestContractMemoryTokenBytes 钉住换票端点响应体的键序：
// accessToken → tokenType → expiresIn（tako 信封；expiresIn=900 写死）。
// 值由端点测试与活体兜底，这里只钉形状（与 111–115 同口径，不依赖 PG/Redis）。
func TestContractMemoryTokenBytes(t *testing.T) {
	got := mustJSON(t, memoryTokenData{
		AccessToken: "jwt-short-lived",
		TokenType:   "Bearer",
		ExpiresIn:   900,
	})
	const want = `{"accessToken":"jwt-short-lived","tokenType":"Bearer","expiresIn":900}`
	if got != want {
		t.Fatalf("换票端点响应字节漂移：\n得到 %s\n期望 %s", got, want)
	}
}
