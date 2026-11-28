package runengine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	flowCallMemoryLimit = int64(1 << 30)
	flowHostMemoryLimit = int64(256 << 20)
)

func flowProcessResource(pgid int, cgroup string, memoryLimit int64) (map[string]any, error) {
	snapshot := map[string]any{
		"sampledAt":       time.Now().UTC().Format(time.RFC3339Nano),
		"memoryMaxBytes":  memoryLimit,
		"memorySoftLimit": runtime.GOOS == "darwin",
	}
	if runtime.GOOS == "linux" {
		if cgroup == "" {
			return nil, errors.New("Linux Flow process has no cgroup")
		}
		return flowCgroupResource(cgroup, memoryLimit, snapshot)
	}
	rss, err := flowProcessRSS(int64(pgid))
	if err != nil {
		return nil, err
	}
	snapshot["memoryBytes"] = rss
	snapshot["source"] = "process_group_rss"
	return snapshot, nil
}

func flowCgroupResource(path string, memoryLimit int64, snapshot map[string]any) (map[string]any, error) {
	read := func(name string) (string, error) {
		raw, err := os.ReadFile(filepath.Join(path, name))
		return strings.TrimSpace(string(raw)), err
	}
	memory, err := read("memory.current")
	if err != nil {
		return nil, fmt.Errorf("read Flow cgroup memory: %w", err)
	}
	pids, err := read("pids.current")
	if err != nil {
		return nil, fmt.Errorf("read Flow cgroup pids: %w", err)
	}
	memoryBytes, err := strconv.ParseInt(memory, 10, 64)
	if err != nil {
		return nil, errors.New("invalid Flow cgroup memory value")
	}
	pidsCurrent, err := strconv.ParseInt(pids, 10, 64)
	if err != nil {
		return nil, errors.New("invalid Flow cgroup pids value")
	}
	var cpuUsage int64
	if raw, readErr := read("cpu.stat"); readErr == nil {
		for _, line := range strings.Split(raw, "\n") {
			fields := strings.Fields(line)
			if len(fields) == 2 && fields[0] == "usage_usec" {
				cpuUsage, _ = strconv.ParseInt(fields[1], 10, 64)
				break
			}
		}
	}
	var oomKills int64
	if raw, readErr := read("memory.events"); readErr == nil {
		for _, line := range strings.Split(raw, "\n") {
			fields := strings.Fields(line)
			if len(fields) == 2 && fields[0] == "oom_kill" {
				oomKills, _ = strconv.ParseInt(fields[1], 10, 64)
				break
			}
		}
	}
	snapshot["memoryBytes"] = memoryBytes
	snapshot["pids"] = pidsCurrent
	snapshot["cpuUsageUsec"] = cpuUsage
	snapshot["oomKills"] = oomKills
	snapshot["source"] = "cgroup"
	return snapshot, nil
}

func flowResourceExceeded(snapshot map[string]any) bool {
	memory, memoryOK := snapshot["memoryBytes"].(int64)
	limit, limitOK := snapshot["memoryMaxBytes"].(int64)
	return memoryOK && limitOK && memory > limit
}

func flowExecutionResource(aggregate map[string]any) (map[string]any, error) {
	if runtime.GOOS == "linux" {
		raw, err := os.ReadFile("/proc/self/cgroup")
		if err != nil {
			return nil, errors.New("read Driver cgroup failed")
		}
		var driverPath string
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "0::") {
				driverPath = strings.TrimPrefix(line, "0::")
				break
			}
		}
		if driverPath == "" || driverPath == "/" {
			return nil, errors.New("Driver is not in an execution cgroup")
		}
		root := filepath.Join("/sys/fs/cgroup", strings.TrimPrefix(driverPath, "/"))
		root = filepath.Dir(root)
		return flowCgroupResource(root, 9728<<20, map[string]any{"source": "execution_cgroup"})
	}
	driverRSS, err := flowProcessRSS(int64(syscall.Getpgrp()))
	if err != nil {
		return nil, err
	}
	aggregate["driverMemoryBytes"] = driverRSS
	aggregate["memoryBytes"] = aggregate["memoryBytes"].(int64) + driverRSS
	aggregate["source"] = "process_group_rss_aggregate"
	return aggregate, nil
}
