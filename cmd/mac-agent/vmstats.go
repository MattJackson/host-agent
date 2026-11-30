package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var vmPageSizeRe = regexp.MustCompile(`page size of (\d+) bytes`)
var vmValueRe = regexp.MustCompile(`^([^:]+):\s+(\d+)\.$`)

// vmStatMetrics keeps the existing available-memory approximation while exposing
// the host counters needed to distinguish resident VM memory from active churn.
// Optional fields are absent when unavailable: missing telemetry is not zero.
func vmStatMetrics(text string) (map[string]float64, error) {
	m := vmPageSizeRe.FindStringSubmatch(text)
	if m == nil {
		return nil, fmt.Errorf("vm_stat page size unavailable")
	}
	pageSize, err := strconv.ParseFloat(m[1], 64)
	if err != nil || pageSize <= 0 {
		return nil, fmt.Errorf("invalid vm_stat page size")
	}
	pages := map[string]float64{}
	for _, line := range strings.Split(text, "\n") {
		if m := vmValueRe.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			v, err := strconv.ParseFloat(m[2], 64)
			if err == nil {
				pages[m[1]] = v
			}
		}
	}
	for _, name := range []string{"Pages free", "Pages inactive", "Pages speculative", "File-backed pages"} {
		if _, ok := pages[name]; !ok {
			return nil, fmt.Errorf("vm_stat field unavailable: %s", name)
		}
	}
	out := map[string]float64{
		"node_memory_MemAvailable_bytes": (pages["Pages free"] + pages["Pages inactive"] + pages["Pages speculative"]) * pageSize,
		"node_memory_Cached_bytes":       pages["File-backed pages"] * pageSize,
	}
	for field, metric := range map[string]string{
		"Pages wired down":             "host_agent_macos_memory_wired_bytes",
		"Pages occupied by compressor": "host_agent_macos_memory_compressor_bytes",
		"Pages stored in compressor":   "host_agent_macos_memory_compressed_logical_bytes",
		"Compressions":                 "host_agent_macos_memory_compressions_bytes_total",
		"Decompressions":               "host_agent_macos_memory_decompressions_bytes_total",
		"Pageins":                      "host_agent_macos_memory_pageins_bytes_total",
		"Pageouts":                     "host_agent_macos_memory_pageouts_bytes_total",
		"Swapins":                      "host_agent_macos_memory_swapins_bytes_total",
		"Swapouts":                     "host_agent_macos_memory_swapouts_bytes_total",
	} {
		if value, ok := pages[field]; ok {
			out[metric] = value * pageSize
		}
	}
	return out, nil
}
