package profile

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// pprof.go emits the standard pprof protobuf profile format so an existing
// toolchain (`go tool pprof`, speedscope import, flame-graph renderers) can read
// a cann-ebpf profile without a cann-ebpf-specific viewer.
//
// The profile is a deterministic projection of Result.Samples: one sample per
// folded path, one Location per frame, leaf frame first (the pprof convention).
// Only the fields required to render stacks are written; the read model holds no
// prompt, tensor, or payload data, so none can leak into the profile.

// pprof profile message field numbers, per
// github.com/google/pprof/proto/profile.proto.
const (
	fieldProfileSampleType      = 1
	fieldProfileSample          = 2
	fieldProfileLocation        = 4
	fieldProfileFunction        = 5
	fieldProfileStringTab       = 6
	fieldProfileTimeNanos       = 9
	fieldProfileDefaultSampType = 14
)

// writePProf encodes one profile with the current time stamped in the header.
func writePProf(w io.Writer, result Result, compress bool) error {
	return writePProfAt(w, result, compress, time.Now().UnixNano())
}

// writePProfAt is the deterministic form used by tests: the header timestamp is
// supplied by the caller so two encodings of the same result are byte-identical.
func writePProfAt(w io.Writer, result Result, compress bool, timeNanos int64) error {
	var raw bytes.Buffer
	enc := protoEncoder{buf: &raw}

	// String table: index 0 is always the empty string.
	stringsTable := []string{""}
	stringIndex := map[string]int64{"": 0}
	intern := func(value string) int64 {
		if index, ok := stringIndex[value]; ok {
			return index
		}
		index := int64(len(stringsTable))
		stringsTable = append(stringsTable, value)
		stringIndex[value] = index
		return index
	}

	sampleTypeIndex := intern(measureLabel(result.Measure))
	unitIndex := intern(Unit(result.Measure))

	paths := result.SortedPaths()

	// Sample type is written first so a naive reader sees the value semantics
	// before any sample. Its string indices were interned above; the string
	// table itself is emitted last (protobuf field order does not matter, but the
	// indices must already exist, so the table must never be written earlier).
	//
	// period/period_type are intentionally omitted: a profile built from a
	// completed run has no sampling period, and inventing one (period=1ns) would
	// make `go tool pprof -mean` report meaningless numbers.
	var sampleTypeBuf bytes.Buffer
	sampleTypeEnc := protoEncoder{buf: &sampleTypeBuf}
	sampleTypeEnc.varintField(1, uint64(sampleTypeIndex))
	sampleTypeEnc.varintField(2, uint64(unitIndex))
	enc.bytesField(fieldProfileSampleType, sampleTypeBuf.Bytes())
	enc.varintField(fieldProfileDefaultSampType, 1)
	enc.varintField(fieldProfileTimeNanos, uint64(timeNanos))

	// Intern one Function+Location per distinct frame so repeated frames across
	// paths fold into one pprof location.
	type functionRef struct {
		id  uint64
		loc uint64
	}
	frames := []string{}
	refs := map[string]functionRef{}
	for _, path := range paths {
		for _, frame := range strings.Split(path.Path, ";") {
			if _, ok := refs[frame]; ok {
				continue
			}
			id := uint64(len(frames) + 1)
			refs[frame] = functionRef{id: id, loc: id}
			frames = append(frames, frame)
		}
	}

	// Samples: pprof stores the leaf frame first.
	for _, path := range paths {
		stackFrames := strings.Split(path.Path, ";")
		var sample bytes.Buffer
		sampleEnc := protoEncoder{buf: &sample}
		for i := len(stackFrames) - 1; i >= 0; i-- {
			sampleEnc.varintField(1, refs[stackFrames[i]].loc)
		}
		sampleEnc.varintField(2, uint64(path.Value))
		enc.bytesField(fieldProfileSample, sample.Bytes())
	}

	// Locations: one Line pointing at the frame's Function.
	for _, frame := range frames {
		ref := refs[frame]
		var locationBuf bytes.Buffer
		locationEnc := protoEncoder{buf: &locationBuf}
		locationEnc.varintField(1, ref.loc)
		var lineBuf bytes.Buffer
		lineEnc := protoEncoder{buf: &lineBuf}
		lineEnc.varintField(1, ref.id)
		locationEnc.bytesField(4, lineBuf.Bytes())
		enc.bytesField(fieldProfileLocation, locationBuf.Bytes())
	}

	// Functions.
	for _, frame := range frames {
		ref := refs[frame]
		var functionBuf bytes.Buffer
		functionEnc := protoEncoder{buf: &functionBuf}
		functionEnc.varintField(1, ref.id)
		functionEnc.varintField(2, uint64(intern(frame)))
		functionEnc.varintField(3, uint64(intern(frame)))
		enc.bytesField(fieldProfileFunction, functionBuf.Bytes())
	}

	// String table.
	for _, value := range stringsTable {
		enc.stringField(fieldProfileStringTab, value)
	}

	payload := raw.Bytes()
	if compress {
		var compressed bytes.Buffer
		writer := gzip.NewWriter(&compressed)
		if _, err := writer.Write(payload); err != nil {
			return fmt.Errorf("gzip profile: %w", err)
		}
		if err := writer.Close(); err != nil {
			return fmt.Errorf("gzip profile: %w", err)
		}
		payload = compressed.Bytes()
	}
	_, err := w.Write(payload)
	return err
}

// WritePProf writes the pprof protobuf to w, gzip-compressed when compress is
// true.
func WritePProf(w io.Writer, result Result, compress bool) error {
	return writePProf(w, result, compress)
}

// WritePProfFile writes a pprof profile to path. A .gz suffix selects gzip
// compression, which `go tool pprof` reads transparently.
func WritePProfFile(path string, result Result) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	compress := strings.HasSuffix(strings.ToLower(path), ".gz")
	if err := writePProf(file, result, compress); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}

func measureLabel(measure string) string {
	switch measure {
	case MeasureWall:
		return "cann_wall_ns"
	case MeasureOffCPU:
		return "cann_offcpu_ns"
	case MeasureFutex:
		return "cann_futex_ns"
	case MeasureDevice:
		return "cann_device_ns"
	case MeasureCount:
		return "cann_ops"
	default:
		return "cann_" + measure
	}
}

// protoEncoder is a minimal protobuf wire-format writer. Hand-rolling it keeps
// the profile package dependency-free at ~25 lines instead of pulling in a
// protobuf runtime and generated code for one message family.
type protoEncoder struct {
	buf *bytes.Buffer
}

func (e protoEncoder) varintField(field int, value uint64) {
	e.buf.WriteByte(byte(field<<3 | 0)) // wire type 0 = varint
	e.varint(value)
}

func (e protoEncoder) bytesField(field int, value []byte) {
	e.buf.WriteByte(byte(field<<3 | 2)) // wire type 2 = length-delimited
	e.varint(uint64(len(value)))
	e.buf.Write(value)
}

func (e protoEncoder) stringField(field int, value string) {
	e.bytesField(field, []byte(value))
}

func (e protoEncoder) varint(value uint64) {
	for value >= 0x80 {
		e.buf.WriteByte(byte(value) | 0x80)
		value >>= 7
	}
	e.buf.WriteByte(byte(value))
}
