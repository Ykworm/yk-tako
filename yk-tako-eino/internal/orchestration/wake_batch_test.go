package orchestration

import (
	"testing"

	"github.com/redis/go-redis/v9"

	"yk-tako-eino/internal/runengine"
)

func TestWakeBatch(t *testing.T) {
	if lastID, triggered := wakeBatch(nil, "0-0"); triggered || lastID != "0-0" {
		t.Fatalf("空批次 = %q/%v, want 0-0/false", lastID, triggered)
	}
	streams := []redis.XStream{
		{Stream: runengine.KeyTaskWake, Messages: []redis.XMessage{{ID: "1-0"}, {ID: "1-1"}}},
		{Stream: runengine.KeyTaskWake, Messages: []redis.XMessage{{ID: "1-2"}}},
	}
	lastID, triggered := wakeBatch(streams, "0-0")
	if !triggered || lastID != "1-2" {
		t.Fatalf("三条事件 = %q/%v, want 1-2/true（合并成一轮，位置取最后）", lastID, triggered)
	}
	if lastID, triggered = wakeBatch([]redis.XStream{{Stream: runengine.KeyTaskWake}}, lastID); triggered || lastID != "1-2" {
		t.Fatalf("空流 = %q/%v, want 1-2/false", lastID, triggered)
	}
}
