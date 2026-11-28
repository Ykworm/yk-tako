// Package flowhost implements the private, JSON-lines Starlark host protocol used
// by the Flow Driver. It deliberately has no dependency on runengine, sessions,
// runs, storage, or model clients.
package flowhost

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

const (
	ProtocolVersion = 1
	MaxLineBytes    = 1 << 20
	MaxJSONDepth    = 32
	MaxResultBytes  = 256 << 10
)

const (
	OpExecute    = "execute"
	OpReady      = "ready"
	OpPhase      = "phase"
	OpLog        = "log"
	OpCall       = "call"
	OpSettled    = "settled"
	OpCancelAck  = "cancel_ack"
	OpAccepted   = "accepted"
	OpCallResult = "call_result"
	OpCancel     = "cancel"
)

// FlowError is the wire error shared by call_result and settled. Code is a
// stable machine value; Message is safe for the Driver to persist and display.
type FlowError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ExecuteFrame is always the first Driver-to-Host frame. ResultPath and
// ProjectRoot are optional conveniences for the Driver; their safe defaults are
// runtime/flows/<flowId>/<executionId>/final.json and the Host working directory.
type ExecuteFrame struct {
	V                  int            `json:"v"`
	Op                 string         `json:"op"`
	FlowID             string         `json:"flowId"`
	ExecutionID        string         `json:"executionId"`
	AttemptID          string         `json:"attemptId"`
	Script             string         `json:"script"`
	Args               map[string]any `json:"args"`
	MaxConcurrentCalls int            `json:"maxConcurrentCalls"`
	AllowAgents        []string       `json:"allowAgents"`
	ResultPath         string         `json:"resultPath,omitempty"`
	ProjectRoot        string         `json:"projectRoot,omitempty"`
}

type ReadyFrame struct {
	V            int    `json:"v"`
	Op           string `json:"op"`
	PID          int    `json:"pid"`
	ScriptSHA256 string `json:"scriptSha256"`
}

type PhaseFrame struct {
	V         int    `json:"v"`
	Op        string `json:"op"`
	RequestID string `json:"requestId"`
	Name      string `json:"name"`
}

type LogFrame struct {
	V         int    `json:"v"`
	Op        string `json:"op"`
	RequestID string `json:"requestId"`
	Text      string `json:"text"`
}

// CallItem is one member of an atomic map_agent group. Seq is its stable,
// execution-wide one-based sequence. A direct agent call uses the singular
// fields on CallFrame and has no Items.
type CallItem struct {
	Seq    int             `json:"seq"`
	Prompt string          `json:"prompt"`
	Key    string          `json:"key"`
	Label  string          `json:"label"`
	Schema json.RawMessage `json:"schema"`
}

// CallFrame requests one direct call or one atomic map_agent group. The Driver
// must create all Items in one transaction before starting any member.
type CallFrame struct {
	V           int             `json:"v"`
	Op          string          `json:"op"`
	RequestID   string          `json:"requestId"`
	Seq         int             `json:"seq"`
	Agent       string          `json:"agent"`
	Prompt      string          `json:"prompt"`
	Key         string          `json:"key"`
	Label       string          `json:"label"`
	Schema      json.RawMessage `json:"schema"`
	Concurrency int             `json:"concurrency"`
	Items       []CallItem      `json:"items,omitempty"`
}

type SettledFrame struct {
	V          int        `json:"v"`
	Op         string     `json:"op"`
	RequestID  string     `json:"requestId"`
	Status     string     `json:"status"`
	ResultPath string     `json:"resultPath,omitempty"`
	Error      *FlowError `json:"error"`
}

type CancelAckFrame struct {
	V         int    `json:"v"`
	Op        string `json:"op"`
	RequestID string `json:"requestId"`
}

// Driver-to-Host frames.
type AcceptedFrame struct {
	V         int    `json:"v"`
	Op        string `json:"op"`
	RequestID string `json:"requestId"`
	CallID    string `json:"callId"`
	Seq       int    `json:"seq"`
}

type CallResultFrame struct {
	V          int             `json:"v"`
	Op         string          `json:"op"`
	RequestID  string          `json:"requestId"`
	CallID     string          `json:"callId"`
	Seq        int             `json:"seq"`
	Status     string          `json:"status"`
	ResultPath string          `json:"resultPath"`
	Value      json.RawMessage `json:"value"`
	Error      *FlowError      `json:"error"`
}

type CancelFrame struct {
	V      int    `json:"v"`
	Op     string `json:"op"`
	Reason string `json:"reason"`
}

// InboundFrame is the closed set of frames accepted from the Driver.
type InboundFrame interface {
	inboundFrame()
}

func (*ExecuteFrame) inboundFrame()    {}
func (*AcceptedFrame) inboundFrame()   {}
func (*CallResultFrame) inboundFrame() {}
func (*CancelFrame) inboundFrame()     {}

// DecodeInboundFrame strictly decodes one JSON object. Duplicate keys, unknown
// fields, invalid UTF-8, trailing values, and excessive nesting are errors.
func DecodeInboundFrame(line []byte) (InboundFrame, error) {
	if len(line) > MaxLineBytes {
		return nil, fmt.Errorf("flow host frame exceeds %d bytes", MaxLineBytes)
	}
	if !utf8.Valid(line) {
		return nil, errors.New("flow host frame is not UTF-8")
	}
	var head struct {
		V  int    `json:"v"`
		Op string `json:"op"`
	}
	if err := checkJSON(line, MaxJSONDepth, true); err != nil {
		return nil, fmt.Errorf("invalid flow host frame: %w", err)
	}
	headDec := json.NewDecoder(bytes.NewReader(line))
	if err := headDec.Decode(&head); err != nil {
		return nil, fmt.Errorf("invalid flow host frame: %w", err)
	}
	if head.V != ProtocolVersion {
		return nil, fmt.Errorf("unsupported flow host protocol version %d", head.V)
	}
	var dst InboundFrame
	switch head.Op {
	case OpExecute:
		dst = &ExecuteFrame{}
	case OpAccepted:
		dst = &AcceptedFrame{}
	case OpCallResult:
		dst = &CallResultFrame{}
	case OpCancel:
		dst = &CancelFrame{}
	default:
		return nil, fmt.Errorf("unknown flow host op %q", head.Op)
	}
	if err := decodeStrict(line, dst); err != nil {
		return nil, fmt.Errorf("invalid %s frame: %w", head.Op, err)
	}
	if err := validateInbound(dst); err != nil {
		return nil, err
	}
	return dst, nil
}

func validateInbound(frame InboundFrame) error {
	switch f := frame.(type) {
	case *ExecuteFrame:
		if f.FlowID == "" || f.ExecutionID == "" || f.AttemptID == "" {
			return errors.New("execute frame requires flowId, executionId, and attemptId")
		}
		if !safeID(f.FlowID) || !safeID(f.ExecutionID) || !safeID(f.AttemptID) {
			return errors.New("execute frame contains an unsafe identity")
		}
		if f.Script == "" {
			return errors.New("execute frame requires script")
		}
		if f.MaxConcurrentCalls == 0 {
			f.MaxConcurrentCalls = 8
		}
		if f.MaxConcurrentCalls < 1 || f.MaxConcurrentCalls > 8 {
			return errors.New("maxConcurrentCalls must be between 1 and 8")
		}
		if f.Args == nil {
			f.Args = map[string]any{}
		}
		if len(f.AllowAgents) > 64 {
			return errors.New("allowAgents exceeds 64 entries")
		}
		seen := make(map[string]bool, len(f.AllowAgents))
		for _, name := range f.AllowAgents {
			if name == "" || seen[name] {
				return errors.New("allowAgents contains an empty or duplicate name")
			}
			seen[name] = true
		}
		if f.ResultPath == "" {
			f.ResultPath = DefaultResultPath(f.FlowID, f.ExecutionID)
		}
		if f.ResultPath != DefaultResultPath(f.FlowID, f.ExecutionID) {
			return errors.New("resultPath is not this execution's final.json")
		}
		if f.ProjectRoot != "" {
			if !isAbsClean(f.ProjectRoot) {
				return errors.New("projectRoot must be an absolute clean path")
			}
		}
	case *AcceptedFrame:
		if f.RequestID == "" || f.CallID == "" || f.Seq < 1 {
			return errors.New("accepted frame requires requestId, callId, and positive seq")
		}
	case *CallResultFrame:
		if f.RequestID == "" || f.CallID == "" || f.Seq < 1 {
			return errors.New("call_result requires requestId, callId, and positive seq")
		}
		if len(f.Value) == 0 || !bytes.Equal(bytes.TrimSpace(f.Value), []byte("null")) {
			return errors.New("call_result.value must be null; use resultPath")
		}
		switch f.Status {
		case "succeeded":
			if f.ResultPath == "" || f.Error != nil {
				return errors.New("successful call_result requires resultPath and null error")
			}
		case "failed", "interrupted", "cancelled":
			if f.ResultPath != "" {
				return errors.New("unsuccessful call_result must not contain resultPath")
			}
			if f.Error == nil || f.Error.Code == "" || f.Error.Message == "" {
				return errors.New("unsuccessful call_result requires code and message")
			}
		default:
			return errors.New("invalid call_result status")
		}
	case *CancelFrame:
		if f.Reason == "" {
			return errors.New("cancel frame requires reason")
		}
	}
	return nil
}

// WriteFrame emits exactly one compact JSON line and never writes diagnostics to
// the control stream.
func WriteFrame(w io.Writer, frame any) error {
	data, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if len(data) > MaxLineBytes+1 {
		return fmt.Errorf("outgoing flow host frame exceeds %d bytes", MaxLineBytes)
	}
	_, err = w.Write(data)
	return err
}

// FrameScanner returns a Scanner configured for the protocol's explicit 1 MiB
// line limit. Callers must still reject a token whose length exceeds the limit.
func FrameScanner(r io.Reader) *bufio.Scanner {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 64<<10), MaxLineBytes+2)
	return s
}

func decodeStrict(data []byte, dst any) error {
	if err := checkJSON(data, MaxJSONDepth, true); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := requireEOF(dec); err != nil {
		return err
	}
	return nil
}

// checkJSON validates one JSON value without normalizing its bytes. Object
// keys are checked for duplicates at every depth.
func checkJSON(data []byte, maxDepth int, useNumber bool) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if useNumber {
		dec.UseNumber()
	}
	if err := walkJSONValue(dec, 0, maxDepth); err != nil {
		return err
	}
	return requireEOF(dec)
}

func walkJSONValue(dec *json.Decoder, depth, maxDepth int) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	if depth >= maxDepth {
		return fmt.Errorf("JSON nesting exceeds %d levels", maxDepth)
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for dec.More() {
			keyToken, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return errors.New("JSON object key is not a string")
			}
			if seen[key] {
				return fmt.Errorf("duplicate JSON key %q", key)
			}
			seen[key] = true
			if err := walkJSONValue(dec, depth+1, maxDepth); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim('}') {
			return errors.New("unterminated JSON object")
		}
	case '[':
		for dec.More() {
			if err := walkJSONValue(dec, depth+1, maxDepth); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim(']') {
			return errors.New("unterminated JSON array")
		}
	default:
		return fmt.Errorf("unexpected JSON delimiter %q", delim)
	}
	return nil
}

func requireEOF(dec *json.Decoder) error {
	var extra any
	err := dec.Decode(&extra)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err == nil {
		return errors.New("multiple JSON values are not allowed")
	}
	return fmt.Errorf("trailing JSON content: %w", err)
}

func safeID(s string) bool {
	if s == "" || strings.ContainsAny(s, `/\\`) || s == "." || s == ".." {
		return false
	}
	for _, r := range s {
		if r <= 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}
