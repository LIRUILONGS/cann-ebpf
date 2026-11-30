package probes

import (
	"testing"

	"cann-ebpf/internal/runlog"
)

// Size/kind are captured for the memcpy family only. Every other span must keep
// a nil pointer so the report never shows an invented byte count.
func TestApplyMemcpySampleOnlyForMemcpyAPIs(t *testing.T) {
	memcpy := runlog.Span{Function: "aclrtMemcpyAsync"}
	applyMemcpySample(&memcpy, rawSpanEvent{Size: 8192, Kind: 2})
	if memcpy.SizeBytes == nil || *memcpy.SizeBytes != 8192 {
		t.Fatalf("size = %v", memcpy.SizeBytes)
	}
	if memcpy.MemcpyKind == nil || *memcpy.MemcpyKind != 2 {
		t.Fatalf("kind = %v", memcpy.MemcpyKind)
	}

	other := runlog.Span{Function: "aclrtCreateStream"}
	applyMemcpySample(&other, rawSpanEvent{Size: 8192, Kind: 2})
	if other.SizeBytes != nil || other.MemcpyKind != nil {
		t.Fatal("non-memcpy span must not carry a size")
	}
}

func TestApplyMemcpySampleKeepsZeroSize(t *testing.T) {
	span := runlog.Span{Function: "rtMemcpyAsync"}
	applyMemcpySample(&span, rawSpanEvent{Size: 0, Kind: 1})
	if span.SizeBytes == nil || *span.SizeBytes != 0 {
		t.Fatal("a captured zero-byte copy must be distinguishable from not captured")
	}
}
