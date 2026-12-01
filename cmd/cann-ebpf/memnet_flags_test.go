package main

import (
	"testing"
	"time"
)

func TestParseSampleArgsMemoryNetwork(t *testing.T) {
	config, err := parseSampleArgs([]string{"--out", "runs/mn", "--memory", "--network", "--pid", "123"})
	if err != nil {
		t.Fatal(err)
	}
	if !config.Memory || !config.Network {
		t.Fatalf("flags not recorded: %+v", config)
	}
	if len(config.PIDs) != 1 || config.PIDs[0] != 123 {
		t.Fatalf("pids = %v", config.PIDs)
	}
}

// Both sources are uprobe/kprobe based and scope their attachments to the target
// PIDs, so running without --pid would either attach to everything or nothing.
func TestBuildSampleSourcesMemoryNetworkRequirePID(t *testing.T) {
	for _, flagName := range []string{"--memory", "--network"} {
		config, err := parseSampleArgs([]string{"--out", "runs/mn", flagName})
		if err != nil {
			t.Fatalf("%s: parse: %v", flagName, err)
		}
		if _, err := buildSampleSources(config); err == nil {
			t.Fatalf("%s without --pid must fail", flagName)
		}
	}
}

func TestBuildSampleSourcesMemoryAndNetwork(t *testing.T) {
	config, err := parseSampleArgs([]string{"--out", "runs/mn", "--memory", "--network", "--pid", "123"})
	if err != nil {
		t.Fatal(err)
	}
	sources, err := buildSampleSources(config)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, source := range sources {
		names[source.Name()] = true
	}
	if !names["memnet-ebpf"] || !names["net-ebpf"] {
		t.Fatalf("source names = %v, want memnet-ebpf and net-ebpf", names)
	}
}

// In attach mode a missing PID is a warning, not a fatal error when the mode is
// auto: attach already discovered the workload, and an empty PID list means the
// eBPF capture is what matters, not that the run should die. Strict "on" still
// refuses to start with no usable source, which is covered separately.
func TestBuildAttachMetricSourcesMemoryNetworkWithoutPIDWarns(t *testing.T) {
	sources, warnings, err := buildAttachMetricSources(attachMetricsConfig{
		Mode: "auto", NPUBackend: "off", Interval: time.Second,
		Memory: true, Network: true, PIDs: nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 0 {
		t.Fatalf("sources = %v, want none", sources)
	}
	if len(warnings) != 2 {
		t.Fatalf("warnings = %v, want 2 (one per source)", warnings)
	}
}

// Strict mode must refuse to run with no usable source rather than silently
// collecting nothing.
func TestBuildAttachMetricSourcesMemoryNetworkWithoutPIDStrictFails(t *testing.T) {
	if _, _, err := buildAttachMetricSources(attachMetricsConfig{
		Mode: "on", NPUBackend: "off", Interval: time.Second,
		Memory: true, Network: true, PIDs: nil,
	}); err == nil {
		t.Fatal("strict mode without --pid must fail")
	}
}

func TestBuildAttachMetricSourcesMemoryAndNetwork(t *testing.T) {
	sources, warnings, err := buildAttachMetricSources(attachMetricsConfig{
		Mode: "on", NPUBackend: "off", Interval: time.Second,
		Memory: true, Network: true, PIDs: []int{123},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v", warnings)
	}
	names := map[string]bool{}
	for _, source := range sources {
		names[source.Name()] = true
	}
	if !names["memnet-ebpf"] || !names["net-ebpf"] {
		t.Fatalf("source names = %v", names)
	}
}

// probes.network (and probes.memnet) in a profile must turn the sources on when
// the CLI flag is absent. Before this was wired the YAML switch parsed fine and
// then nothing read it, so setting it had no effect at all.
func TestBuildAttachMetricSourcesConfigSwitchEnables(t *testing.T) {
	sources, _, err := buildAttachMetricSources(attachMetricsConfig{
		Mode: "on", NPUBackend: "off", Interval: time.Second,
		NetworkFromConfig: true, MemoryFromConfig: true, PIDs: []int{123},
	})
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, source := range sources {
		names[source.Name()] = true
	}
	if !names["net-ebpf"] || !names["memnet-ebpf"] {
		t.Fatalf("source names = %v, want net-ebpf and memnet-ebpf from config", names)
	}
}

// A profile switch is an opt-in, not a default: leaving it unset must not start
// uprobe/kprobe attachments that the operator never asked for.
func TestBuildAttachMetricSourcesConfigSwitchUnsetIsOff(t *testing.T) {
	sources, _, err := buildAttachMetricSources(attachMetricsConfig{
		Mode: "auto", NPUBackend: "off", Interval: time.Second, PIDs: []int{123},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range sources {
		if source.Name() == "memnet-ebpf" || source.Name() == "net-ebpf" {
			t.Fatalf("source %s started without being requested", source.Name())
		}
	}
}
