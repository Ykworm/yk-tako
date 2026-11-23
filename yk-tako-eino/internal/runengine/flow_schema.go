// flow_schema.go — outputSchema 的有界编译与验证（施工包 §10.2）。
//
// 支持子集：type（单字符串）、properties、required、additionalProperties（只认布尔）、
// items（单 schema）、enum、const、minLength/maxLength、minItems/maxItems、
// minProperties/maxProperties、minimum/maximum/exclusiveMinimum/exclusiveMaximum。
// 拒绝：$ref、format、pattern、自定义函数、组合关键字、未知关键字、重复 JSON 键、
// 非有限数、超深度、超节点、超字节。未知字段不能静默忽略。
//
// 编译发生在 step 被接受、子 Agent 启动前（施工包 §10.3）：schema 本身非法 = Flow 失败，
// 本批子 Agent 不启动。结果接受是纯函数校验：子 Agent 最终文本必须是且只是一个严格 JSON 值
// （允许首尾空白；不允许代码围栏、解释文字、第二个 JSON 值、重复键、NaN/Infinity）。
package runengine

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"
)

// flowSchemaError 是 schema 编译/校验失败的统一错误。编译失败 → Flow failed；
// 校验失败 → invalid_json / output_schema_mismatch，作为明确业务失败交给 JS。
type flowSchemaError struct {
	reason string
}

func (e *flowSchemaError) Error() string { return e.reason }

func flowSchemaFail(format string, args ...any) error {
	return &flowSchemaError{reason: fmt.Sprintf(format, args...)}
}

// flowSchemaNode 是编译产物。编译期把「能提前判的」全部判掉，验证期只做纯匹配。
type flowSchemaNode struct {
	typ                 string // null|boolean|object|array|number|integer|string；空 = 未声明
	properties          map[string]*flowSchemaNode
	required            map[string]bool
	additionalProps     bool // true = 允许未声明属性（缺省 true）；false = 只许声明的
	additionalPropsSet  bool
	items               *flowSchemaNode
	enum                []any
	constValue          any
	minLength, maxLength *int
	minItems, maxItems   *int
	minProps, maxProps  *int
	minimum             *float64
	maximum             *float64
	exclusiveMin        *float64
	exclusiveMax        *float64
}

// compileFlowSchema 校验并编译一个 outputSchema（原始 JSON 文本）。节点数与深度都有界。
func compileFlowSchema(raw string) (*flowSchemaNode, error) {
	if raw == "" {
		return nil, nil
	}
	// 重复键检测：json.Unmarshal 静默取最后一个，所以先用 useNumber + 手工扫描器。
	// 这里用 strictParseFromBytes 的等价物：整段文本先过重复键扫描。
	if err := checkDuplicateJSONKeys(raw); err != nil {
		return nil, flowSchemaFail("outputSchema %s", err.Error())
	}
	var root map[string]any
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&root); err != nil {
		return nil, flowSchemaFail("outputSchema 不是合法 JSON: %v", err)
	}
	nodes := 0
	node, err := compileSchemaNode(root, 0, &nodes)
	if err != nil {
		return nil, err
	}
	if nodes > flowMaxSchemaNodes {
		return nil, flowSchemaFail("outputSchema 节点数超过 %d", flowMaxSchemaNodes)
	}
	return node, nil
}

func compileSchemaNode(m map[string]any, depth int, nodes *int) (*flowSchemaNode, error) {
	if depth > flowMaxJSONDepth {
		return nil, flowSchemaFail("outputSchema 嵌套超过 %d 层", flowMaxJSONDepth)
	}
	*nodes++
	node := &flowSchemaNode{}
	// 已知关键字集合（未知字段拒绝）。
	allowed := map[string]bool{
		"type": true, "properties": true, "required": true, "additionalProperties": true,
		"items": true, "enum": true, "const": true,
		"minLength": true, "maxLength": true, "minItems": true, "maxItems": true,
		"minProperties": true, "maxProperties": true,
		"minimum": true, "maximum": true, "exclusiveMinimum": true, "exclusiveMaximum": true,
	}
	for k := range m {
		if !allowed[k] {
			return nil, flowSchemaFail("outputSchema 有不支持的关键字 %q", k)
		}
	}
	if v, ok := m["type"]; ok {
		s, ok := v.(string)
		if !ok {
			return nil, flowSchemaFail("outputSchema.type 必须是字符串")
		}
		switch s {
		case "null", "boolean", "object", "array", "number", "integer", "string":
			node.typ = s
		default:
			return nil, flowSchemaFail("outputSchema.type 不认识 %q", s)
		}
	}
	if v, ok := m["properties"]; ok {
		props, ok := v.(map[string]any)
		if !ok {
			return nil, flowSchemaFail("outputSchema.properties 必须是对象")
		}
		if node.typ != "" && node.typ != "object" {
			return nil, flowSchemaFail("outputSchema.properties 只在 type=object 下有意义")
		}
		node.properties = map[string]*flowSchemaNode{}
		for name, pv := range props {
			pm, ok := pv.(map[string]any)
			if !ok {
				return nil, flowSchemaFail("outputSchema.properties.%s 必须是对象", name)
			}
			sub, err := compileSchemaNode(pm, depth+1, nodes)
			if err != nil {
				return nil, err
			}
			node.properties[name] = sub
		}
	}
	if v, ok := m["required"]; ok {
		arr, ok := v.([]any)
		if !ok {
			return nil, flowSchemaFail("outputSchema.required 必须是字符串数组")
		}
		node.required = map[string]bool{}
		for _, item := range arr {
			s, ok := item.(string)
			if !ok {
				return nil, flowSchemaFail("outputSchema.required 必须是字符串数组")
			}
			node.required[s] = true
		}
		if node.typ != "" && node.typ != "object" {
			return nil, flowSchemaFail("outputSchema.required 只在 type=object 下有意义")
		}
	}
	if v, ok := m["additionalProperties"]; ok {
		b, ok := v.(bool)
		if !ok {
			return nil, flowSchemaFail("outputSchema.additionalProperties 只接受布尔值")
		}
		node.additionalProps = b
		node.additionalPropsSet = true
	}
	if v, ok := m["items"]; ok {
		im, ok := v.(map[string]any)
		if !ok {
			return nil, flowSchemaFail("outputSchema.items 必须是单个 schema 对象")
		}
		sub, err := compileSchemaNode(im, depth+1, nodes)
		if err != nil {
			return nil, err
		}
		node.items = sub
	}
	// enum / const：值必须是合法 JSON 标量或结构（存原值，验证期 deep-equal）。
	if v, ok := m["enum"]; ok {
		arr, ok := v.([]any)
		if !ok || len(arr) == 0 {
			return nil, flowSchemaFail("outputSchema.enum 必须是非空数组")
		}
		node.enum = arr
	}
	if v, ok := m["const"]; ok {
		node.constValue = v
	}
	// 长度 / 数量 / 数值范围：整数且 ≥ 0（长度类）。
	pair := func(key string) (*int, error) {
		v, ok := m[key]
		if !ok {
			return nil, nil
		}
		n, ok := v.(json.Number)
		if !ok {
			return nil, flowSchemaFail("outputSchema.%s 必须是整数", key)
		}
		f, err := n.Float64()
		if err != nil || f != math.Trunc(f) || f < 0 {
			return nil, flowSchemaFail("outputSchema.%s 必须是非负整数", key)
		}
		i := int(f)
		return &i, nil
	}
	var err error
	if node.minLength, err = pair("minLength"); err != nil {
		return nil, err
	}
	if node.maxLength, err = pair("maxLength"); err != nil {
		return nil, err
	}
	if node.minItems, err = pair("minItems"); err != nil {
		return nil, err
	}
	if node.maxItems, err = pair("maxItems"); err != nil {
		return nil, err
	}
	if node.minProps, err = pair("minProperties"); err != nil {
		return nil, err
	}
	if node.maxProps, err = pair("maxProperties"); err != nil {
		return nil, err
	}
	num := func(key string) (*float64, error) {
		v, ok := m[key]
		if !ok {
			return nil, nil
		}
		n, ok := v.(json.Number)
		if !ok {
			return nil, flowSchemaFail("outputSchema.%s 必须是数字", key)
		}
		f, err := n.Float64()
		if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
			return nil, flowSchemaFail("outputSchema.%s 必须是有限数字", key)
		}
		return &f, nil
	}
	if node.minimum, err = num("minimum"); err != nil {
		return nil, err
	}
	if node.maximum, err = num("maximum"); err != nil {
		return nil, err
	}
	if node.exclusiveMin, err = num("exclusiveMinimum"); err != nil {
		return nil, err
	}
	if node.exclusiveMax, err = num("exclusiveMaximum"); err != nil {
		return nil, err
	}
	return node, nil
}

// validateFlowSchemaValue 校验一个已解析的 JSON 值。深度超限 / 违反约束都返回失败。
func validateFlowSchemaValue(node *flowSchemaNode, v any, depth int) error {
	if depth > flowMaxJSONDepth {
		return flowSchemaFail("值嵌套超过 %d 层", flowMaxJSONDepth)
	}
	if node == nil {
		return nil
	}
	if node.constValue != nil {
		if !flowJSONEqual(v, node.constValue) {
			return flowSchemaFail("值不等于 const")
		}
	}
	if len(node.enum) > 0 {
		ok := false
		for _, e := range node.enum {
			if flowJSONEqual(v, e) {
				ok = true
				break
			}
		}
		if !ok {
			return flowSchemaFail("值不在 enum 内")
		}
	}
	switch node.typ {
	case "null":
		if v != nil {
			return flowSchemaFail("要求 null")
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return flowSchemaFail("要求 boolean")
		}
	case "string":
		s, ok := v.(string)
		if !ok {
			return flowSchemaFail("要求 string")
		}
		if node.minLength != nil && utf8.RuneCountInString(s) < *node.minLength {
			return flowSchemaFail("字符串短于 minLength")
		}
		if node.maxLength != nil && utf8.RuneCountInString(s) > *node.maxLength {
			return flowSchemaFail("字符串超过 maxLength")
		}
	case "integer":
		f, ok := jsonNumberFloat(v)
		if !ok {
			return flowSchemaFail("要求 integer")
		}
		if f != math.Trunc(f) {
			return flowSchemaFail("要求 integer")
		}
		if err := checkNumberBounds(node, f); err != nil {
			return err
		}
	case "number":
		f, ok := jsonNumberFloat(v)
		if !ok {
			return flowSchemaFail("要求 number")
		}
		if err := checkNumberBounds(node, f); err != nil {
			return err
		}
	case "array":
		arr, ok := v.([]any)
		if !ok {
			return flowSchemaFail("要求 array")
		}
		if node.minItems != nil && len(arr) < *node.minItems {
			return flowSchemaFail("数组短于 minItems")
		}
		if node.maxItems != nil && len(arr) > *node.maxItems {
			return flowSchemaFail("数组超过 maxItems")
		}
		for i, item := range arr {
			if err := validateFlowSchemaValue(node.items, item, depth+1); err != nil {
				return flowSchemaFail("items[%d]: %s", i, err.Error())
			}
		}
	case "object":
		obj, ok := v.(map[string]any)
		if !ok {
			return flowSchemaFail("要求 object")
		}
		if node.minProps != nil && len(obj) < *node.minProps {
			return flowSchemaFail("对象属性少于 minProperties")
		}
		if node.maxProps != nil && len(obj) > *node.maxProps {
			return flowSchemaFail("对象属性超过 maxProperties")
		}
		allowAdditional := !node.additionalPropsSet || node.additionalProps
		for name, val := range obj {
			if sub, ok := node.properties[name]; ok {
				if err := validateFlowSchemaValue(sub, val, depth+1); err != nil {
					return flowSchemaFail("properties.%s: %s", name, err.Error())
				}
				continue
			}
			if !allowAdditional {
				return flowSchemaFail("对象有不许出现的属性 %q", name)
			}
		}
		for name := range node.required {
			if _, ok := obj[name]; !ok {
				return flowSchemaFail("缺少必填属性 %q", name)
			}
		}
	}
	return nil
}

func checkNumberBounds(node *flowSchemaNode, f float64) error {
	if node.minimum != nil && f < *node.minimum {
		return flowSchemaFail("数值小于 minimum")
	}
	if node.maximum != nil && f > *node.maximum {
		return flowSchemaFail("数值大于 maximum")
	}
	if node.exclusiveMin != nil && f <= *node.exclusiveMin {
		return flowSchemaFail("数值不大于 exclusiveMinimum")
	}
	if node.exclusiveMax != nil && f >= *node.exclusiveMax {
		return flowSchemaFail("数值不小于 exclusiveMaximum")
	}
	return nil
}

func jsonNumberFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case float64:
		return n, true
	}
	return 0, false
}

// flowJSONEqual 比较「值相等」：数字按数值（1 与 1.0 相等），其余按类型与内容。
func flowJSONEqual(a, b any) bool {
	af, aok := jsonNumberFloat(a)
	bf, bok := jsonNumberFloat(b)
	if aok && bok {
		return af == bf
	}
	if aok != bok {
		return false
	}
	switch av := a.(type) {
	case nil:
		return b == nil
	case bool:
		bv, ok := b.(bool)
		return ok && av == bv
	case string:
		bv, ok := b.(string)
		return ok && av == bv
	case []any:
		bv, ok := b.([]any)
		if !ok || len(av) != len(bv) {
			return false
		}
		for i := range av {
			if !flowJSONEqual(av[i], bv[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		bv, ok := b.(map[string]any)
		if !ok || len(av) != len(bv) {
			return false
		}
		for k, v := range av {
			bvv, ok := bv[k]
			if !ok || !flowJSONEqual(v, bvv) {
				return false
			}
		}
		return true
	}
	return false
}

// checkDuplicateJSONKeys 扫描重复键（编译 input 是我们自己的 JSON 文本，规模有界；
// 用轻量栈式扫描而不是逐字符手写解析器——目标只是「重复键不能静默通过」）。
func checkDuplicateJSONKeys(text string) error {
	type frame struct {
		isObj  bool
		seen   map[string]bool
	}
	var stack []*frame
	var cur *frame
	i := 0
	expectKey := false
	for i < len(text) {
		c := text[i]
		switch c {
		case '{':
			cur = &frame{isObj: true, seen: map[string]bool{}}
			stack = append(stack, cur)
			expectKey = true
			i++
		case '[':
			stack = append(stack, &frame{isObj: false})
			i++
		case '"':
			// 读完整字符串（跳过转义）。
			j := i + 1
			for j < len(text) {
				if text[j] == '\\' {
					j += 2
					continue
				}
				if text[j] == '"' {
					break
				}
				j++
			}
			if j >= len(text) {
				return fmt.Errorf("字符串未闭合")
			}
			raw := text[i : j+1]
			// 解转义后才是真实键名。
			var s string
			if err := json.Unmarshal([]byte(raw), &s); err != nil {
				return fmt.Errorf("字符串不合法")
			}
			i = j + 1
			if cur != nil && cur.isObj && expectKey {
				if cur.seen[s] {
					return fmt.Errorf("有重复键 %q", s)
				}
				cur.seen[s] = true
				expectKey = false
			}
		case ':':
			expectKey = false
			i++
		case ',':
			if cur != nil && cur.isObj {
				expectKey = true
			}
			i++
		case '}':
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			if len(stack) > 0 {
				cur = stack[len(stack)-1]
				expectKey = cur.isObj
			} else {
				cur = nil
			}
			i++
		case ']':
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			if len(stack) > 0 {
				cur = stack[len(stack)-1]
				expectKey = false
			} else {
				cur = nil
			}
			i++
		default:
			i++
		}
	}
	return nil
}

// parseStrictJSONText 把子 Agent 的最终文本解析成单个严格 JSON 值（施工包 §10.3）。
// 允许首尾空白；不允许代码围栏、解释文字、第二个 JSON 值、重复键、NaN/Infinity。
// 返回 (值, 失败原因分类, 错误)。分类：invalid_json / output_schema_mismatch 之外的
// 空串 = 成功。
func parseStrictJSONText(text string, depthLimit int) (any, string, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil, "invalid_json", flowSchemaFail("最终文本是空白，不是 JSON 值")
	}
	// 重复键扫描（json.Decoder 不报重复键）。
	if err := checkDuplicateJSONKeys(trimmed); err != nil {
		return nil, "invalid_json", flowSchemaFail("JSON %s", err.Error())
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, "invalid_json", flowSchemaFail("最终文本不是一个合法 JSON 值: %v", err)
	}
	// 只允许一个 JSON 值：后面再有余文（解释文字、第二个值）都拒绝。
	if dec.More() {
		return nil, "invalid_json", flowSchemaFail("最终文本里有 JSON 值之后的多余内容")
	}
	if err := checkJSONDepth(v, 0, depthLimit); err != nil {
		return nil, "invalid_json", err
	}
	return v, "", nil
}

func checkJSONDepth(v any, depth, limit int) error {
	if depth > limit {
		return flowSchemaFail("JSON 嵌套超过 %d 层", limit)
	}
	switch t := v.(type) {
	case map[string]any:
		for _, sub := range t {
			if err := checkJSONDepth(sub, depth+1, limit); err != nil {
				return err
			}
		}
	case []any:
		for _, sub := range t {
			if err := checkJSONDepth(sub, depth+1, limit); err != nil {
				return err
			}
		}
	}
	return nil
}

// normalizeJSONValue 把 useNumber 解析出的值规范化（json.Number → float64），
// 并拒绝非有限数（JSON 解码层 NaN/Infinity 本就进不来，这里兜底）。
func normalizeJSONValue(v any, depth int) (any, error) {
	if depth > flowMaxJSONDepth {
		return nil, flowSchemaFail("JSON 嵌套超过 %d 层", flowMaxJSONDepth)
	}
	switch t := v.(type) {
	case json.Number:
		f, err := t.Float64()
		if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
			return nil, flowSchemaFail("JSON 有非有限数")
		}
		return f, nil
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, sub := range t {
			nv, err := normalizeJSONValue(sub, depth+1)
			if err != nil {
				return nil, err
			}
			out[k] = nv
		}
		return out, nil
	case []any:
		out := make([]any, len(t))
		for i, sub := range t {
			nv, err := normalizeJSONValue(sub, depth+1)
			if err != nil {
				return nil, err
			}
			out[i] = nv
		}
		return out, nil
	}
	return v, nil
}

// validFlowSHA256 判定一个 SHA-256 十六进制串是否是 64 位小写。
func validFlowSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
