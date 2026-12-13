package agents

import (
	"time"

	"yk-tako-eino/internal/runengine"
)

// ExportListWires 适配内核 SubagentListItem。
func ExportListWires(dir string) ([]runengine.SubagentListItem, error) {
	items, err := ListWires(dir)
	if err != nil {
		return nil, err
	}
	out := make([]runengine.SubagentListItem, len(items))
	for i, it := range items {
		out[i] = runengine.SubagentListItem{
			SaID: it.SaID, AgentName: it.AgentName, Status: it.Status,
			CreatedAt: it.CreatedAt, FinishedAt: it.FinishedAt,
		}
	}
	return out, nil
}

// ExportWireExpired 给清扫器用。
func ExportWireExpired(path string, ttl time.Duration, now time.Time) (bool, error) {
	return wireExpired(path, ttl, now)
}
