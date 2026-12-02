package probes

import (
	"fmt"
	"sort"
	"strings"

	"cann-ebpf/internal/config"
)

type Function struct {
	ID       uint32
	Name     string
	Category string
	// ProbeGroup optionally routes the function to a probe group other than
	// the one implied by Category. The high-frequency wait/memset calls added
	// in IDs 42-44 keep their semantic category (sync/memory) but are gated by
	// the independent, default-off sync_wait switch so enabling them never
	// changes the behaviour of the existing groups.
	ProbeGroup string
}

const probeGroupSyncWait = "sync_wait"

var supportedFunctions = []Function{
	{ID: 1, Name: "aclrtSynchronizeStream", Category: "sync"},
	{ID: 2, Name: "aclrtSynchronizeStreamWithTimeout", Category: "sync"},
	{ID: 3, Name: "aclrtSynchronizeEvent", Category: "sync"},
	{ID: 4, Name: "aclrtRecordEvent", Category: "event"},
	{ID: 5, Name: "aclrtStreamWaitEvent", Category: "event"},
	{ID: 6, Name: "aclrtQueryEventStatus", Category: "event"},
	{ID: 7, Name: "aclrtQueryEventWaitStatus", Category: "event"},
	{ID: 8, Name: "aclrtQueryEvent", Category: "event"},
	{ID: 9, Name: "aclrtSetDevice", Category: "handle"},
	{ID: 10, Name: "aclrtGetDevice", Category: "handle"},
	{ID: 11, Name: "aclrtSetCurrentContext", Category: "handle"},
	{ID: 12, Name: "aclrtCreateStream", Category: "handle"},
	{ID: 13, Name: "aclrtDestroyStream", Category: "handle"},
	{ID: 14, Name: "aclrtCreateEvent", Category: "handle"},
	{ID: 15, Name: "aclrtCreateEventWithFlag", Category: "handle"},
	{ID: 16, Name: "aclrtResetEvent", Category: "handle"},
	{ID: 17, Name: "aclrtDestroyEvent", Category: "handle"},
	{ID: 18, Name: "aclrtMalloc", Category: "memory"},
	{ID: 19, Name: "aclrtFree", Category: "memory"},
	{ID: 20, Name: "aclrtMallocHost", Category: "memory"},
	{ID: 21, Name: "aclrtFreeHost", Category: "memory"},
	{ID: 22, Name: "aclrtHostRegister", Category: "memory"},
	{ID: 23, Name: "aclrtHostUnregister", Category: "memory"},
	{ID: 24, Name: "aclrtGetMemInfo", Category: "memory"},
	{ID: 25, Name: "rtMemGetInfoEx", Category: "memory"},
	{ID: 26, Name: "aclrtMemcpyAsync", Category: "submit"},
	{ID: 27, Name: "aclrtLaunchKernel", Category: "submit"},
	{ID: 28, Name: "rtKernelLaunch", Category: "submit"},
	{ID: 29, Name: "rtKernelLaunchWithFlagV2", Category: "submit"},
	{ID: 30, Name: "rtMemcpyAsync", Category: "submit"},
	{ID: 31, Name: "HcclAllReduce", Category: "hccl"},
	{ID: 32, Name: "HcclAlltoAll", Category: "hccl"},
	{ID: 33, Name: "HcclAllGather", Category: "hccl"},
	{ID: 34, Name: "HcclReduceScatter", Category: "hccl"},
	{ID: 35, Name: "HcclBroadcast", Category: "hccl"},
	{ID: 36, Name: "HcclSend", Category: "hccl"},
	{ID: 37, Name: "HcclRecv", Category: "hccl"},
	// The launch path actually used by Orinfer with --graph full. Probing only
	// aclrtLaunchKernel/rtKernelLaunch reported "no kernel launches" while the
	// process issued ~500k of these per minute, which made a busy device look
	// idle.
	{ID: 38, Name: "aclrtLaunchKernelWithHostArgs", Category: "submit"},
	{ID: 39, Name: "rtsLaunchKernelWithHostArgs", Category: "submit"},
	{ID: 40, Name: "aclmdlRIExecuteAsync", Category: "submit"},
	{ID: 41, Name: "rtModelExecute", Category: "submit"},
	// Orinfer generates ~154 aclrtGetCurrentContext, ~53 aclrtRecordEvent and
	// ~8 aclrtMemsetAsync per token, and msprof's Runtime layer attributes
	// 767 s of a 279 s wall clock to Runtime@EventSynchronize. The existing
	// probes only covered the ACL wrappers (aclrtSynchronizeEvent /
	// aclrtSynchronizeStream), so the actual wait and the memset traffic were
	// invisible. These three are exported as follows on CANN 9.2.0:
	//   libruntime.so    rtEventSynchronize, rtStreamSynchronize
	//   libacl_rt.so     aclrtMemsetAsync (re-exported by libascendcl.so)
	// libruntime.so also exports rtMemsetAsync, but it is the implementation
	// the aclrtMemsetAsync wrapper calls; probing only the ACL entry point
	// avoids double counting the same memset.
	{ID: 42, Name: "rtEventSynchronize", Category: "sync", ProbeGroup: probeGroupSyncWait},
	{ID: 43, Name: "rtStreamSynchronize", Category: "sync", ProbeGroup: probeGroupSyncWait},
	{ID: 44, Name: "aclrtMemsetAsync", Category: "memory", ProbeGroup: probeGroupSyncWait},
	// The lts/rts variants are separate exports of the same semantics and which
	// one a given workload calls depends on the runtime path it takes: the
	// 3-concurrency profiling run waited in Runtime@EventSynchronize while the
	// live production traffic only ever called aclrtSynchronizeStreamWithTimeout
	// and neither rt* nor rts* (verified with bpftrace). Probing the whole family
	// avoids "the probe is attached but the workload uses a sibling symbol".
	{ID: 45, Name: "rtsEventSynchronize", Category: "sync", ProbeGroup: probeGroupSyncWait},
	{ID: 46, Name: "rtsStreamSynchronize", Category: "sync", ProbeGroup: probeGroupSyncWait},
}

func SupportedFunctions() []Function {
	out := make([]Function, len(supportedFunctions))
	copy(out, supportedFunctions)
	return out
}

func functionByID(id uint32) (Function, bool) {
	for _, fn := range supportedFunctions {
		if fn.ID == id {
			return fn, true
		}
	}
	return Function{}, false
}

func programNames(fn Function) (entry, exit string) {
	return "enter_" + fn.Name, "exit_" + fn.Name
}

// enabledFunctions drops opt-in functions whose probe group is disabled, so a
// default-off group costs nothing at all: no uprobe is attached to the hot
// symbol. Functions in the legacy groups are always kept, exactly as before.
func enabledFunctions(profile *config.Document, functions []Function) (kept []Function, disabled []string) {
	for _, fn := range functions {
		if fn.ProbeGroup == probeGroupSyncWait {
			if enabled, _, _, _ := probeConfigFor(profile, fn); !enabled {
				disabled = append(disabled, fn.Name)
				continue
			}
		}
		kept = append(kept, fn)
	}
	sort.Strings(disabled)
	return kept, disabled
}

func requestedFunctions(profile *config.Document) ([]Function, []string) {
	if profile == nil {
		return SupportedFunctions(), nil
	}
	overrides := profile.Spec.Cann.SymbolOverrides.All()
	if len(overrides) == 0 {
		return SupportedFunctions(), nil
	}
	requested := make(map[string]struct{}, len(overrides))
	for _, name := range overrides {
		requested[name] = struct{}{}
	}
	var out []Function
	for _, fn := range supportedFunctions {
		if _, ok := requested[fn.Name]; ok {
			out = append(out, fn)
		}
	}
	var unsupported []string
	for name := range requested {
		found := false
		for _, fn := range supportedFunctions {
			if fn.Name == name {
				found = true
				break
			}
		}
		if !found {
			unsupported = append(unsupported, name)
		}
	}
	sort.Strings(unsupported)
	var warnings []string
	if len(unsupported) > 0 {
		warnings = append(warnings, fmt.Sprintf("no compiled host probe for: %s", strings.Join(unsupported, ", ")))
	}
	return out, warnings
}

// probeConfigFor resolves the runtime map entry for one function.
//
// countOnly is separate from enabled on purpose: a probe group can be enabled
// for accounting (probe_stats) while emitting no spans. That is how the
// default-off sync_wait group can be turned on without paying for the inflight
// hash, ktime or ring buffer on every high-frequency call.
func probeConfigFor(profile *config.Document, fn Function) (enabled bool, sampleRate uint32, minDurationNS uint64, countOnly bool) {
	enabled = true
	sampleRate = 1
	if profile == nil {
		// Without a profile every compiled probe is enabled, except the
		// opt-in additions, which must stay off so the default behaviour is
		// exactly what it was before IDs 42-44 existed.
		if fn.ProbeGroup == probeGroupSyncWait {
			return false, 1, 0, true
		}
		return
	}
	probe := profile.Spec.Probes.Sync
	if fn.ProbeGroup != "" {
		switch fn.ProbeGroup {
		case probeGroupSyncWait:
			probe = profile.Spec.Probes.SyncWait
		}
	} else {
		switch fn.Category {
		case "event":
			probe = profile.Spec.Probes.Event
		case "submit":
			probe = profile.Spec.Probes.Submit
		case "hccl":
			probe = profile.Spec.Probes.Hccl
		case "memory":
			probe = profile.Spec.Probes.Memory
		case "handle":
			probe = profile.Spec.Probes.Handle
		}
	}
	enabled = probe.IsEnabled()
	// countOnly 恒为 false：count-only 分支实测不计数，已移除；计数仍由
	// probe_stats 的 entries/exits 精确提供（不受采样影响）。
	countOnly = false
	if probe.SampleRate > 0 {
		sampleRate = uint32(probe.SampleRate)
	}
	if probe.MinDurationUS > 0 {
		minDurationNS = uint64(probe.MinDurationUS) * 1000
	}
	return
}
