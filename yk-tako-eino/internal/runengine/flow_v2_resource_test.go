package runengine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/gorm"
)

func TestFlowResourceExceededBoundary(t *testing.T) {
	for _, tc := range []struct {
		name     string
		memory   any
		limit    any
		exceeded bool
	}{
		{name: "below", memory: int64(9), limit: int64(10)},
		{name: "equal", memory: int64(10), limit: int64(10)},
		{name: "above", memory: int64(11), limit: int64(10), exceeded: true},
		{name: "missing memory", limit: int64(10)},
		{name: "missing limit", memory: int64(11)},
		{name: "wrong type", memory: 11, limit: int64(10)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := flowResourceExceeded(map[string]any{"memoryBytes": tc.memory, "memoryMaxBytes": tc.limit}); got != tc.exceeded {
				t.Fatalf("flowResourceExceeded()=%v, want %v", got, tc.exceeded)
			}
		})
	}
}

func TestFlowCgroupResourceReadsKernelCounters(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"memory.current": "123456\n",
		"pids.current":   "17\n",
		"cpu.stat":       "usage_usec 98765\nuser_usec 100\n",
		"memory.events":  "low 0\nhigh 0\nmax 2\noom 1\noom_kill 3\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	snapshot, err := flowCgroupResource(root, 1<<30, map[string]any{"memorySoftLimit": false, "memoryMaxBytes": int64(1 << 30)})
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]any{
		"memoryBytes": int64(123456), "memoryMaxBytes": int64(1 << 30),
		"pids": int64(17), "cpuUsageUsec": int64(98765), "oomKills": int64(3), "source": "cgroup",
	} {
		if snapshot[key] != want {
			t.Fatalf("%s=%v, want %v", key, snapshot[key], want)
		}
	}
}

func TestRecordFlowCallResourceTerminalRaceIsNoOp(t *testing.T) {
	s := newTestStore(t, time.Minute, time.Minute)
	ws, sid, rid := crosscutWorkspace(t, s, "call-resource-terminal-race")
	flow := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusRunning)
	execution, call := seedFlowStoreExecution(t, s, flow)
	if err := s.db.Model(&FlowAgentCall{}).Where("id=?", call.ID).UpdateColumn("status", FlowV2CallRunning).Error; err != nil {
		t.Fatal(err)
	}
	resource := map[string]any{"memoryBytes": int64(10), "memoryMaxBytes": int64(20)}
	changed, err := s.RecordFlowCallResourceV2(context.Background(), execution.ID, execution.DriverLeaseEpoch, call.ID, resource)
	if err != nil || !changed {
		t.Fatalf("running resource update changed=%v err=%v", changed, err)
	}
	if err := s.db.Model(&FlowAgentCall{}).Where("id=?", call.ID).UpdateColumn("status", FlowV2CallSucceeded).Error; err != nil {
		t.Fatal(err)
	}
	changed, err = s.RecordFlowCallResourceV2(context.Background(), execution.ID, execution.DriverLeaseEpoch, call.ID, resource)
	if err != nil || changed {
		t.Fatalf("terminal resource update changed=%v err=%v", changed, err)
	}
	_, err = s.RecordFlowCallResourceV2(context.Background(), execution.ID, execution.DriverLeaseEpoch, "fc_missing", resource)
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("missing call resource update err=%v", err)
	}
	_, err = s.RecordFlowCallResourceV2(context.Background(), execution.ID, execution.DriverLeaseEpoch+1, call.ID, resource)
	if !errors.Is(err, ErrFlowV2LeaseConflict) {
		t.Fatalf("stale epoch resource update err=%v", err)
	}
}
