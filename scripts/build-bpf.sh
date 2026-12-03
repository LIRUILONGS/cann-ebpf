#!/bin/sh
# Rebuild the eBPF objects.
#
# Why the flags matter:
#   -target bpfel   little-endian BPF (the target hosts are aarch64 LE)
#   -mcpu=v1        keep the instruction set the kernels we support accept
#   -g              emit BTF; CO-RE relocations and BTF-style maps both need it
#   -D__TARGET_ARCH_arm64
#                   clang does not set this for a BPF target, and cann.bpf.c
#                   refuses to build without it: the uprobe argument registers are
#                   aarch64 user ABI, so building for another arch must be a
#                   deliberate port, not an accident.
#
# llvm-strip --strip-debug removes .debug_* but keeps .BTF, which the loader needs.
set -eu
CLANG=${CLANG:-clang}
STRIP=${STRIP:-llvm-strip}

build() {
	src="$1"
	out="$2"
	"$CLANG" --target=bpfel -mcpu=v1 -O2 -g -D__TARGET_ARCH_arm64 -c "$src" -o "$out"
	if command -v "$STRIP" >/dev/null 2>&1; then
		"$STRIP" --strip-debug "$out"
	fi
	printf '%-42s %s\n' "$out" "$(wc -c <"$out") bytes"
}

build internal/probes/bpf/cann.bpf.c internal/probes/bpf/cann.bpf.o
build internal/metrics/bpf/mem_net.bpf.c internal/metrics/bpf/mem_net.bpf.o
