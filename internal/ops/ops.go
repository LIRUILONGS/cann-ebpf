// Package ops parses msprof op-level Chrome Trace output
// (mindstudio_profiler_output/msprof_*.json) and answers the questions the
// eBPF probes cannot: how often each host API was called, how long it took in
// aggregate, and how much of each thread's wall clock was spent in the gaps
// between events.
//
// The real trace files are multi-gigabyte, so the parser is strictly streaming:
// it reads 32 MB chunks, keeps the tail of an unfinished record for the next
// chunk, and only ever materialises one top-level array element at a time.
package ops

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// defaultChunkSize is the read size used by ParseFile / ParsePathResult. A
// smaller value is only used by tests to force records across chunk seams.
const defaultChunkSize = 32 << 20

// traceRecordRE extracts the fixed prefix of a Chrome trace event. The order
// of name, pid, tid, ts is what msprof emits; an element that does not match is
// reported as an error rather than guessed at.
//
// dur is matched separately: msprof puts "ph":"X" between ts and dur, so
// requiring "dur" immediately after ts (as a single-regex parser would) silently
// loses every duration.
var (
	traceRecordRE = regexp.MustCompile(`^\{\s*"name"\s*:\s*"([^"]{1,120})"\s*,\s*"pid"\s*:\s*(-?\d+)\s*,\s*"tid"\s*:\s*(-?\d+)\s*,\s*"ts"\s*:\s*"([\d.]+)"`)
	durRE         = regexp.MustCompile(`"dur"\s*:\s*([\d.]+)`)
	// Chrome allows a numeric ts as well as msprof's quoted string.
	// phRE reads the Chrome phase tag: "X" is a duration event, everything else
	// (metadata "M", counter "C", instant "i" ...) is not something ops sums.
	phRE                   = regexp.MustCompile(`"ph"\s*:\s*"([A-Za-z])"`)
	traceRecordNumericTsRE = regexp.MustCompile(`^\{\s*"name"\s*:\s*"([^"]{1,120})"\s*,\s*"pid"\s*:\s*(-?\d+)\s*,\s*"tid"\s*:\s*(-?\d+)\s*,\s*"ts"\s*:\s*([\d.]+)`)
)

// Event is one Chrome trace array element reduced to the fields we aggregate.
// Ts and Dur are nanoseconds. Msprof writes ts as a quoted decimal string and
// dur as an unquoted number; both fit comfortably in float64 for a single run.
type Event struct {
	Name  string
	PID   int64
	TID   int64
	TsNS  float64
	DurNS float64
}

// NameRow is the per-event-name aggregate.
type NameRow struct {
	Name             string  `json:"name"`
	Count            int64   `json:"count"`
	SumDurNS         float64 `json:"sum_dur_ns"`
	SumDurMS         float64 `json:"sum_dur_ms"`
	PerSecond        float64 `json:"per_second"`
	PerToken         float64 `json:"per_token"`
	SumDurPerTokenNS float64 `json:"sum_dur_per_token_ns"`
	SharePct         float64 `json:"share_pct"`
}

// ThreadRow measures busy vs gap within one tid: events sorted by ts, busy is
// the sum of durations, gap is the sum of positive holes between them, and
// gap/(busy+gap) is the fraction of the thread's span that is spinning idle.
type ThreadRow struct {
	PID       int64   `json:"pid"`
	TID       int64   `json:"tid"`
	Events    int64   `json:"events"`
	BusyNS    float64 `json:"busy_ns"`
	BusyMS    float64 `json:"busy_ms"`
	GapNS     float64 `json:"gap_ns"`
	GapMS     float64 `json:"gap_ms"`
	SpanNS    float64 `json:"span_ns"`
	SpanMS    float64 `json:"span_ms"`
	IdleRatio float64 `json:"idle_ratio"`
}

// Result is the machine-readable output (`--json`).
type Result struct {
	Schema      string   `json:"schema"`
	Files       []string `json:"files"`
	Tokens      int64    `json:"tokens"`
	TotalEvents int64    `json:"total_events"`
	// SkippedRecords counts records that are valid Chrome trace entries but not
	// task events (msprof emits "ph":"M" metadata and "ph":"C" counters). They
	// are skipped, not treated as errors, because a real trace is full of them.
	SkippedRecords int64       `json:"skipped_records"`
	WindowNS       float64     `json:"window_ns"`
	WindowS        float64     `json:"window_s"`
	ByName         []NameRow   `json:"by_name"`
	ByThread       []ThreadRow `json:"by_thread"`
}

// ResolveFiles turns a path into the concrete trace files to read. A directory
// is expected to contain mindstudio_profiler_output/msprof_*.json (or to BE
// that directory). A plain file is used as-is.
func ResolveFiles(path string) ([]string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return []string{path}, nil
	}
	base := path
	if filepath.Base(filepath.Clean(path)) != "mindstudio_profiler_output" {
		base = filepath.Join(path, "mindstudio_profiler_output")
	}
	pattern := filepath.Join(base, "msprof_*.json")
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return nil, err
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("no msprof trace found: %s matched no files", pattern)
	}
	sort.Strings(matches)
	return matches, nil
}

// ParseFile parses a single trace file into memory. Intended for tests and for
// small files; the command path uses ParsePathResult, which streams.
func ParseFile(path string) ([]Event, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var events []Event
	intern := map[string]string{}
	if _, err := parseReader(f, defaultChunkSize, func(e Event) error {
		if interned, ok := intern[e.Name]; ok {
			e.Name = interned
		} else {
			intern[e.Name] = e.Name
		}
		events = append(events, e)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return events, nil
}

// ParsePathResult streams every resolved file directly into the aggregator so a
// 4.5 GB trace never has to be held in memory as a slice of events.
func ParsePathResult(path string, tokens int64) (Result, error) {
	files, err := ResolveFiles(path)
	if err != nil {
		return Result{}, err
	}
	agg := newAggregator(tokens, files)
	for _, file := range files {
		f, err := os.Open(file)
		if err != nil {
			return Result{}, err
		}
		var skipped int64
		skipped, err = parseReader(f, defaultChunkSize, func(e Event) error {
			agg.add(e)
			return nil
		})
		f.Close()
		if err != nil {
			return Result{}, fmt.Errorf("%s: %w", file, err)
		}
		agg.addSkipped(skipped)
	}
	return agg.result(), nil
}

// Aggregate builds a Result from an in-memory slice.
func Aggregate(events []Event, tokens int64, files []string) Result {
	agg := newAggregator(tokens, files)
	for _, e := range events {
		agg.add(e)
	}
	return agg.result()
}

// parseReader is the streaming core. It scans a JSON array of objects, hands
// each complete top-level element to emit, and carries the tail of an element
// that straddles a chunk boundary into the next read.
func parseReader(r io.Reader, chunkSize int, emit func(Event) error) (int64, error) {
	if chunkSize <= 0 {
		chunkSize = defaultChunkSize
	}
	buf := make([]byte, chunkSize)
	var carry []byte
	started := false
	depth := 0
	inString := false
	escaped := false
	elemStart := -1
	recordIndex := 0
	skippedRecords := int64(0)

	for {
		n, readErr := r.Read(buf)
		if n > 0 {
			data := make([]byte, 0, len(carry)+n)
			data = append(data, carry...)
			data = append(data, buf[:n]...)

			i := 0
			for i < len(data) {
				c := data[i]
				if !started {
					if isSpace(c) {
						i++
						continue
					}
					if c != '[' {
						return skippedRecords, fmt.Errorf("not a Chrome trace array: first non-space byte is %q (expected '[')", string(c))
					}
					started = true
					i++
					continue
				}
				if depth == 0 {
					switch {
					case isSpace(c), c == ',', c == ']':
						i++
						continue
					case c == '{':
						depth = 1
						inString = false
						escaped = false
						elemStart = i
						i++
						continue
					default:
						return skippedRecords, fmt.Errorf("unexpected byte %q between trace records at record %d", string(c), recordIndex)
					}
				}
				if inString {
					switch {
					case escaped:
						escaped = false
					case c == '\\':
						escaped = true
					case c == '"':
						inString = false
					}
					i++
					continue
				}
				switch c {
				case '"':
					inString = true
				case '{', '[':
					depth++
				case '}', ']':
					depth--
					if depth == 0 {
						event, skipped, err := decodeRecord(data[elemStart:i+1], recordIndex)
						if err != nil {
							return skippedRecords, err
						}
						if skipped {
							skippedRecords++
							recordIndex++
							elemStart = -1
							// The record is consumed: advance past its closing byte
							// and reset depth, otherwise the loop re-reads '}' and
							// reports "unexpected byte" .
							depth = 0
							i++
							continue
						}
						if err := emit(event); err != nil {
							return skippedRecords, err
						}
						recordIndex++
						elemStart = -1
					}
				}
				i++
			}

			if elemStart >= 0 {
				carry = append(carry[:0], data[elemStart:]...)
			} else {
				carry = carry[:0]
			}
			// The carried bytes are re-scanned from their '{' on the next
			// read, so the element machine restarts cleanly.
			depth = 0
			inString = false
			escaped = false
			elemStart = -1
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return skippedRecords, readErr
		}
	}

	if !started {
		return skippedRecords, fmt.Errorf("not a Chrome trace array: file is empty")
	}
	if len(carry) > 0 {
		return skippedRecords, fmt.Errorf("unterminated trace record %d at end of file", recordIndex)
	}
	return skippedRecords, nil
}

func decodeRecord(elem []byte, index int) (Event, bool, error) {
	m := traceRecordRE.FindSubmatch(elem)
	if m == nil {
		m = traceRecordNumericTsRE.FindSubmatch(elem)
	}
	if m == nil {
		// A metadata ("ph":"M") or counter ("ph":"C") record has no ts/dur and is
		// not something ops aggregates. msprof interleaves them with the task
		// events, so skipping is the only behaviour that can parse a real trace.
		if bytes.Contains(elem, []byte(`"ph"`)) {
			return Event{}, true, nil
		}
		return Event{}, false, fmt.Errorf("record %d is not a Chrome trace event: %s", index, snippet(elem))
	}
	pid, err := strconv.ParseInt(string(m[2]), 10, 64)
	if err != nil {
		return Event{}, false, fmt.Errorf("record %d: bad pid %q: %w", index, m[2], err)
	}
	tid, err := strconv.ParseInt(string(m[3]), 10, 64)
	if err != nil {
		return Event{}, false, fmt.Errorf("record %d: bad tid %q: %w", index, m[3], err)
	}
	ts, err := strconv.ParseFloat(string(m[4]), 64)
	if err != nil {
		return Event{}, false, fmt.Errorf("record %d: bad ts %q: %w", index, m[4], err)
	}
	// A counter ("ph":"C") carries a ts but no duration; summing it as a task
	// would invent 0 ms work and inflate the call count.
	if pm := phRE.FindSubmatch(elem); pm != nil && string(pm[1]) != "X" {
		return Event{}, true, nil
	}
	// The top-level "dur" comes after "ph" and before "args"; trim args so a
	// nested "dur" key can never be mistaken for the event duration.
	var dur float64
	rest := elem[len(m[0]):]
	if args := bytes.Index(rest, []byte(`"args"`)); args >= 0 {
		rest = rest[:args]
	}
	if dm := durRE.FindSubmatch(rest); dm != nil {
		dur, err = strconv.ParseFloat(string(dm[1]), 64)
		if err != nil {
			return Event{}, false, fmt.Errorf("record %d: bad dur %q: %w", index, dm[1], err)
		}
	}
	return Event{Name: string(m[1]), PID: pid, TID: tid, TsNS: ts, DurNS: dur * DurUnitNS}, false, nil
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\n' || c == '\r' || c == '\t'
}

func snippet(b []byte) string {
	const limit = 160
	s := strings.ReplaceAll(string(b), "\n", " ")
	if len(s) > limit {
		return s[:limit] + "..."
	}
	return s
}

type threadKey struct {
	pid int64
	tid int64
}

type nameAgg struct {
	count  int64
	sumDur float64
}

type threadAgg struct {
	pid   int64
	tid   int64
	count int64
	busy  float64
	// ts and end are kept as parallel slices to sort cheaply. 16 bytes per
	// event is the price of an exact per-thread gap measurement.
	ts  []float64
	end []float64
}

type aggregator struct {
	skipped int64
	files   []string
	tokens  int64
	total   int64
	has     bool
	minTs   float64
	maxEnd  float64
	names   map[string]*nameAgg
	order   []string // first-seen order, stabilises ties
	thread  map[threadKey]*threadAgg
	intern  map[string]string
}

func newAggregator(tokens int64, files []string) *aggregator {
	return &aggregator{
		files:  append([]string(nil), files...),
		tokens: tokens,
		names:  map[string]*nameAgg{},
		thread: map[threadKey]*threadAgg{},
		intern: map[string]string{},
	}
}

// addSkipped records trace entries that were valid but not task events.
func (a *aggregator) addSkipped(n int64) { a.skipped += n }

func (a *aggregator) add(e Event) {
	if interned, ok := a.intern[e.Name]; ok {
		e.Name = interned
	} else {
		a.intern[e.Name] = e.Name
	}
	a.total++
	end := e.TsNS + e.DurNS
	if !a.has {
		a.minTs, a.maxEnd = e.TsNS, end
		a.has = true
	} else {
		if e.TsNS < a.minTs {
			a.minTs = e.TsNS
		}
		if end > a.maxEnd {
			a.maxEnd = end
		}
	}
	name := a.names[e.Name]
	if name == nil {
		name = &nameAgg{}
		a.names[e.Name] = name
		a.order = append(a.order, e.Name)
	}
	name.count++
	name.sumDur += e.DurNS

	key := threadKey{pid: e.PID, tid: e.TID}
	th := a.thread[key]
	if th == nil {
		th = &threadAgg{pid: e.PID, tid: e.TID}
		a.thread[key] = th
	}
	th.count++
	th.busy += e.DurNS
	th.ts = append(th.ts, e.TsNS)
	th.end = append(th.end, end)
}

func (a *aggregator) result() Result {
	window := 0.0
	if a.has && a.maxEnd > a.minTs {
		window = a.maxEnd - a.minTs
	}
	windowS := window / 1e9
	var totalDur float64
	for _, name := range a.names {
		totalDur += name.sumDur
	}

	res := Result{
		Schema:         "cann.ops.v1",
		Files:          a.files,
		Tokens:         a.tokens,
		TotalEvents:    a.total,
		SkippedRecords: a.skipped,
		WindowNS:       window,
		WindowS:        windowS,
	}
	for _, name := range a.order {
		agg := a.names[name]
		row := NameRow{
			Name:     name,
			Count:    agg.count,
			SumDurNS: agg.sumDur,
			SumDurMS: agg.sumDur / 1e6,
		}
		if windowS > 0 {
			row.PerSecond = float64(agg.count) / windowS
		}
		if a.tokens > 0 {
			row.PerToken = float64(agg.count) / float64(a.tokens)
			row.SumDurPerTokenNS = agg.sumDur / float64(a.tokens)
		}
		if totalDur > 0 {
			row.SharePct = agg.sumDur / totalDur * 100
		}
		res.ByName = append(res.ByName, row)
	}
	sort.Slice(res.ByName, func(i, j int) bool {
		if res.ByName[i].SumDurNS != res.ByName[j].SumDurNS {
			return res.ByName[i].SumDurNS > res.ByName[j].SumDurNS
		}
		if res.ByName[i].Count != res.ByName[j].Count {
			return res.ByName[i].Count > res.ByName[j].Count
		}
		return res.ByName[i].Name < res.ByName[j].Name
	})

	for _, th := range a.thread {
		res.ByThread = append(res.ByThread, threadGapRow(th))
	}
	sort.Slice(res.ByThread, func(i, j int) bool {
		if res.ByThread[i].GapNS != res.ByThread[j].GapNS {
			return res.ByThread[i].GapNS > res.ByThread[j].GapNS
		}
		if res.ByThread[i].TID != res.ByThread[j].TID {
			return res.ByThread[i].TID < res.ByThread[j].TID
		}
		return res.ByThread[i].PID < res.ByThread[j].PID
	})
	return res
}

// threadGapRow sorts one thread's events by ts and sums the positive holes.
func threadGapRow(th *threadAgg) ThreadRow {
	type iv struct{ ts, end float64 }
	ivs := make([]iv, len(th.ts))
	for i := range th.ts {
		ivs[i] = iv{ts: th.ts[i], end: th.end[i]}
	}
	sort.Slice(ivs, func(i, j int) bool { return ivs[i].ts < ivs[j].ts })

	var gap, busy, firstTs, lastEnd float64
	if len(ivs) > 0 {
		firstTs = ivs[0].ts
		lastEnd = ivs[0].end
	}
	for i := range ivs {
		busy += math.Max(0, ivs[i].end-ivs[i].ts)
		if i == 0 {
			continue
		}
		if ivs[i].ts > lastEnd {
			gap += ivs[i].ts - lastEnd
		}
		if ivs[i].end > lastEnd {
			lastEnd = ivs[i].end
		}
	}
	span := lastEnd - firstTs
	idle := 0.0
	if busy+gap > 0 {
		idle = gap / (busy + gap)
	}
	return ThreadRow{
		PID: th.pid, TID: th.tid, Events: th.count,
		BusyNS: busy, BusyMS: busy / 1e6,
		GapNS: gap, GapMS: gap / 1e6,
		SpanNS: span, SpanMS: span / 1e6,
		IdleRatio: idle,
	}
}

// Limit keeps at most n rows in each section (n <= 0 is a no-op).
func (r *Result) Limit(n int) {
	if n <= 0 {
		return
	}
	if len(r.ByName) > n {
		r.ByName = r.ByName[:n]
	}
	if len(r.ByThread) > n {
		r.ByThread = r.ByThread[:n]
	}
}

// WriteText renders the default human table.
func WriteText(w io.Writer, r Result) {
	fmt.Fprintf(w, "trace: %d file(s), events: %d, window: %.6fs", len(r.Files), r.TotalEvents, r.WindowS)
	if r.SkippedRecords > 0 {
		fmt.Fprintf(w, ", skipped: %d metadata/counter records", r.SkippedRecords)
	}
	if r.Tokens > 0 {
		fmt.Fprintf(w, ", tokens: %d", r.Tokens)
	}
	fmt.Fprintln(w)
	for _, f := range r.Files {
		fmt.Fprintf(w, "  %s\n", f)
	}
	if r.Tokens > 0 {
		fmt.Fprintf(w, "\n%-46s %10s %14s %12s %12s %18s %8s\n",
			"NAME", "COUNT", "SUM_DUR(ms)", "PER_SEC", "PER_TOKEN", "SUM_DUR/TOKEN(ms)", "SHARE%")
	} else {
		fmt.Fprintf(w, "\n%-46s %10s %14s %12s %8s\n",
			"NAME", "COUNT", "SUM_DUR(ms)", "PER_SEC", "SHARE%")
	}
	for _, row := range r.ByName {
		name := row.Name
		if len(name) > 46 {
			name = name[:46]
		}
		if r.Tokens > 0 {
			fmt.Fprintf(w, "%-46s %10d %14.3f %12.2f %12.2f %18.3f %8.2f\n",
				name, row.Count, row.SumDurMS, row.PerSecond, row.PerToken,
				row.SumDurPerTokenNS/1e6, row.SharePct)
		} else {
			fmt.Fprintf(w, "%-46s %10d %14.3f %12.2f %8.2f\n",
				name, row.Count, row.SumDurMS, row.PerSecond, row.SharePct)
		}
	}

	fmt.Fprintf(w, "\n%-8s %8s %10s %12s %12s %12s %8s\n",
		"PID", "TID", "EVENTS", "BUSY(ms)", "GAP(ms)", "SPAN(ms)", "IDLE%")
	for _, row := range r.ByThread {
		fmt.Fprintf(w, "%-8d %8d %10d %12.3f %12.3f %12.3f %8.2f\n",
			row.PID, row.TID, row.Events, row.BusyMS, row.GapMS, row.SpanMS, row.IdleRatio*100)
	}
}

// DurUnitNS is the multiplier applied to the trace's "dur" values to convert
// them to nanoseconds. msprof writes task durations in microseconds while its
// timestamps are in nanoseconds, so callers that know the unit can correct it;
// the default assumes the trace is already in nanoseconds.
var DurUnitNS = 1.0

// SetDurUnit sets the multiplier used for "dur" values ("ns" or "us").
func SetDurUnit(unit string) error {
	switch strings.ToLower(strings.TrimSpace(unit)) {
	case "", "ns", "nanosecond", "nanoseconds":
		DurUnitNS = 1
	case "us", "µs", "microsecond", "microseconds":
		DurUnitNS = 1e3
	case "ms", "millisecond", "milliseconds":
		DurUnitNS = 1e6
	default:
		return fmt.Errorf("unsupported dur unit %q (want ns, us or ms)", unit)
	}
	return nil
}
