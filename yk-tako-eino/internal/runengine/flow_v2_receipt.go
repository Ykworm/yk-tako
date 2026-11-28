package runengine

// Flow 模型用量回执。签名原文固定为十段，不能用 JSON 重排后的字节代替。
// Driver 与子代理可以重复提交同一回执；去重和日账累加由 PG 事务负责。

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	flowV2MaxModelRounds = 50
	flowV2ReceiptDir     = ".control/receipts"
)

var flowV2SafeID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// FlowModelUsageReceipt 的字段顺序就是规范回执的 JSON 顺序；恰好十个字段。
type FlowModelUsageReceipt struct {
	ReceiptID         string `json:"receiptId"`
	TenantID          string `json:"tenantId"`
	CallID            string `json:"callId"`
	RoundNo           int    `json:"roundNo"`
	Model             string `json:"model"`
	InputTokens       int64  `json:"inputTokens"`
	OutputTokens      int64  `json:"outputTokens"`
	UsagePresent      bool   `json:"usagePresent"`
	ProviderRequestID string `json:"providerRequestId"`
	FinishedAt        string `json:"finishedAt"`
}

type flowV2SignedReceipt struct {
	Receipt   FlowModelUsageReceipt `json:"receipt"`
	Signature string                `json:"signature"`
	KeyID     string                `json:"keyId,omitempty"`
}

// FlowReceiptSigner 只接收已经归一好的回执，不接收 prompt 或响应正文。
type FlowReceiptSigner interface {
	Sign(FlowModelUsageReceipt) (string, error)
	KeyID() string
}

// FlowReceiptIngester 对应 flow_private.flow_ingest_model_receipt 的 Driver 入口。
// 实现必须验签、按 receiptId 去重并和日账/进度同事务，不能由 Driver 另记一份内存账。
type FlowReceiptIngester interface {
	IngestModelReceipt(context.Context, string, FlowModelUsageReceipt, string, map[string]any) (string, error)
}

// FlowHMACReceiptSigner 的 Secret 是 64 字符小写 hex；PG 中以 ASCII 字节保存。
type FlowHMACReceiptSigner struct {
	ID        string
	SecretHex string
}

func NewFlowHMACReceiptSigner(keyID string) (*FlowHMACReceiptSigner, error) {
	if !flowV2SafeID.MatchString(keyID) {
		return nil, errors.New("invalid usage key id")
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, fmt.Errorf("generate usage key: %w", err)
	}
	return &FlowHMACReceiptSigner{ID: keyID, SecretHex: hex.EncodeToString(secret)}, nil
}

func (s *FlowHMACReceiptSigner) KeyID() string { return s.ID }

func (s *FlowHMACReceiptSigner) Sign(r FlowModelUsageReceipt) (string, error) {
	key, err := s.secret()
	if err != nil {
		return "", err
	}
	payload, err := FlowReceiptSignaturePayload(r)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(payload)
	return base64.StdEncoding.EncodeToString(mac.Sum(nil)), nil
}

func (s *FlowHMACReceiptSigner) secret() ([]byte, error) {
	if len(s.SecretHex) != 64 || strings.TrimSpace(s.SecretHex) != s.SecretHex {
		return nil, errors.New("usage key must be 64 lowercase hex characters")
	}
	key, err := hex.DecodeString(s.SecretHex)
	if err != nil || hex.EncodeToString(key) != s.SecretHex {
		return nil, errors.New("usage key must be 64 lowercase hex characters")
	}
	return key, nil
}

// FlowReceiptSignaturePayload 是 doc/92 §8.4 的十段换行原文。
func FlowReceiptSignaturePayload(r FlowModelUsageReceipt) ([]byte, error) {
	if err := ValidateFlowModelUsageReceipt(r); err != nil {
		return nil, err
	}
	parts := []string{
		r.ReceiptID, r.TenantID, r.CallID, strconv.Itoa(r.RoundNo), r.Model,
		strconv.FormatInt(r.InputTokens, 10), strconv.FormatInt(r.OutputTokens, 10),
		strconv.FormatBool(r.UsagePresent), r.ProviderRequestID, r.FinishedAt,
	}
	for _, part := range parts {
		if strings.ContainsAny(part, "\r\n") {
			return nil, errors.New("receipt field contains a newline")
		}
	}
	return []byte(strings.Join(parts, "\n")), nil
}

func ValidateFlowModelUsageReceipt(r FlowModelUsageReceipt) error {
	for name, value := range map[string]string{
		"receiptId": r.ReceiptID, "tenantId": r.TenantID, "callId": r.CallID, "model": r.Model,
	} {
		if value == "" || strings.ContainsAny(value, "\r\n") {
			return fmt.Errorf("invalid receipt %s", name)
		}
	}
	for name, value := range map[string]string{"receiptId": r.ReceiptID, "tenantId": r.TenantID, "callId": r.CallID} {
		if !flowV2SafeID.MatchString(value) {
			return fmt.Errorf("invalid receipt %s", name)
		}
	}
	if strings.ContainsAny(r.Model, "\r\n") || strings.ContainsAny(r.ProviderRequestID, "\r\n") {
		return errors.New("receipt text contains a newline")
	}
	if r.RoundNo < 1 || r.RoundNo > flowV2MaxModelRounds {
		return errors.New("receipt round outside 1..50")
	}
	if r.InputTokens < 0 || r.OutputTokens < 0 {
		return errors.New("negative receipt tokens")
	}
	t, err := time.Parse(time.RFC3339Nano, r.FinishedAt)
	if err != nil || t.Format(time.RFC3339Nano) != r.FinishedAt || !strings.HasSuffix(r.FinishedAt, "Z") {
		return errors.New("receipt finishedAt must be canonical RFC3339Nano UTC")
	}
	return nil
}

func VerifyFlowReceiptSignature(secretHex string, r FlowModelUsageReceipt, signature string) error {
	key, err := flowV2DecodeUsageSecret(secretHex)
	if err != nil {
		return err
	}
	sig, err := base64.StdEncoding.Strict().DecodeString(signature)
	if err != nil || len(sig) != sha256.Size {
		return errors.New("invalid receipt signature encoding")
	}
	payload, err := FlowReceiptSignaturePayload(r)
	if err != nil {
		return err
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(payload)
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return errors.New("receipt signature mismatch")
	}
	return nil
}

func flowV2DecodeUsageSecret(secretHex string) ([]byte, error) {
	if len(secretHex) != 64 || strings.TrimSpace(secretHex) != secretHex {
		return nil, errors.New("usage key must be 64 lowercase hex characters")
	}
	key, err := hex.DecodeString(secretHex)
	if err != nil || hex.EncodeToString(key) != secretHex {
		return nil, errors.New("usage key must be 64 lowercase hex characters")
	}
	return key, nil
}

func FlowReceiptPayloadSHA256(r FlowModelUsageReceipt) (string, error) {
	payload, err := FlowReceiptSignaturePayload(r)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:]), nil
}

func NewFlowModelUsageReceipt(tenantID, callID, model string, round int, input, output int64, usagePresent bool, providerRequestID string, now time.Time) (FlowModelUsageReceipt, error) {
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		return FlowModelUsageReceipt{}, err
	}
	r := FlowModelUsageReceipt{
		ReceiptID: "mr_" + base64.RawURLEncoding.EncodeToString(random), TenantID: tenantID,
		CallID: callID, RoundNo: round, Model: model, InputTokens: input, OutputTokens: output,
		UsagePresent: usagePresent, ProviderRequestID: providerRequestID, FinishedAt: now.UTC().Format(time.RFC3339Nano),
	}
	if err := ValidateFlowModelUsageReceipt(r); err != nil {
		return FlowModelUsageReceipt{}, err
	}
	return r, nil
}

// SpoolFlowReceipt 先原子落盘，返回后调用方才可以入账。损坏/同 ID 异字节都显式报错。
// keyID 写入信封，崩溃重放时按签发密钥验签；空 keyID 仅兼容旧 spool。
func SpoolFlowReceipt(executionRoot, callID string, round int, receipt FlowModelUsageReceipt, signature, keyID string) error {
	if err := ValidateFlowModelUsageReceipt(receipt); err != nil {
		return err
	}
	if receipt.CallID != callID || receipt.RoundNo != round {
		return errors.New("spool identity does not match receipt")
	}
	if keyID != "" && !flowV2SafeID.MatchString(keyID) {
		return errors.New("invalid usage key id in spool")
	}
	name := fmt.Sprintf("%s-%02d-%s.json", callID, round, receipt.ReceiptID)
	if filepath.Base(name) != name {
		return errors.New("invalid receipt filename")
	}
	raw, err := json.Marshal(flowV2SignedReceipt{Receipt: receipt, Signature: signature, KeyID: keyID})
	if err != nil {
		return err
	}
	dir := filepath.Join(executionRoot, flowV2ReceiptDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create receipt spool: %w", err)
	}
	path := filepath.Join(dir, name)
	if old, err := os.ReadFile(path); err == nil {
		if string(old) == string(raw) {
			return nil
		}
		return errors.New("receipt id already has different spool bytes")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".receipt-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		if old, readErr := os.ReadFile(path); readErr == nil && string(old) != string(raw) {
			return errors.New("receipt id already has different spool bytes")
		}
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// ReadFlowReceiptSpool 返回按文件名排序的回执；任何损坏都报错，不能静默跳过漏账。
func ReadFlowReceiptSpool(executionRoot string) ([]flowV2SignedReceipt, error) {
	return readFlowReceiptSpool(executionRoot, "")
}

// ReadFlowReceiptSpoolForCall 只读文件名以 callID- 开头的 spool 项。
func ReadFlowReceiptSpoolForCall(executionRoot, callID string) ([]flowV2SignedReceipt, error) {
	if callID == "" || !flowV2SafeID.MatchString(callID) {
		return nil, errors.New("invalid call id for receipt spool")
	}
	return readFlowReceiptSpool(executionRoot, callID)
}

func readFlowReceiptSpool(executionRoot, callID string) ([]flowV2SignedReceipt, error) {
	dir := filepath.Join(executionRoot, flowV2ReceiptDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	prefix := ""
	if callID != "" {
		prefix = callID + "-"
	}
	var out []flowV2SignedReceipt
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		if prefix != "" && !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		var signed flowV2SignedReceipt
		if err := flowV2DecodeStrictObject(raw, &signed); err != nil {
			return nil, fmt.Errorf("corrupt receipt spool %s: %w", entry.Name(), err)
		}
		if err := ValidateFlowModelUsageReceipt(signed.Receipt); err != nil {
			return nil, fmt.Errorf("corrupt receipt spool %s: %w", entry.Name(), err)
		}
		want := fmt.Sprintf("%s-%02d-%s.json", signed.Receipt.CallID, signed.Receipt.RoundNo, signed.Receipt.ReceiptID)
		if entry.Name() != want {
			return nil, fmt.Errorf("receipt spool filename %s does not match payload", entry.Name())
		}
		if callID != "" && signed.Receipt.CallID != callID {
			return nil, fmt.Errorf("receipt spool filename %s call id mismatch", entry.Name())
		}
		out = append(out, signed)
	}
	return out, nil
}

// ReplayFlowReceiptSpool 由启动对账调用；扫整场 spool。PG 返回 duplicate 是正常结果。
func ReplayFlowReceiptSpool(ctx context.Context, executionRoot, keyID, secretHex string, ingest FlowReceiptIngester) error {
	return ReplayFlowReceiptSpoolKeys(ctx, executionRoot, []FlowModelUsageKey{{
		KeyID: keyID, SecretBytea: []byte(secretHex),
	}}, ingest)
}

// ReplayFlowReceiptSpoolForCall 只重放该 call 的 spool 文件（文件名 fc_…-NN-mr_….json）。
// waitCall 收尾用；整场扫留给启动对账（doc/98 第 2 节）。
// 只读本 call 前缀的文件，避免同 spool 里别的 call 坏文件挡住本 call 入账。
func ReplayFlowReceiptSpoolForCall(ctx context.Context, executionRoot, callID, keyID, secretHex string, ingest FlowReceiptIngester) error {
	if callID == "" || !flowV2SafeID.MatchString(callID) {
		return errors.New("invalid call id for receipt replay")
	}
	items, err := ReadFlowReceiptSpoolForCall(executionRoot, callID)
	if err != nil {
		return err
	}
	return replayFlowReceiptItems(ctx, items, []FlowModelUsageKey{{
		KeyID: keyID, SecretBytea: []byte(secretHex),
	}}, ingest)
}

// ReplayFlowReceiptSpoolKeys 按 spool 信封上的 keyId（或逐把试签）匹配密钥后入账。
// 续期只延长同一把 key；若历史上有多把未吊销 key，重放仍须能验旧收据。
func ReplayFlowReceiptSpoolKeys(ctx context.Context, executionRoot string, keys []FlowModelUsageKey, ingest FlowReceiptIngester) error {
	items, err := ReadFlowReceiptSpool(executionRoot)
	if err != nil {
		return err
	}
	return replayFlowReceiptItems(ctx, items, keys, ingest)
}

func replayFlowReceiptItems(ctx context.Context, items []flowV2SignedReceipt, keys []FlowModelUsageKey, ingest FlowReceiptIngester) error {
	if len(items) == 0 {
		return nil
	}
	if len(keys) == 0 {
		return errors.New("receipt spool has items but no usage keys")
	}
	byID := make(map[string]FlowModelUsageKey, len(keys))
	for _, key := range keys {
		byID[key.KeyID] = key
	}
	for _, item := range items {
		key, err := flowReceiptKeyForSpoolItem(item, keys, byID)
		if err != nil {
			return fmt.Errorf("receipt %s: %w", item.Receipt.ReceiptID, err)
		}
		secret := string(key.SecretBytea)
		if err := VerifyFlowReceiptSignature(secret, item.Receipt, item.Signature); err != nil {
			return fmt.Errorf("receipt %s: %w", item.Receipt.ReceiptID, err)
		}
		if _, err := ingest.IngestModelReceipt(ctx, key.KeyID, item.Receipt, item.Signature, map[string]any{"source": "spool_replay"}); err != nil {
			return fmt.Errorf("ingest receipt %s: %w", item.Receipt.ReceiptID, err)
		}
	}
	return nil
}

func flowReceiptKeyForSpoolItem(item flowV2SignedReceipt, keys []FlowModelUsageKey, byID map[string]FlowModelUsageKey) (FlowModelUsageKey, error) {
	if item.KeyID != "" {
		key, ok := byID[item.KeyID]
		if !ok {
			return FlowModelUsageKey{}, fmt.Errorf("spool keyId %s is unknown", item.KeyID)
		}
		return key, nil
	}
	for _, key := range keys {
		if VerifyFlowReceiptSignature(string(key.SecretBytea), item.Receipt, item.Signature) == nil {
			return key, nil
		}
	}
	return FlowModelUsageKey{}, errors.New("no usage key verifies spool receipt")
}

// flowV2DecodeStrictObject 同时拒绝重复键、尾随值和未知字段。
func flowV2DecodeStrictObject(raw []byte, dst any) error {
	if _, err := flowV2DecodeJSONValue(raw, 0); err != nil {
		return err
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("trailing JSON value")
	}
	return nil
}

func flowV2DecodeJSONValue(raw []byte, depth int) (any, error) {
	if depth > 32 {
		return nil, errors.New("JSON nesting exceeds 32")
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	value, err := flowV2DecodeJSONToken(dec, depth)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("trailing JSON content")
	}
	return value, nil
}

func flowV2DecodeJSONToken(dec *json.Decoder, depth int) (any, error) {
	token, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return token, nil
	}
	switch delim {
	case '{':
		obj := make(map[string]any)
		for dec.More() {
			keyToken, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key, ok := keyToken.(string)
			if !ok {
				return nil, errors.New("object key is not a string")
			}
			if _, exists := obj[key]; exists {
				return nil, fmt.Errorf("duplicate JSON key %q", key)
			}
			value, err := flowV2DecodeJSONToken(dec, depth+1)
			if err != nil {
				return nil, err
			}
			obj[key] = value
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim('}') {
			return nil, errors.New("unterminated JSON object")
		}
		return obj, nil
	case '[':
		var list []any
		for dec.More() {
			value, err := flowV2DecodeJSONToken(dec, depth+1)
			if err != nil {
				return nil, err
			}
			list = append(list, value)
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim(']') {
			return nil, errors.New("unterminated JSON array")
		}
		return list, nil
	default:
		return nil, errors.New("unexpected JSON delimiter")
	}
}

// flowV2WriteJSONLine 是控制通道的单行编码，调用方负责 1 MiB 上限。
func flowV2WriteJSONLine(w io.Writer, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	_, err = w.Write(raw)
	return err
}

func flowV2ReadJSONLine(r *bufio.Reader) (json.RawMessage, error) {
	line, err := r.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	if len(line) > 1024*1024 {
		return nil, errors.New("control frame exceeds 1 MiB")
	}
	return json.RawMessage(bytesTrimLineEnding(line)), nil
}

func bytesTrimLineEnding(raw []byte) []byte {
	if len(raw) > 0 && raw[len(raw)-1] == '\n' {
		raw = raw[:len(raw)-1]
	}
	if len(raw) > 0 && raw[len(raw)-1] == '\r' {
		raw = raw[:len(raw)-1]
	}
	return raw
}
