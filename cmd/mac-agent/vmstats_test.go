package main

import (
	"os"
	"strings"
	"testing"
)

func TestVMStatMetrics16K(t *testing.T) {
	fixture, err := os.ReadFile("testdata/vm-stat-16k.txt")
	if err != nil {
		t.Fatal(err)
	}
	got, err := vmStatMetrics(string(fixture))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]float64{
		"node_memory_MemAvailable_bytes":                     (8810 + 307808 + 863) * 16384,
		"node_memory_Cached_bytes":                           228080 * 16384,
		"host_agent_macos_memory_wired_bytes":                62519 * 16384,
		"host_agent_macos_memory_compressor_bytes":           320730 * 16384,
		"host_agent_macos_memory_compressed_logical_bytes":   530557 * 16384,
		"host_agent_macos_memory_compressions_bytes_total":   191369619 * 16384,
		"host_agent_macos_memory_decompressions_bytes_total": 190347813 * 16384,
		"host_agent_macos_memory_pageins_bytes_total":        3187788 * 16384,
		"host_agent_macos_memory_pageouts_bytes_total":       22320 * 16384,
		"host_agent_macos_memory_swapins_bytes_total":        179551 * 16384,
		"host_agent_macos_memory_swapouts_bytes_total":       191387 * 16384,
	}
	if len(got) != len(want) {
		t.Fatalf("got %d metrics, want %d", len(got), len(want))
	}
	for name, value := range want {
		if got[name] != value {
			t.Errorf("%s = %v, want %v", name, got[name], value)
		}
	}
}

func TestVMStatMetrics4KMissingAndZero(t *testing.T) {
	fixture := "Mach Virtual Memory Statistics: (page size of 4096 bytes)\nPages free: 1.\nPages inactive: 2.\nPages speculative: 3.\nFile-backed pages: 4.\nSwapouts: 0.\n"
	got, err := vmStatMetrics(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if got["node_memory_MemAvailable_bytes"] != 6*4096 || got["node_memory_Cached_bytes"] != 4*4096 {
		t.Fatal("4 KiB page size or existing memory semantics changed")
	}
	if value, ok := got["host_agent_macos_memory_swapouts_bytes_total"]; !ok || value != 0 {
		t.Fatal("observed zero counter must be exported")
	}
	if _, ok := got["host_agent_macos_memory_compressor_bytes"]; ok {
		t.Fatal("missing compressor field must not become zero")
	}
	for _, bad := range []string{
		"",
		strings.Replace(fixture, "4096", "0", 1),
		strings.Replace(fixture, "Pages inactive: 2.\n", "", 1),
		strings.Replace(fixture, "Pages free: 1.", "Pages free: unknown.", 1),
	} {
		if _, err := vmStatMetrics(bad); err == nil {
			t.Errorf("accepted incomplete vm_stat: %q", bad)
		}
	}
}
