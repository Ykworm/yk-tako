package runengine

import (
	"bufio"
	"fmt"
	"io"

	"yk-tako-eino/internal/flowhost"
)

// RunFlowHost is the internal process entry for the Flow Starlark host. The
// caller must supply anonymous pipes for stdin/stdout and a separate stderr log.
// No HTTP server, session/run store, or child-agent business channel is created.
func RunFlowHost(stdin io.Reader, stdout, stderr io.Writer) error {
	if stderr == nil {
		stderr = io.Discard
	}
	if err := flowhost.RunHost(stdin, stdout, stderr); err != nil {
		_, _ = fmt.Fprintf(stderr, "flow host: %v\n", err)
		return err
	}
	return nil
}

// The canonical wire types live in internal/flowhost so the Driver can consume
// them without depending on v1 Flow models. These aliases keep the runengine
// process-entry surface convenient without introducing a second protocol.
type FlowHostError = flowhost.FlowError
type FlowExecuteFrame = flowhost.ExecuteFrame
type FlowReadyFrame = flowhost.ReadyFrame
type FlowPhaseFrame = flowhost.PhaseFrame
type FlowLogFrame = flowhost.LogFrame
type FlowCallItem = flowhost.CallItem
type FlowCallFrame = flowhost.CallFrame
type FlowSettledFrame = flowhost.SettledFrame
type FlowCancelAckFrame = flowhost.CancelAckFrame
type FlowAcceptedFrame = flowhost.AcceptedFrame
type FlowCallResultFrame = flowhost.CallResultFrame
type FlowCancelFrame = flowhost.CancelFrame
type FlowInboundFrame = flowhost.InboundFrame

const (
	FlowProtocolVersion    = flowhost.ProtocolVersion
	FlowHostMaxLineBytes   = flowhost.MaxLineBytes
	FlowHostMaxJSONDepth   = flowhost.MaxJSONDepth
	FlowHostMaxResultBytes = flowhost.MaxResultBytes
)

// DecodeFlowHostFrame strictly validates one inbound JSON-lines frame.
func DecodeFlowHostFrame(line []byte) (FlowInboundFrame, error) {
	return flowhost.DecodeInboundFrame(line)
}

// WriteFlowHostFrame emits one compact JSON line on the private control pipe.
func WriteFlowHostFrame(w io.Writer, frame any) error {
	return flowhost.WriteFrame(w, frame)
}

// FlowHostFrameScanner applies the protocol's explicit 1 MiB line bound.
func FlowHostFrameScanner(r io.Reader) *bufio.Scanner {
	return flowhost.FrameScanner(r)
}
