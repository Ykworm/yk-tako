package runengine

import (
	"encoding/json"
	"errors"
)

var errFlowRuntimeUnavailable = errors.New("flow runtime unavailable")

const (
	eventFlowsChanged     = FlowEventStreamFlowsChanged
	notifKindFlowFinished = "flow_finished"
)

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n:]
}

func jsonRawText(text string) json.RawMessage {
	if text == "" {
		return json.RawMessage("null")
	}
	return json.RawMessage(text)
}
