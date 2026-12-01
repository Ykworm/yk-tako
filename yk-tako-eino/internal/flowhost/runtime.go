package flowhost

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

const (
	MaxPromptBytes = 32 << 10
	MaxFlowCalls   = 64
	MaxScriptSteps = 5_000_000
)

// HostError is a script/admission failure that can be represented on settled.
type HostError struct {
	Code    string
	Message string
}

func (e *HostError) Error() string { return e.Message }

func hostError(code, format string, args ...any) error {
	return &HostError{Code: code, Message: fmt.Sprintf(format, args...)}
}

type inputEvent struct {
	frame InboundFrame
	err   error
}

type inputReadError struct{ err error }

func (e *inputReadError) Error() string { return e.err.Error() }
func (e *inputReadError) Unwrap() error { return e.err }

type pendingCall struct {
	requestID string
	expected  map[int]bool
	callIDs   map[int]string
	values    map[int]starlark.Value
}

type hostRuntime struct {
	execute     ExecuteFrame
	program     *starlark.Program
	projectRoot string
	resultPath  string
	out         io.Writer
	thread      *starlark.Thread
	predeclared starlark.StringDict
	inputs      chan inputEvent
	done        chan struct{}
	doneOnce    sync.Once
	writeMu     sync.Mutex

	nextRequest  uint64
	currentID    string
	totalCalls   int
	pending      map[string]*pendingCall
	seenResults  map[string]bool
	inputFailure error

	cancelled    atomic.Bool
	cancelReason string
	ackOnce      sync.Once
}

// RunHost consumes and produces only the supplied JSON-lines streams. It does
// not start child processes or create any session/run state.
func RunHost(stdin io.Reader, stdout, stderr io.Writer) error {
	scanner := FrameScanner(stdin)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return fmt.Errorf("read execute frame: %w", err)
		}
		return errors.New("flow host stdin closed before execute")
	}
	frame, err := DecodeInboundFrame(scanner.Bytes())
	if err != nil {
		return err
	}
	execute, ok := frame.(*ExecuteFrame)
	if !ok {
		return errors.New("first flow host frame must be execute")
	}
	program, err := CompileFlowScript(execute.Script)
	if err != nil {
		return err
	}
	if err := StaticAgentChecks(execute.Script); err != nil {
		return err
	}
	projectRoot := execute.ProjectRoot
	if projectRoot == "" {
		projectRoot, err = os.Getwd()
		if err != nil {
			return fmt.Errorf("get flow project root: %w", err)
		}
	}
	executionRoot := "runtime/flows/" + execute.FlowID + "/" + execute.ExecutionID
	stagingPath, err := ResolveFlowResultPath(projectRoot, executionRoot+"/host/tmp/final.json", executionRoot)
	if err != nil {
		return fmt.Errorf("invalid final result staging path: %w", err)
	}
	if err := os.Remove(stagingPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("clear stale final result staging: %w", err)
	}
	rt := &hostRuntime{
		execute:     *execute,
		program:     program,
		projectRoot: projectRoot,
		resultPath:  stagingPath,
		out:         stdout,
		inputs:      make(chan inputEvent, 16),
		done:        make(chan struct{}),
		currentID:   "hr_0000000000000000",
		pending:     make(map[string]*pendingCall),
		seenResults: make(map[string]bool),
	}
	rt.thread = &starlark.Thread{
		Name: "flow-host",
		Print: func(_ *starlark.Thread, message string) {
			_ = rt.emitLog(message)
		},
		Load: func(_ *starlark.Thread, module string) (starlark.StringDict, error) {
			return nil, fmt.Errorf("load %q is not allowed", module)
		},
	}
	rt.thread.SetMaxExecutionSteps(MaxScriptSteps)
	rt.predeclared = rt.globals()
	if err := rt.write(ReadyFrame{V: ProtocolVersion, Op: OpReady, PID: os.Getpid(), ScriptSHA256: FlowScriptSHA256(execute.Script)}); err != nil {
		return err
	}
	go rt.readInputs(scanner)

	globals, evalErr := rt.program.Init(rt.thread, rt.predeclared)
	if evalErr != nil {
		rt.ackCancellation()
		return rt.settleFailed(rt.errorFor(evalErr))
	}
	result, ok := globals["result"]
	if !ok {
		rt.ackCancellation()
		return rt.settleFailed(hostError("result_missing", "flow script did not produce result"))
	}
	if rt.cancelled.Load() {
		rt.ackCancellation()
		return rt.settleFailed(hostError("cancelled", "flow execution cancelled: %s", rt.cancelReason))
	}
	data, err := finalBytes(result)
	if err != nil {
		rt.ackCancellation()
		return rt.settleFailed(rt.errorFor(err))
	}
	if err := ValidateFinalResult(data); err != nil {
		rt.ackCancellation()
		return rt.settleFailed(hostError("result_invalid", "%v", err))
	}
	// staging 目录由 Host 自己选定（execute 帧的 host/tmp/），也由 Host 自己建——
	// AtomicWriteFile 不建父目录，目录缺席时结果写不进去（2026-11-30 内部模式测试实红）。
	if err := os.MkdirAll(filepath.Dir(rt.resultPath), 0o700); err != nil {
		rt.ackCancellation()
		return rt.settleFailed(hostError("result_write_failed", "prepare result dir: %v", err))
	}
	if err := AtomicWriteFile(rt.resultPath, data, 0o600); err != nil {
		rt.ackCancellation()
		return rt.settleFailed(hostError("result_write_failed", "write final result: %v", err))
	}
	rt.stopReader()
	return rt.write(SettledFrame{
		V: ProtocolVersion, Op: OpSettled, RequestID: rt.currentID,
		Status: "succeeded", ResultPath: execute.ResultPath, Error: nil,
	})
}

func (rt *hostRuntime) readInputs(scanner *bufio.Scanner) {
	defer close(rt.inputs)
	for scanner.Scan() {
		frame, err := DecodeInboundFrame(scanner.Bytes())
		if err != nil {
			rt.sendInput(inputEvent{err: &inputReadError{err: err}})
			return
		}
		if cancel, ok := frame.(*CancelFrame); ok && rt.cancelled.CompareAndSwap(false, true) {
			rt.cancelReason = cancel.Reason
			rt.thread.Cancel("flow execution cancelled: " + cancel.Reason)
		}
		select {
		case rt.inputs <- inputEvent{frame: frame}:
		case <-rt.done:
			return
		}
	}
	if err := scanner.Err(); err != nil {
		rt.sendInput(inputEvent{err: &inputReadError{err: fmt.Errorf("read flow host frame: %w", err)}})
	}
}

func (rt *hostRuntime) sendInput(event inputEvent) {
	select {
	case rt.inputs <- event:
	case <-rt.done:
	}
}

func (rt *hostRuntime) stopReader() {
	rt.doneOnce.Do(func() { close(rt.done) })
}

func (rt *hostRuntime) write(frame any) error {
	rt.writeMu.Lock()
	defer rt.writeMu.Unlock()
	return WriteFrame(rt.out, frame)
}

func (rt *hostRuntime) globals() starlark.StringDict {
	args, err := jsonToStarlark(rt.execute.Args, 0)
	if err != nil {
		// Execute args have already passed strict JSON decoding. This is only a
		// defensive conversion bound, not a second trust path.
		args = starlark.NewDict(0)
	}
	jsonModule := starlarkstruct.FromStringDict(starlark.String("json"), starlark.StringDict{
		"encode": starlark.NewBuiltin("json.encode", jsonEncodeBuiltin),
		"decode": starlark.NewBuiltin("json.decode", jsonDecodeBuiltin),
	})
	return starlark.StringDict{
		"args":      args,
		"json":      jsonModule,
		"agent":     starlark.NewBuiltin("agent", rt.agentBuiltin),
		"map_agent": starlark.NewBuiltin("map_agent", rt.mapAgentBuiltin),
		"phase":     starlark.NewBuiltin("phase", rt.phaseBuiltin),
		"log":       starlark.NewBuiltin("log", rt.logBuiltin),
		"print":     starlark.NewBuiltin("print", rt.printBuiltin),
		"len":       starlark.Universe["len"],
		"range":     starlark.Universe["range"],
		// str 是 Starlark 标准转字符串；规划模型常写成 Python 习惯，排除它会反复
		// 在开跑前检查被拒（undefined: str）。只做转字符串，不扩文件／网络能力。
		"str": starlark.Universe["str"],
	}
}

func (rt *hostRuntime) nextRequestID() string {
	rt.nextRequest++
	rt.currentID = fmt.Sprintf("hr_%016x", rt.nextRequest)
	return rt.currentID
}

func (rt *hostRuntime) phaseBuiltin(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var name string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "name", &name); err != nil {
		return nil, err
	}
	if strings.TrimSpace(name) == "" || len(name) > 256 {
		return nil, hostError("invalid_phase", "phase name must be non-empty and at most 256 bytes")
	}
	if err := rt.write(PhaseFrame{V: ProtocolVersion, Op: OpPhase, RequestID: rt.currentID, Name: name}); err != nil {
		return nil, err
	}
	return starlark.None, nil
}

func (rt *hostRuntime) logBuiltin(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var text string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "text", &text); err != nil {
		return nil, err
	}
	if err := rt.emitLog(text); err != nil {
		return nil, err
	}
	return starlark.None, nil
}

func (rt *hostRuntime) printBuiltin(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if len(kwargs) != 0 {
		return nil, fmt.Errorf("print: unexpected keyword arguments")
	}
	parts := make([]string, len(args))
	for i, arg := range args {
		parts[i] = arg.String()
	}
	if err := rt.emitLog(strings.Join(parts, " ")); err != nil {
		return nil, err
	}
	return starlark.None, nil
}

func (rt *hostRuntime) emitLog(text string) error {
	text = truncateUTF8(text, 4<<10)
	return rt.write(LogFrame{V: ProtocolVersion, Op: OpLog, RequestID: rt.currentID, Text: text})
}

func (rt *hostRuntime) agentBuiltin(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var agent string
	var prompt, key, label, schema, outputSchema starlark.Value
	if err := starlark.UnpackArgs(b.Name(), args, kwargs,
		"prompt", &prompt, "agent", &agent,
		"key?", &key, "label?", &label, "schema?", &schema, "outputSchema?", &outputSchema); err != nil {
		return nil, err
	}
	if schema != nil && outputSchema != nil {
		return nil, hostError("invalid_call", "use only one of schema and outputSchema")
	}
	if schema == nil {
		schema = outputSchema
	}
	seq := rt.totalCalls + 1
	item, err := rt.makeCallItem(seq, agent, prompt, key, label, schema)
	if err != nil {
		return nil, err
	}
	frame := CallFrame{
		V: ProtocolVersion, Op: OpCall, RequestID: rt.nextRequestID(), Seq: seq,
		Agent: agent, Prompt: item.Prompt, Key: item.Key, Label: item.Label,
		Schema: item.Schema, Concurrency: 1,
	}
	outcomes, err := rt.performCall(frame)
	if err != nil {
		return nil, err
	}
	return outcomes[seq].value, nil
}

func (rt *hostRuntime) mapAgentBuiltin(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var agent string
	var prompts, concurrency, schema, outputSchema, keys, labels starlark.Value
	if err := starlark.UnpackArgs(b.Name(), args, kwargs,
		"prompts", &prompts, "agent", &agent,
		"concurrency?", &concurrency, "schema?", &schema, "outputSchema?", &outputSchema,
		"keys?", &keys, "labels?", &labels); err != nil {
		msg := err.Error()
		if strings.Contains(msg, `unexpected keyword argument "label"`) ||
			strings.Contains(msg, `unexpected keyword argument "key"`) {
			return nil, hostError("invalid_call",
				`map_agent has no singular label=/key=; use labels=/keys= (same length as prompts), or per-item dicts {"prompt","key","label","schema"}`)
		}
		return nil, err
	}
	if schema != nil && outputSchema != nil {
		return nil, hostError("invalid_call", "use only one of schema and outputSchema")
	}
	if schema == nil {
		schema = outputSchema
	}
	parallel := 1
	if concurrency != nil {
		v, err := starlark.AsInt32(concurrency)
		if err != nil || v < 1 || v > 8 {
			return nil, hostError("invalid_concurrency", "map_agent concurrency must be between 1 and 8")
		}
		parallel = v
	}
	if parallel > rt.execute.MaxConcurrentCalls {
		return nil, hostError("invalid_concurrency", "map_agent concurrency exceeds maxConcurrentCalls")
	}
	promptList, err := sequenceValues(prompts, "prompts")
	if err != nil {
		return nil, err
	}
	if len(promptList) == 0 || len(promptList) > MaxFlowCalls-rt.totalCalls {
		return nil, hostError("call_limit", "map_agent size exceeds the remaining 64-call limit")
	}
	var keyList, labelList []starlark.Value
	if keys != nil {
		keyList, err = sequenceValues(keys, "keys")
		if err != nil {
			return nil, err
		}
		if len(keyList) != len(promptList) {
			return nil, hostError("invalid_map", "keys length must match prompts")
		}
	}
	if labels != nil {
		labelList, err = sequenceValues(labels, "labels")
		if err != nil {
			return nil, err
		}
		if len(labelList) != len(promptList) {
			return nil, hostError("invalid_map", "labels length must match prompts")
		}
	}
	startSeq := rt.totalCalls + 1
	items := make([]CallItem, len(promptList))
	for i, prompt := range promptList {
		var key, label, itemSchema starlark.Value
		if dict, ok := prompt.(starlark.IterableMapping); ok {
			var promptValue starlark.Value
			for _, entry := range dict.Items() {
				name, ok := starlark.AsString(entry[0])
				if !ok {
					return nil, hostError("invalid_map", "prompt item keys must be strings")
				}
				switch name {
				case "prompt":
					promptValue = entry[1]
				case "key":
					key = entry[1]
				case "label":
					label = entry[1]
				case "schema":
					itemSchema = entry[1]
				default:
					return nil, hostError("invalid_map", "unknown prompt item field %q", name)
				}
			}
			if promptValue == nil {
				return nil, hostError("invalid_map", "prompt item requires prompt")
			}
			prompt = promptValue
		}
		if key == nil && len(keyList) != 0 {
			key = keyList[i]
		}
		if label == nil && len(labelList) != 0 {
			label = labelList[i]
		}
		if itemSchema == nil {
			itemSchema = schema
		}
		items[i], err = rt.makeCallItem(startSeq+i, agent, prompt, key, label, itemSchema)
		if err != nil {
			return nil, err
		}
	}
	frame := CallFrame{
		V: ProtocolVersion, Op: OpCall, RequestID: rt.nextRequestID(), Seq: startSeq,
		Agent: agent, Schema: []byte("{}"), Concurrency: parallel, Items: items,
	}
	outcomes, err := rt.performCall(frame)
	if err != nil {
		return nil, err
	}
	ordered := make([]starlark.Value, len(items))
	for i, item := range items {
		out := outcomes[startSeq+i]
		dict := starlark.NewDict(6)
		_ = dict.SetKey(starlark.String("callId"), starlark.String(out.callID))
		_ = dict.SetKey(starlark.String("callSeq"), starlark.MakeInt(item.Seq))
		_ = dict.SetKey(starlark.String("agent"), starlark.String(agent))
		_ = dict.SetKey(starlark.String("key"), starlark.String(item.Key))
		_ = dict.SetKey(starlark.String("label"), starlark.String(item.Label))
		_ = dict.SetKey(starlark.String("value"), out.value)
		ordered[i] = dict
	}
	return starlark.NewList(ordered), nil
}

func (rt *hostRuntime) makeCallItem(seq int, agent string, prompt, keyValue, labelValue, schemaValue starlark.Value) (CallItem, error) {
	if err := rt.checkAgent(agent); err != nil {
		return CallItem{}, err
	}
	promptText, ok := starlark.AsString(prompt)
	if !ok || promptText == "" || len(promptText) > MaxPromptBytes {
		return CallItem{}, hostError("invalid_prompt", "agent prompt must be a non-empty string of at most 32 KiB")
	}
	key, err := optionalString(keyValue, 128, "key")
	if err != nil {
		return CallItem{}, err
	}
	label, err := optionalString(labelValue, 256, "label")
	if err != nil {
		return CallItem{}, err
	}
	schema := []byte("{}")
	if schemaValue != nil && schemaValue != starlark.None {
		encoded, err := starlarkToJSON(schemaValue, 0)
		if err != nil {
			return CallItem{}, hostError("output_schema_invalid", "%v", err)
		}
		if err := ValidateFlowOutputSchema(encoded); err != nil {
			return CallItem{}, hostError("output_schema_invalid", "%v", err)
		}
		schema = encoded
	}
	return CallItem{Seq: seq, Prompt: promptText, Key: key, Label: label, Schema: schema}, nil
}

func (rt *hostRuntime) checkAgent(agent string) error {
	if rt.cancelled.Load() {
		return hostError("cancelled", "flow execution cancelled: %s", rt.cancelReason)
	}
	if agent == "" {
		return hostError("agent_unavailable", "agent name is empty")
	}
	for _, allowed := range rt.execute.AllowAgents {
		if agent == allowed {
			return nil
		}
	}
	return hostError("agent_unavailable", "agent %q is not allowed for this Flow", agent)
}

func optionalString(value starlark.Value, max int, name string) (string, error) {
	if value == nil || value == starlark.None {
		return "", nil
	}
	text, ok := starlark.AsString(value)
	if !ok || len(text) > max {
		return "", hostError("invalid_call", "%s must be a string of at most %d bytes", name, max)
	}
	return text, nil
}

func sequenceValues(value starlark.Value, name string) ([]starlark.Value, error) {
	switch value.(type) {
	case *starlark.List, starlark.Tuple:
	default:
		return nil, hostError("invalid_map", "%s must be a list or tuple", name)
	}
	iterable := value.(starlark.Iterable)
	values := []starlark.Value{}
	iterator := iterable.Iterate()
	defer iterator.Done()
	var item starlark.Value
	for iterator.Next(&item) {
		values = append(values, item)
	}
	return values, nil
}

func protocolError(format string, args ...any) error {
	return &inputReadError{err: fmt.Errorf(format, args...)}
}

type callOutcome struct {
	callID string
	value  starlark.Value
}

func (rt *hostRuntime) performCall(frame CallFrame) (outcomes map[int]callOutcome, err error) {
	defer func() {
		var protocolErr *inputReadError
		if errors.As(err, &protocolErr) && rt.inputFailure == nil {
			rt.inputFailure = err
		}
	}()
	if rt.cancelled.Load() {
		return nil, hostError("cancelled", "flow execution cancelled: %s", rt.cancelReason)
	}
	count := 1
	if len(frame.Items) != 0 {
		count = len(frame.Items)
	}
	if rt.totalCalls+count > MaxFlowCalls {
		return nil, hostError("call_limit", "Flow exceeds the 64-call limit")
	}
	rt.totalCalls += count
	pending := &pendingCall{
		requestID: frame.RequestID,
		expected:  make(map[int]bool, count),
		callIDs:   make(map[int]string, count),
		values:    make(map[int]starlark.Value, count),
	}
	for seq := frame.Seq; seq < frame.Seq+count; seq++ {
		pending.expected[seq] = true
	}
	rt.pending[frame.RequestID] = pending
	defer delete(rt.pending, frame.RequestID)
	if err := rt.write(frame); err != nil {
		return nil, err
	}
	for len(pending.values) < count {
		select {
		case event, ok := <-rt.inputs:
			if !ok {
				return nil, &inputReadError{err: errors.New("flow host input closed before call_result")}
			}
			if event.err != nil {
				return nil, event.err
			}
			switch incoming := event.frame.(type) {
			case *AcceptedFrame:
				if incoming.RequestID != frame.RequestID || !pending.expected[incoming.Seq] {
					return nil, protocolError("accepted frame does not match pending call %s", frame.RequestID)
				}
				if old, ok := pending.callIDs[incoming.Seq]; ok && old != incoming.CallID {
					return nil, protocolError("accepted frame changed callId for seq %d", incoming.Seq)
				}
				pending.callIDs[incoming.Seq] = incoming.CallID
			case *CallResultFrame:
				if incoming.RequestID != frame.RequestID || !pending.expected[incoming.Seq] {
					return nil, protocolError("call_result does not match pending call %s", frame.RequestID)
				}
				key := fmt.Sprintf("%s/%d", incoming.RequestID, incoming.Seq)
				if rt.seenResults[key] {
					return nil, protocolError("duplicate call_result for %s", key)
				}
				if old, ok := pending.callIDs[incoming.Seq]; ok && old != incoming.CallID {
					return nil, protocolError("call_result changed callId for seq %d", incoming.Seq)
				}
				pending.callIDs[incoming.Seq] = incoming.CallID
				rt.seenResults[key] = true
				if incoming.Status != "succeeded" {
					code := "call_failed"
					message := "agent call failed"
					if incoming.Error != nil {
						code, message = incoming.Error.Code, incoming.Error.Message
					}
					return nil, hostError(code, "%s", message)
				}
				if !safeID(incoming.CallID) {
					return nil, protocolError("call_result contains unsafe callId")
				}
				expected := "runtime/flows/" + rt.execute.FlowID + "/" + rt.execute.ExecutionID +
					"/calls/" + incoming.CallID + "/result.json"
				if incoming.ResultPath != expected {
					return nil, protocolError("call_result path is not the call's result.json")
				}
				callRoot := "runtime/flows/" + rt.execute.FlowID + "/" + rt.execute.ExecutionID + "/calls/" + incoming.CallID
				filename, err := ResolveFlowResultPath(rt.projectRoot, incoming.ResultPath, callRoot)
				if err != nil {
					return nil, protocolError("invalid call result path: %v", err)
				}
				data, err := os.ReadFile(filename)
				if err != nil {
					return nil, hostError("result_invalid", "read call result: %v", err)
				}
				if len(data) > MaxResultBytes {
					return nil, hostError("result_invalid", "call result exceeds 256 KiB")
				}
				if err := ValidateStrictJSON(data, MaxJSONDepth); err != nil {
					return nil, hostError("result_invalid", "%v", err)
				}
				value, err := decodeJSONValue(data)
				if err != nil {
					return nil, hostError("result_invalid", "%v", err)
				}
				pending.values[incoming.Seq] = value
			case *CancelFrame:
				rt.ackCancellation()
				return nil, hostError("cancelled", "flow execution cancelled: %s", rt.cancelReason)
			default:
				return nil, protocolError("unexpected Driver frame while waiting for call_result")
			}
		case <-rt.done:
			return nil, errors.New("flow host input closed")
		}
	}
	if rt.cancelled.Load() {
		rt.ackCancellation()
		return nil, hostError("cancelled", "flow execution cancelled: %s", rt.cancelReason)
	}
	out := make(map[int]callOutcome, count)
	for seq, value := range pending.values {
		out[seq] = callOutcome{callID: pending.callIDs[seq], value: value}
	}
	return out, nil
}

func (rt *hostRuntime) ackCancellation() {
	if !rt.cancelled.Load() {
		return
	}
	rt.ackOnce.Do(func() {
		_ = rt.write(CancelAckFrame{V: ProtocolVersion, Op: OpCancelAck, RequestID: rt.currentID})
	})
}

func (rt *hostRuntime) settleFailed(err error) error {
	if rt.inputFailure != nil {
		return rt.inputFailure
	}
	code := "script_error"
	message := err.Error()
	var hostErr *HostError
	if errors.As(err, &hostErr) {
		code, message = hostErr.Code, hostErr.Message
	}
	// Inbound protocol errors are fatal to the Host. The Driver must terminate
	// the execution rather than treating them as an ordinary script failure.
	var inputErr *inputReadError
	if errors.As(err, &inputErr) {
		return err
	}
	rt.stopReader()
	writeErr := rt.write(SettledFrame{
		V: ProtocolVersion, Op: OpSettled, RequestID: rt.currentID,
		Status: "failed", Error: &FlowError{Code: code, Message: message},
	})
	if writeErr != nil {
		return writeErr
	}
	return nil
}

func (rt *hostRuntime) errorFor(err error) error {
	var evalErr *starlark.EvalError
	if errors.As(err, &evalErr) {
		return hostError("script_error", "%s", evalErr.Msg)
	}
	return err
}

func finalBytes(value starlark.Value) ([]byte, error) {
	if text, ok := starlark.AsString(value); ok {
		if len(text) > MaxResultBytes {
			return nil, hostError("result_invalid", "final result exceeds 256 KiB")
		}
		return []byte(text), nil
	}
	data, err := starlarkToJSON(value, 0)
	if err != nil {
		return nil, hostError("result_invalid", "%v", err)
	}
	if len(data) > MaxResultBytes {
		return nil, hostError("result_invalid", "final result exceeds 256 KiB")
	}
	return data, nil
}

func jsonEncodeBuiltin(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var value starlark.Value
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "value", &value); err != nil {
		return nil, err
	}
	data, err := starlarkToJSON(value, 0)
	if err != nil {
		return nil, err
	}
	if len(data) > MaxResultBytes {
		return nil, errors.New("json.encode result exceeds 256 KiB")
	}
	return starlark.String(data), nil
}

func jsonDecodeBuiltin(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var text string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "value", &text); err != nil {
		return nil, err
	}
	if len(text) > MaxResultBytes {
		return nil, errors.New("json.decode input exceeds 256 KiB")
	}
	value, err := decodeJSONValue([]byte(text))
	if err != nil {
		return nil, err
	}
	return value, nil
}

func decodeJSONValue(data []byte) (starlark.Value, error) {
	if err := ValidateStrictJSON(data, MaxJSONDepth); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	return jsonToStarlark(value, 0)
}

func jsonToStarlark(value any, depth int) (starlark.Value, error) {
	if depth > MaxJSONDepth {
		return nil, errors.New("JSON nesting exceeds 32 levels")
	}
	switch v := value.(type) {
	case nil:
		return starlark.None, nil
	case bool:
		return starlark.Bool(v), nil
	case string:
		return starlark.String(v), nil
	case json.Number:
		text := v.String()
		if !strings.ContainsAny(text, ".eE") {
			if integer, ok := new(big.Int).SetString(text, 10); ok {
				return starlark.MakeBigInt(integer), nil
			}
		}
		number, err := strconv.ParseFloat(text, 64)
		if err != nil || math.IsNaN(number) || math.IsInf(number, 0) {
			return nil, fmt.Errorf("invalid JSON number %q", text)
		}
		return starlark.Float(number), nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, errors.New("non-finite JSON number")
		}
		return starlark.Float(v), nil
	case []any:
		items := make([]starlark.Value, len(v))
		for i, item := range v {
			converted, err := jsonToStarlark(item, depth+1)
			if err != nil {
				return nil, err
			}
			items[i] = converted
		}
		return starlark.NewList(items), nil
	case map[string]any:
		dict := starlark.NewDict(len(v))
		for key, item := range v {
			converted, err := jsonToStarlark(item, depth+1)
			if err != nil {
				return nil, err
			}
			if err := dict.SetKey(starlark.String(key), converted); err != nil {
				return nil, err
			}
		}
		return dict, nil
	default:
		return nil, fmt.Errorf("unsupported JSON value %T", value)
	}
}

func starlarkToJSON(value starlark.Value, depth int) ([]byte, error) {
	if depth > MaxJSONDepth {
		return nil, errors.New("JSON nesting exceeds 32 levels")
	}
	var buf bytes.Buffer
	if err := writeStarlarkJSON(&buf, value, depth); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeStarlarkJSON(buf *bytes.Buffer, value starlark.Value, depth int) error {
	if depth > MaxJSONDepth {
		return errors.New("JSON nesting exceeds 32 levels")
	}
	switch v := value.(type) {
	case starlark.NoneType:
		buf.WriteString("null")
	case starlark.Bool:
		if v {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
	case starlark.Int:
		buf.WriteString(v.String())
	case starlark.Float:
		number := float64(v)
		if math.IsNaN(number) || math.IsInf(number, 0) {
			return errors.New("cannot encode non-finite float")
		}
		buf.WriteString(strconv.FormatFloat(number, 'g', -1, 64))
	case starlark.String:
		encoded, _ := json.Marshal(string(v))
		buf.Write(encoded)
	case starlark.IterableMapping:
		items := v.Items()
		type pair struct{ key, value string }
		encoded := make([]pair, 0, len(items))
		for _, item := range items {
			key, ok := starlark.AsString(item[0])
			if !ok {
				return fmt.Errorf("JSON object key has type %s, want string", item[0].Type())
			}
			var child bytes.Buffer
			if err := writeStarlarkJSON(&child, item[1], depth+1); err != nil {
				return err
			}
			quotedKey, _ := json.Marshal(key)
			encoded = append(encoded, pair{key: string(quotedKey), value: child.String()})
		}
		sort.Slice(encoded, func(i, j int) bool { return encoded[i].key < encoded[j].key })
		buf.WriteByte('{')
		for i, item := range encoded {
			if i != 0 {
				buf.WriteByte(',')
			}
			buf.WriteString(item.key)
			buf.WriteByte(':')
			buf.WriteString(item.value)
		}
		buf.WriteByte('}')
	case starlark.Iterable:
		iterator := v.Iterate()
		defer iterator.Done()
		var item starlark.Value
		buf.WriteByte('[')
		first := true
		for iterator.Next(&item) {
			if !first {
				buf.WriteByte(',')
			}
			first = false
			if err := writeStarlarkJSON(buf, item, depth+1); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
	default:
		return fmt.Errorf("cannot encode %s as JSON", value.Type())
	}
	return nil
}

func truncateUTF8(text string, max int) string {
	if len(text) <= max {
		return text
	}
	text = text[:max]
	for len(text) > 0 && !utf8.ValidString(text) {
		text = text[:len(text)-1]
	}
	return text
}
