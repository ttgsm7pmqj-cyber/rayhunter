// The web process observes the supervisor's atomic text summaries. It never
// opens QMDL data, checker output or the modem's diagnostic port.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	stateDir = "/var/run/rayhunter"
	keep     = 60
)

type window struct {
	End      int64  `json:"end_s"`
	Total    int64  `json:"total"`
	Skipped  int64  `json:"skipped"`
	Warnings int64  `json:"warnings"`
	Result   string `json:"result"`
}
type snapshot struct {
	State    string                       `json:"state"`
	Uptime   int64                        `json:"uptime_s"`
	Since    int64                        `json:"since_s"`
	Bytes    int64                        `json:"bytes"`
	History  []window                     `json:"history"`
	Warning  *window                      `json:"warning"`
	System   map[string]map[string]string `json:"system_stats"`
	Signal   *int                         `json:"signal_dbm"`
	Controls bool                         `json:"controls"`
}

func fields(path string) map[string]string {
	b, err := os.ReadFile(path)
	if err != nil || len(b) > 256 {
		return nil
	}
	values := make(map[string]string)
	for _, f := range strings.Fields(string(b)) {
		k, v, ok := strings.Cut(f, "=")
		if !ok || values[k] != "" {
			return nil
		}
		values[k] = v
	}
	return values
}
func number(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return -1
	}
	return n
}
func readWindow(path string, now int64) *window {
	v := fields(path)
	w := window{Result: v["window"], End: number(v["uptime_s"])}
	if w.End < 0 || w.End > now {
		return nil
	}
	switch w.Result {
	case "checked":
		w.Total = number(v["total"])
		w.Skipped = number(v["skipped"])
		w.Warnings = number(v["warnings"])
		if w.Total < 0 || w.Skipped < 0 || w.Skipped > w.Total || w.Warnings < 0 {
			return nil
		}
	case "empty", "discarded-low-memory", "analysis-failed":
	default:
		return nil
	}
	return &w
}

func uptime() int64 {
	data, _ := os.ReadFile("/proc/uptime")
	seconds, _, _ := strings.Cut(string(data), ".")
	return number(seconds)
}

func readState(dir string, now int64) (string, int64) {
	v := fields(filepath.Join(dir, "state"))
	since := number(v["uptime_s"])
	if since >= 0 && since <= now {
		switch v["state"] {
		case "needs-check", "check-installation", "stopped":
			return v["state"], since
		case "recording", "analysing", "waiting-for-modem", "waiting-for-memory", "recorder-unavailable", "analyser-unavailable":
			// A crashed process must not leave a perpetual green recording card.
			if now-since <= 105 {
				return v["state"], since
			}
		}
	}
	return "unavailable", 0
}

func size(bytes uint64) string { return fmt.Sprintf("%.1f MiB", float64(bytes)/(1024*1024)) }
func stats() map[string]map[string]string {
	mem := map[string]string{"free": "unknown", "used": "unknown", "total": "unknown"}
	var total, available uint64
	data, _ := os.ReadFile("/proc/meminfo")
	for _, line := range strings.Split(string(data), "\n") {
		v := strings.Fields(line)
		if len(v) < 2 {
			continue
		}
		switch v[0] {
		case "MemTotal:":
			total, _ = strconv.ParseUint(v[1], 10, 64)
		case "MemAvailable:":
			available, _ = strconv.ParseUint(v[1], 10, 64)
		}
	}
	if total > 0 && available <= total && available > 0 {
		mem["total"] = size(total * 1024)
		mem["free"] = size(available * 1024)
		mem["used"] = size((total - available) * 1024)
	}
	disk := map[string]string{"partition": "tmpfs", "mounted_on": "/tmp", "used_percent": "unknown", "used_size": "unknown", "available_size": "unknown"}
	var fs syscall.Statfs_t
	if syscall.Statfs("/tmp", &fs) == nil && fs.Blocks > 0 {
		unit := uint64(fs.Bsize)
		disk["total_size"] = size(fs.Blocks * unit)
		disk["used_size"] = size((fs.Blocks - fs.Bfree) * unit)
		disk["available_size"] = size(fs.Bavail * unit)
		disk["used_percent"] = fmt.Sprintf("%d%%", 100*(fs.Blocks-fs.Bfree)/fs.Blocks)
	}
	return map[string]map[string]string{"memory_stats": mem, "disk_stats": disk, "runtime_metadata": {"rayhunter_version": "0.13.0", "system_os": "OpenWrt", "arch": "aarch64"}}
}

// Use only the vendor's cached RSSI sample. No AT commands or cell identifiers.
func signalValue(data []byte, now int64) *int {
	var v struct {
		Signals []struct {
			Timestamp int64
			RSSI      int
		}
	}
	if json.Unmarshal(data, &v) != nil || len(v.Signals) != 1 {
		return nil
	}
	row := v.Signals[0]
	if row.Timestamp > now || now-row.Timestamp > 45 || row.RSSI >= 0 || row.RSSI < -150 {
		return nil
	}
	return &row.RSSI
}
func readSignal() *int {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, "/bin/ubus", "-t", "1", "call", "modem.signal", "get_signals", `{"time":1}`).Output()
	if err != nil {
		return nil
	}
	return signalValue(data, time.Now().Unix())
}

type monitor struct {
	mu    sync.RWMutex
	value snapshot
}

func (m *monitor) sample(dir string, now int64, signal *int, controls bool) {
	state, since := readState(dir, now)
	next := snapshot{State: state, Since: since, Uptime: now, Signal: signal, Controls: controls, System: stats()}
	if state == "recording" {
		if info, err := os.Lstat(filepath.Join(dir, "capture.qmdl")); err == nil && info.Mode().IsRegular() {
			next.Bytes = info.Size()
		}
	}
	last := readWindow(filepath.Join(dir, "last"), now)
	if w := readWindow(filepath.Join(dir, "warning"), now); w != nil && w.Warnings > 0 {
		next.Warning = w
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	next.History = m.value.History
	if next.History == nil || now < m.value.Uptime {
		next.History = []window{}
	}
	if last != nil && (len(next.History) == 0 || last.End > next.History[0].End) {
		next.History = append([]window{*last}, next.History...)
		if len(next.History) > keep {
			next.History = next.History[:keep]
		}
	}
	m.value = next
}
func (m *monitor) get() snapshot { m.mu.RLock(); defer m.mu.RUnlock(); return m.value }
