package runengine

// 本文件：模型调用日志（doc/109 第一包 M7）在宿主这一侧的接缝。
//
// 一次模型调用要留下的一行：谁调的、哪个模型、用的哪一级配置、token 多少、多久、成没成。
// 三个写入点各自把一行交过来：
//
//	run 的每一次模型调用 —— trace.go 的 wrapChatModel（子代理的调用也经过它）；
//	记忆抽取             —— memory_host.go 的 planMemoryModel（建抽取客户端那一处）；
//	向量化               —— 内核的 Deps.Calls（app 那一侧转接）。
//
// **级别与指纹必须在「包的时候」给**：那一刻宿主刚解析出这一份配置，
// 此刻生效的是哪一级、哪一把密钥，只有那一刻知道；调用真发生时再问就晚了
// （配置可能已经改了，记录的就会对不上真正用的那一把）。
//
// 落库是**尽力而为**：写失败只打一条日志，绝不影响调用方（见 trace.go 的 recordModelCall）。

import (
	"context"
	"errors"
	"log"
	"regexp"
	"strconv"
	"strings"

	"github.com/Ykworm/yk-tako-mem/calllog"
)

// ModelCallSink 是模型调用日志的落库口。
//
// app 在装配时指过来（internal/app/calllog.go）；没指 = 不记（单测与没装这一套的部署）。
// 返回的错误由这一层记成一条日志——**调用方不许因为它失败**。
var ModelCallSink func(ctx context.Context, rec calllog.Record) error

// modelCallMeta 是「包的时候」交给包装器的身份。
type modelCallMeta struct {
	// Purpose 是用途：agent（run）| memory.extract（记忆抽取）。
	Purpose string
	// Origin 是来源：run | memory_job。
	Origin string
	// Level 是这一刻生效的级别：user | org | instance。
	Level string
	// KeyFP 是密钥指纹。**指纹，不是密钥**。
	KeyFP string
	// ReasoningLevel 是这次调用烘焙进客户端的思考档位（doc/111）。空串 = 没调。
	ReasoningLevel string
	// TenantID / UserID 是这一份配置替谁解析出来的。
	// 空 = 调用时从 ctx 的 principal 取（run 那一路的主模型）。
	TenantID string
	UserID   string
	// maskKeys 是这一份配置里的密钥明文。
	//
	// 它们**只为把失败原因里的密钥换成 ••••**（清洗函数要拿得到那把密钥）。
	// 不进任何日志、不进任何返回、不进广播。
	maskKeys []string
}

// agentCallMeta 是 run 那一路的默认身份（用途与来源固定，级别与指纹各处补）。
func agentCallMeta() modelCallMeta {
	return modelCallMeta{Purpose: calllog.PurposeAgent, Origin: calllog.OriginRun}
}

// extractCallMeta 是记忆抽取那一路的默认身份。
func extractCallMeta() modelCallMeta {
	return modelCallMeta{Purpose: calllog.PurposeMemoryExtract, Origin: calllog.OriginMemoryJob}
}

// apiKeyValues 从环境变量对里取出密钥明文（只 *_API_KEY）。
//
// 这几串明文只为清洗失败原因：它们不进任何日志、不进任何返回。
func apiKeyValues(env []string) []string {
	out := make([]string, 0, 2)
	for _, pair := range env {
		k, v, ok := strings.Cut(pair, "=")
		if !ok || !isAPIKeyEnv(k) || v == "" {
			continue
		}
		out = append(out, v)
	}
	return out
}

// ── 失败原因归类 ─────────────────────────────────────────────────────────────

// httpStatusRe 认消息里的 HTTP 状态：「status code: 401」「status 401」「HTTP 401」。
var httpStatusRe = regexp.MustCompile(`(?i)(?:http\s*status|status(?:\s*code)?)[\s:=]+(\d{3})\b`)

// vendorCodeRe 认消息里的厂商错误码：「code: invalid_api_key」「"code":"invalid_api_key"」。
var vendorCodeRe = regexp.MustCompile(`(?i)(?:error[\s_-]*code|code)["']?[\s:=]+["']?([A-Za-z0-9_.\-]{1,40})`)

// modelErrCode 把一次模型调用的失败归成**短词**。
//
// 只归类，不抄原始错误串：原始串可能带请求体、提示词、密钥。
// 归不出时返回空串——调用方改记**清洗过的**原文片段（截到 200、密钥换成 ••••）。
//
// 顺序：客户端自报的状态码 → 消息里的 HTTP 状态 → 厂商错误码。
func modelErrCode(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	// ① 客户端自报状态码（OpenAI 兼容客户端的 APIError 有这个方法）。
	var sc interface{ StatusCode() int }
	if errors.As(err, &sc) {
		if code := sc.StatusCode(); code >= 100 && code < 600 {
			return "http_" + strconv.Itoa(code)
		}
	}
	msg := err.Error()
	// ② 消息里的 HTTP 状态。
	if m := httpStatusRe.FindStringSubmatch(msg); m != nil {
		if code, err := strconv.Atoi(m[1]); err == nil && code >= 100 && code < 600 {
			return "http_" + strconv.Itoa(code)
		}
	}
	// ③ 厂商错误码（不是 HTTP 状态——那种上面已经归过了）。
	if m := vendorCodeRe.FindStringSubmatch(msg); m != nil {
		code := m[1]
		if n, err := strconv.Atoi(code); err == nil && n >= 100 && n < 600 {
			// 三位数且像状态码：不当厂商码用（宁可归不出来）。
			return ""
		}
		return "vendor_" + code
	}
	return ""
}

// modelErrText 把一次失败洗成能落库的一列。
//
// 归得出短词就用短词；归不出就用**清洗过的**原文片段（截到 200、密钥换成 ••••）。
func modelErrText(err error, maskKeys []string) string {
	if err == nil {
		return ""
	}
	if code := modelErrCode(err); code != "" {
		return calllog.SanitizeErrCode(code, maskKeys...)
	}
	return calllog.SanitizeErrCode(err.Error(), maskKeys...)
}

// logModelCallFailure 记一条「模型调用日志写不进去」的错误日志。
//
// **只记日志**：调用方的成败不受影响（这一层是尽力而为的）。
func logModelCallFailure(err error) {
	if err == nil {
		return
	}
	log.Printf("model call log: 写不进去（不影响这次调用）：%v", err)
}
