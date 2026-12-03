//go:build linux

package probes

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"cann-ebpf/internal/contextfeed"
	"cann-ebpf/internal/device"
	"cann-ebpf/internal/discovery"
	"cann-ebpf/internal/elfutil"
	"cann-ebpf/internal/hardware"
	"cann-ebpf/internal/metrics"
	"cann-ebpf/internal/runlog"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/link"
	"github.com/cilium/ebpf/ringbuf"
)

func Run(opts Options) (result *Result, retErr error) {
	if err := opts.normalize(); err != nil {
		return nil, err
	}
	// Fail fast on a kernel whose tracepoint layout differs from the one the BPF
	// object was compiled for. Without this the probes load fine and report
	// misaligned fields (see docs/KNOWN-LIMITS.md).
	if err := CheckKernelTracepointLayout(); err != nil {
		return nil, err
	}
	result = &Result{Started: time.Now()}
	runStart := time.Now()
	var captureStart, captureStop time.Time
	defer func() {
		if result == nil || captureStart.IsZero() {
			return
		}
		result.SetupDuration = captureStart.Sub(runStart)
		if !captureStop.IsZero() {
			result.CaptureDuration = captureStop.Sub(captureStart)
			result.TeardownDuration = time.Since(captureStop)
		}
	}()
	functions, warnings := requestedFunctions(opts.Profile)
	result.Warnings = append(result.Warnings, warnings...)
	functions, disabledFunctions := enabledFunctions(opts.Profile, functions)
	if len(disabledFunctions) > 0 {
		result.Warnings = append(result.Warnings, fmt.Sprintf(
			"default-off probe group sync_wait is disabled; not attaching: %s",
			strings.Join(disabledFunctions, ", ")))
	}
	for _, warning := range opts.Metrics.ConfigWarnings {
		if warning = strings.TrimSpace(warning); warning != "" {
			result.Warnings = append(result.Warnings, "metrics: "+warning)
		}
	}
	if len(functions) == 0 {
		return nil, fmt.Errorf("profile selects no supported host probe functions")
	}

	var contextFeed *contextfeed.Feed
	contextClosed := false
	if opts.ContextSocket != "" {
		startOptions, credentials := contextSocketOptions(opts.ProcRoot, opts.PIDs)
		feed, feedWarnings, feedErr := contextfeed.StartWithOptions(opts.ContextSocket, startOptions)
		contextFeed = feed
		result.Warnings = append(result.Warnings, feedWarnings...)
		if feedErr != nil {
			result.Warnings = append(result.Warnings, "context attribution disabled: "+feedErr.Error())
		} else {
			result.Warnings = append(result.Warnings, "context attribution listening on "+opts.ContextSocket)
			if startOptions.Chown {
				result.Warnings = append(result.Warnings, fmt.Sprintf(
					"context socket owner=%d:%d allowed_uids=%v target_credentials=%d",
					startOptions.OwnerUID, startOptions.OwnerGID, startOptions.AllowedUIDs, len(credentials)))
			}
		}
	}
	closeContext := func() {
		if contextFeed == nil || contextClosed {
			return
		}
		contextClosed = true
		_ = contextFeed.Close()
		result.Warnings = append(result.Warnings, contextFeed.Warnings()...)
		result.Context = contextFeed.Snapshot()
	}
	defer closeContext()

	collection, err := loadCollection()
	if err != nil {
		return nil, err
	}
	defer collection.Close()
	// Push this kernel's tracepoint field offsets into the BPF map before the
	// tracepoint programs run; the C side carries no layout assumptions.
	if err := configureTracepointOffsets(collection); err != nil {
		return result, err
	}
	if err := configureProbeMaps(collection, opts.Profile, uint64(opts.MinDuration)); err != nil {
		return result, err
	}
	if err := configureTargetPids(collection, opts.PIDs); err != nil {
		return result, err
	}
	eventsMap, ok := collection.Maps["events"]
	if !ok {
		return result, fmt.Errorf("BPF map events not found")
	}
	reader, err := ringbuf.NewReader(eventsMap)
	if err != nil {
		return result, fmt.Errorf("open ring buffer: %w", err)
	}
	defer reader.Close()

	var writer *runlog.Writer
	if opts.OutputDir != "" {
		writer, err = newRunWriter(opts)
		if err != nil {
			return result, err
		}
		defer func() {
			if writer != nil {
				_ = writer.CloseWithError(retErr)
			}
		}()
		result.JSONLPath = writer.JSONLPath()
		result.ManifestPath = filepath.Join(opts.OutputDir, "manifest.json")
	}
	if opts.OutputDir != "" {
		pidMapPath := filepath.Join(opts.OutputDir, "pidmap.json")
		if _, statErr := os.Stat(pidMapPath); os.IsNotExist(statErr) {
			if artifact, mapErr := device.CapturePIDMaps(opts.PIDs); mapErr != nil {
				result.Warnings = append(result.Warnings, "device pidmap: "+mapErr.Error())
			} else if writeErr := device.WritePIDMap(pidMapPath, artifact); writeErr != nil {
				result.Warnings = append(result.Warnings, "device pidmap write: "+writeErr.Error())
			} else {
				result.DeviceEvidence.PIDMapPath = pidMapPath
			}
		}
	}

	var links []link.Link
	var linkMu sync.Mutex
	closeLinks := func() {
		linkMu.Lock()
		pending := links
		links = nil
		linkMu.Unlock()
		// Uprobes are per-thread: with 10 targets × 37 functions × 2 probes the
		// kernel serializes uretprobe teardown (~50 ms per link on the V4 host),
		// so waiting for all links can take ~40 s. Closing is best-effort with a
		// short bound; the remaining fds are released when the process exits and
		// the post-run residual check verifies no cann_ uprobe is left behind.
		const workers = 16
		sem := make(chan struct{}, workers)
		var wg sync.WaitGroup
		for _, l := range pending {
			wg.Add(1)
			go func(l link.Link) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				_ = l.Close()
			}(l)
		}
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(1 * time.Second):
		}
	}
	defer closeLinks()

	hardwareEnabled, hardwareErr := resolveHardwareMode(opts.Profile, opts.HardwareMode)
	if hardwareErr != nil {
		return result, hardwareErr
	}
	var hardwareCollector *hardware.Collector
	if hardwareEnabled {
		if opts.OutputDir == "" {
			result.Warnings = append(result.Warnings, "hardware sampling skipped: no output directory")
		} else {
			interval := time.Duration(hardwareIntervalSeconds(opts.Profile)) * time.Second
			if opts.HardwareInterval > 0 {
				interval = opts.HardwareInterval
			}
			if interval < 2*time.Second {
				result.Warnings = append(result.Warnings,
					fmt.Sprintf("hardware interval %s is shorter than one npu-smi call (~1.1s); sampling may overlap", interval))
			}
			collector, hwWarnings := hardware.StartWithBackend(opts.Context, filepath.Join(opts.OutputDir, "hardware.jsonl"), interval, opts.HardwareBackend)
			hardwareCollector = collector
			result.Warnings = append(result.Warnings, hwWarnings...)
			defer hardwareCollector.Stop()
		}
	} else {
		result.Hardware = hardware.Result{Enabled: false}
	}

	blockingOffCPU, blockingFutex, blockingErr := resolveBlocking(opts.Profile, opts.Blocking)
	if blockingErr != nil {
		return result, blockingErr
	}
	var blockingResult BlockingResult
	var blockingCollection *ebpf.Collection
	var blockingAttachments []Attachment
	if blockingOffCPU || blockingFutex {
		loaded, loadErr := loadBlockingCollection(collection)
		if loadErr != nil {
			result.Warnings = append(result.Warnings, loadErr.Error())
			blockingResult = BlockingResult{
				Mode: string(opts.Blocking), OffCPU: false, Futex: false,
				Warnings: []string{loadErr.Error()},
			}
		} else {
			blockingCollection = loaded
			defer func() {
				if blockingCollection != nil {
					blockingCollection.Close()
				}
			}()
			// The blocking collection has its own instance of tp_offsets_map.
			if err := configureTracepointOffsets(blockingCollection); err != nil {
				result.Warnings = append(result.Warnings, "tracepoint offsets: "+err.Error())
			}
			var blockingWarnings []string
			blockingAttachments, blockingWarnings, blockingResult = attachBlocking(blockingCollection, blockingOffCPU, blockingFutex, &links, &linkMu)
			blockingResult.Mode = string(opts.Blocking)
			result.Warnings = append(result.Warnings, blockingWarnings...)
			if err := configureBlockingMap(collection, blockingResult.OffCPU, blockingResult.Futex); err != nil {
				result.Warnings = append(result.Warnings, "configure blocking map: "+err.Error())
				blockingResult.OffCPU = false
				blockingResult.Futex = false
			}
		}
	} else {
		blockingResult = BlockingResult{Mode: string(opts.Blocking)}
		_ = configureBlockingMap(collection, false, false)
	}
	result.Blocking = blockingResult

	attachments, functionLibraries, attachWarnings := attachTargets(opts, collection, functions, &links, &linkMu)
	result.Attachments = append(attachments, blockingAttachments...)
	result.Warnings = append(result.Warnings, attachWarnings...)
	if len(functionLibraries) == 0 {
		return result, fmt.Errorf("no uprobe could be attached")
	}

	batchLayer, batchWarnings := startPythonBatchLayer(opts.Context, opts)
	result.Warnings = append(result.Warnings, batchWarnings...)

	var spanMu sync.Mutex
	var captured []runlog.Span
	spanLimitReached := false
	sink := func(span runlog.Span) {
		spanMu.Lock()
		defer spanMu.Unlock()
		if len(captured) < opts.MaxSpans {
			captured = append(captured, span)
		} else {
			spanLimitReached = true
		}
	}
	consumeDone := make(chan struct{})
	var consumeErr error
	go func() {
		defer close(consumeDone)
		consumeErr = consumeRing(reader, functionLibraries, writer, sink, contextFeed)
	}()

	runCtx, cancel := context.WithCancel(opts.Context)
	defer cancel()
	captureStart = time.Now()
	var metricsCancel context.CancelFunc
	var metricsDone chan struct{}
	var metricsRun metrics.Result
	var metricsRunErr error
	if opts.Metrics.Enabled && opts.OutputDir != "" && len(opts.Metrics.Sources) > 0 {
		result.Metrics.Enabled = true
		metricsCtx, cancelMetrics := context.WithCancel(opts.Context)
		metricsCancel = cancelMetrics
		metricsDone = make(chan struct{})
		interval := opts.Metrics.Interval
		if interval <= 0 {
			interval = time.Second
		}
		go func() {
			defer close(metricsDone)
			metricsRun, metricsRunErr = metrics.Run(metricsCtx, metrics.Options{
				OutDir: opts.OutputDir, Interval: interval, Duration: opts.Duration,
				Sources: opts.Metrics.Sources, ToolVersion: opts.ToolVersion,
			})
		}()
	}
	if opts.OnCaptureStart != nil {
		opts.OnCaptureStart()
	}
	timer := time.NewTimer(opts.Duration)
	defer timer.Stop()
	var runErr error
	select {
	case <-timer.C:
	case <-runCtx.Done():
		if !errors.Is(runCtx.Err(), context.Canceled) {
			runErr = runCtx.Err()
		}
	}
	// The capture window ends here; teardown (closing hundreds of uprobe links,
	// batch collection, summary) can take much longer and must not be counted
	// as capture time or as hardware samples.
	captureStop = time.Now()
	if opts.OnCaptureStop != nil {
		opts.OnCaptureStop()
	}
	if metricsDone != nil {
		metricsStopTimedOut := false
		if runErr != nil {
			metricsCancel()
		}
		select {
		case <-metricsDone:
		case <-time.After(10 * time.Second):
			metricsStopTimedOut = true
			metricsCancel()
			<-metricsDone
		}
		metricsCancel()
		result.Metrics = compactMetricsResult(metricsRun, metricsRunErr, opts.Metrics.Sources)
		if metricsStopTimedOut {
			result.Warnings = append(result.Warnings,
				"metrics sampling did not stop within 10s after capture_stop; it was canceled")
		}
		for _, warning := range result.Metrics.Warnings {
			result.Warnings = append(result.Warnings, "metrics: "+warning)
		}
		if result.Metrics.Error != "" {
			result.Warnings = append(result.Warnings, "metrics sampling: "+result.Metrics.Error)
		}
	}
	if hardwareCollector != nil {
		result.Hardware = hardwareCollector.Stop()
		result.Warnings = append(result.Warnings, result.Hardware.Warnings...)
		if result.Hardware.Samples > 0 && writer != nil {
			path := filepath.Join(opts.OutputDir, "hardware.jsonl")
			if artifactErr := writer.AddArtifact(path, "hardware_samples"); artifactErr != nil {
				result.Warnings = append(result.Warnings, "seal hardware samples: "+artifactErr.Error())
			}
		}
	}

	if opts.DeviceJSONL != "" {
		result.DeviceEvidence = importDeviceEvidence(opts.OutputDir, opts.DeviceJSONL, opts.PIDs)
		result.Warnings = append(result.Warnings, result.DeviceEvidence.Warnings...)
	}
	if writer != nil {
		for _, artifact := range []struct{ kind, path string }{
			{"metrics_jsonl", result.Metrics.MetricsPath},
			{"metrics_meta", result.Metrics.MetaPath},
		} {
			if artifact.path == "" {
				continue
			}
			if _, statErr := os.Stat(artifact.path); statErr != nil {
				result.Warnings = append(result.Warnings,
					fmt.Sprintf("seal %s %s: %v", artifact.kind, artifact.path, statErr))
				continue
			}
			if err := writer.AddArtifact(artifact.path, artifact.kind); err != nil {
				result.Warnings = append(result.Warnings,
					fmt.Sprintf("seal %s %s: %v", artifact.kind, artifact.path, err))
			}
		}
		artifacts := []struct{ kind, path string }{
			{"device_jsonl", result.DeviceEvidence.DevicePath},
			{"device_meta", result.DeviceEvidence.MetaPath},
			{"pidmap", result.DeviceEvidence.PIDMapPath},
		}
		if artifacts[2].path == "" {
			pidMapPath := filepath.Join(opts.OutputDir, "pidmap.json")
			if _, err := os.Stat(pidMapPath); err == nil {
				artifacts[2].path = pidMapPath
			}
		}
		for _, artifact := range artifacts {
			if artifact.path == "" {
				continue
			}
			if err := writer.AddArtifact(artifact.path, artifact.kind); err != nil {
				result.Warnings = append(result.Warnings,
					fmt.Sprintf("seal %s %s: %v", artifact.kind, artifact.path, err))
			}
		}
	}

	closeLinksStart := time.Now()
	closeLinks()
	result.CloseLinksDuration = time.Since(closeLinksStart)
	if blockingCollection != nil {
		blockingCollection.Close()
		blockingCollection = nil
	}
	_ = reader.Flush()
	batchStart := time.Now()
	batchCaptures, batchWarnings := batchLayer.Collect(10 * time.Second)
	result.BatchCollectDuration = time.Since(batchStart)
	result.Warnings = append(result.Warnings, batchWarnings...)
	for _, capture := range batchCaptures {
		if opts.OutputDir != "" && len(capture.ReportJSON) > 0 {
			path := filepath.Join(opts.OutputDir, fmt.Sprintf("python-batch-%d.json", capture.PID))
			if writeErr := os.WriteFile(path, capture.ReportJSON, 0o600); writeErr != nil {
				result.Warnings = append(result.Warnings,
					fmt.Sprintf("write python batch report %s: %v", path, writeErr))
			} else if writer != nil {
				if artifactErr := writer.AddArtifact(path, "python_batch_report"); artifactErr != nil {
					result.Warnings = append(result.Warnings,
						fmt.Sprintf("seal python batch report %s: %v", path, artifactErr))
				}
			}
		}
		for _, span := range capture.Spans {
			if writer != nil {
				if writeErr := writer.WriteSpan(span); writeErr != nil {
					result.Warnings = append(result.Warnings,
						fmt.Sprintf("write python batch span pid %d: %v", capture.PID, writeErr))
					continue
				}
			}
			sink(span)
		}
		result.PythonBatch = append(result.PythonBatch, capture)
	}
	consumeStart := time.Now()
	select {
	case <-consumeDone:
	case <-time.After(3 * time.Second):
		_ = reader.Close()
		<-consumeDone
	}
	result.ConsumeWaitDuration = time.Since(consumeStart)
	spanMu.Lock()
	result.Spans = append([]runlog.Span(nil), captured...)
	limitReached := spanLimitReached
	spanMu.Unlock()
	if limitReached {
		result.Warnings = append(result.Warnings, fmt.Sprintf(
			"in-memory span buffer reached max_spans=%d; JSONL remains complete and summary is derived from JSONL", opts.MaxSpans))
	}
	closeContext()
	if consumeErr != nil && runErr == nil {
		runErr = consumeErr
	}
	// Per-function counters answer "how many calls happened", which sampled
	// spans cannot. Written next to the run so analyses can use true counts.
	if bySlot, byErr := probeStatsBySlot(collection); byErr == nil && opts.OutputDir != "" {
		writeProbeStatsFile(opts.OutputDir, bySlot, functions)
	} else if byErr != nil {
		result.Warnings = append(result.Warnings, "read probe stats per function: "+byErr.Error())
	}
	if stats, statsErr := readProbeStats(collection); statsErr == nil {
		result.Stats = stats
		if writer != nil {
			_ = writer.AddDropped(stats.RingbufLost)
		}
	} else {
		result.Warnings = append(result.Warnings, "read probe stats: "+statsErr.Error())
	}
	result.Ended = time.Now()
	if runErr != nil {
		result.Warnings = append(result.Warnings, runErr.Error())
	}
	if writer != nil {
		if opts.OutputDir != "" {
			result.SummaryPath = filepath.Join(opts.OutputDir, "summary.json")
		}
		for _, warning := range result.Warnings {
			_ = writer.AddWarning(warning)
		}
		writerStart := time.Now()
		closeErr := writer.CloseWithError(runErr)
		result.WriterCloseDuration = time.Since(writerStart)
		result.EventCount = writer.SnapshotManifest().EventCount
		writer = nil
		if closeErr != nil {
			result.Warnings = append(result.Warnings, "close output: "+closeErr.Error())
		}
	}
	if opts.OutputDir != "" {
		summaryStart := time.Now()
		if summary, summaryErr := runlog.BuildSummaryFromFile(result.JSONLPath); summaryErr == nil {
			if summaryErr = summary.WriteJSON(filepath.Join(opts.OutputDir, "summary.json")); summaryErr == nil {
				summaryErr = summary.WriteMarkdown(filepath.Join(opts.OutputDir, "summary.md"))
			}
			if summaryErr != nil {
				result.Warnings = append(result.Warnings, "write summary: "+summaryErr.Error())
			}
		} else {
			result.Warnings = append(result.Warnings, "build summary: "+summaryErr.Error())
		}
		result.SummaryDuration = time.Since(summaryStart)
	}
	return result, nil
}

func attachTargets(opts Options, collection *ebpf.Collection, functions []Function, links *[]link.Link, linkMu *sync.Mutex) ([]Attachment, map[string]string, []string) {
	byName := make(map[string]Function, len(functions))
	names := make([]string, 0, len(functions))
	for _, fn := range functions {
		byName[fn.Name] = fn
		names = append(names, fn.Name)
	}
	var attachments []Attachment
	var warnings []string
	functionLibraries := map[string]string{}
	attachedPairs := map[string]struct{}{}
	type cachedLibrary struct {
		executable *link.Executable
		symbols    []elfutil.Symbol
		warnings   []string
		err        error
	}
	libraryCache := map[string]*cachedLibrary{}
	var globs []string
	if opts.Profile != nil {
		globs = opts.Profile.Spec.Cann.LibraryGlobs
	}

	// Collect unique libraries across all target processes. Uprobes are then
	// attached once per library symbol (system-wide) and filtered in BPF by
	// target_pids; this makes teardown cost independent of target count.
	seenLibrary := map[string]struct{}{}
	var libraryPaths []string
	for _, pid := range opts.PIDs {
		proc, err := discovery.ReadProcess(opts.ProcRoot, pid)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("pid %d: %v", pid, err))
			continue
		}
		libraries := discovery.FindLibraries(proc, globs)
		if len(libraries) == 0 {
			warnings = append(warnings, fmt.Sprintf("pid %d: no CANN library matched library_globs", pid))
			continue
		}
		for _, library := range libraries {
			if library.RealPath == "" || library.Note != "" && strings.Contains(library.Note, "no such file") {
				warnings = append(warnings, fmt.Sprintf("pid %d library %s: %s", pid, library.Path, library.Note))
				continue
			}
			if _, ok := seenLibrary[library.RealPath]; ok {
				continue
			}
			seenLibrary[library.RealPath] = struct{}{}
			libraryPaths = append(libraryPaths, library.RealPath)
		}
	}
	sort.Strings(libraryPaths)

	attachedFunctions := map[string]struct{}{}
	for _, path := range libraryPaths {
		cached := libraryCache[path]
		if cached == nil {
			cached = &cachedLibrary{}
			cached.symbols, cached.warnings, cached.err = elfutil.Resolve(path, names)
			if cached.err == nil {
				cached.executable, cached.err = link.OpenExecutable(path)
			}
			libraryCache[path] = cached
		}
		for _, warning := range cached.warnings {
			if !strings.Contains(warning, "not found") {
				warnings = append(warnings, fmt.Sprintf("library %s: %s", path, warning))
			}
		}
		cached.warnings = nil
		if cached.err != nil {
			warnings = append(warnings, fmt.Sprintf("library %s: %v", path, cached.err))
			continue
		}
		for _, symbol := range cached.symbols {
			if !symbol.Found || symbol.Error != "" {
				continue
			}
			fn, ok := byName[symbol.Wanted]
			if !ok {
				continue
			}
			// A function may be exported by several CANN libraries: 9.2 ships
			// the real aclrt* implementations in libacl_rt.so while
			// libascendcl.so re-exports the same names. Attaching only the
			// first match silently produced zero hits when the process called
			// the other copy, so every exporter is probed.
			pairKey := fn.Name + "|" + path
			if _, done := attachedPairs[pairKey]; done {
				continue
			}
			entryName, exitName := programNames(fn)
			entryProgram := collection.Programs[entryName]
			exitProgram := collection.Programs[exitName]
			attachment := Attachment{
				PID: 0, Scope: "system", Library: path, Function: fn.Name,
				Category: fn.Category, Offset: symbol.Offset,
			}
			if entryProgram == nil || exitProgram == nil {
				attachment.Error = "compiled probe program missing"
				attachments = append(attachments, attachment)
				continue
			}
			symbolName := strings.SplitN(symbol.Name, "@", 2)[0]
			// PID 0 = system-wide; target_pids in BPF limits it to our workers.
			uprobeOpts := &link.UprobeOptions{Address: symbol.Offset}
			entry, upErr := cached.executable.Uprobe(symbolName, entryProgram, uprobeOpts)
			if upErr != nil {
				attachment.Error = upErr.Error()
				attachments = append(attachments, attachment)
				continue
			}
			exit, retErr := cached.executable.Uretprobe(symbolName, exitProgram, uprobeOpts)
			if retErr != nil {
				_ = entry.Close()
				attachment.Error = retErr.Error()
				attachments = append(attachments, attachment)
				continue
			}
			linkMu.Lock()
			*links = append(*links, entry, exit)
			linkMu.Unlock()
			attachment.Entry, attachment.Exit = true, true
			attachedPairs[pairKey] = struct{}{}
			attachedFunctions[fn.Name] = struct{}{}
			if previous, seen := functionLibraries[fn.Name]; seen && previous != path {
				warnings = append(warnings, fmt.Sprintf(
					"%s is exported by multiple libraries (%s, %s); all are probed",
					fn.Name, previous, path))
			} else if !seen {
				functionLibraries[fn.Name] = path
			}
			attachments = append(attachments, attachment)
		}
	}
	var missing []string
	for _, fn := range functions {
		if _, ok := attachedFunctions[fn.Name]; !ok {
			missing = append(missing, fn.Name)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		warnings = append(warnings, fmt.Sprintf(
			"attached %d/%d requested functions; no exported symbol for: %s",
			len(attachedFunctions), len(functions), strings.Join(missing, ", ")))
	}
	sort.Slice(attachments, func(i, j int) bool {
		if attachments[i].Function == attachments[j].Function {
			return attachments[i].Library < attachments[j].Library
		}
		return attachments[i].Function < attachments[j].Function
	})
	return attachments, functionLibraries, warnings
}

func consumeRing(reader *ringbuf.Reader, functionLibraries map[string]string, writer *runlog.Writer, sink func(runlog.Span), contextFeed *contextfeed.Feed) error {
	// Flush periodically, like the metrics and hardware collectors already do.
	// Writer.Flush is what updates manifest.json's event count and fsyncs the
	// segment, so without it a long capture reports zero events for its whole
	// duration and a hard kill loses everything still in the 128 KB buffer.
	lastFlush := time.Now()
	const flushInterval = 2 * time.Second
	for {
		if writer != nil && time.Since(lastFlush) >= flushInterval {
			if err := writer.Flush(); err != nil {
				return err
			}
			lastFlush = time.Now()
		}
		reader.SetDeadline(time.Now().Add(250 * time.Millisecond))
		record, err := reader.Read()
		if err != nil {
			switch {
			case errors.Is(err, os.ErrDeadlineExceeded):
				continue
			case errors.Is(err, ringbuf.ErrFlushed), errors.Is(err, ringbuf.ErrClosed):
				return nil
			default:
				return err
			}
		}
		event, err := decodeSpanEvent(record.RawSample)
		if err != nil {
			return err
		}
		fn, ok := functionByID(event.Function)
		if !ok {
			continue
		}
		span := runlog.Span{
			TsNS:       int64(event.StartNS),
			StartNS:    int64(event.StartNS),
			EndNS:      int64(event.StartNS + event.DurNS),
			PID:        int(event.PID),
			TID:        int(event.TID),
			TGID:       int(event.PID),
			Function:   fn.Name,
			APIName:    fn.Name,
			Library:    functionLibraries[fn.Name],
			Category:   fn.Category,
			DurationNS: int64(event.DurNS),
			Phase:      "host",
		}
		applyBlockingSample(&span, event)
		applyMemcpySample(&span, event)
		if contextFeed != nil {
			span = contextFeed.Enrich(span)
		} else {
			span.Attribution = &runlog.Attribution{
				Level: "thread", Source: "ebpf_tid", Confidence: 0.3,
				Verdict: "no_plugin_context",
			}
		}
		if writer != nil {
			if err := writer.WriteSpan(span); err != nil {
				return err
			}
		}
		sink(span)
	}
}

func newRunWriter(opts Options) (*runlog.Writer, error) {
	runID := opts.ProfileName + "-" + time.Now().UTC().Format("20060102T150405.000000000Z")
	var libraryRefs []runlog.LibraryRef
	seen := map[string]struct{}{}
	var globs []string
	if opts.Profile != nil {
		globs = opts.Profile.Spec.Cann.LibraryGlobs
	}
	for _, pid := range opts.PIDs {
		proc, err := discovery.ReadProcess(opts.ProcRoot, pid)
		if err != nil {
			continue
		}
		for _, library := range discovery.FindLibraries(proc, globs) {
			if library.RealPath == "" {
				continue
			}
			if _, ok := seen[library.RealPath]; ok {
				continue
			}
			seen[library.RealPath] = struct{}{}
			mtime := library.ModTime
			libraryRefs = append(libraryRefs, runlog.LibraryRef{
				Path: library.RealPath, Inode: library.Inode, Size: library.Size, MTime: &mtime,
			})
		}
	}
	host, _ := os.Hostname()
	kernel, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	return runlog.NewWriter(runlog.WriterOptions{
		Dir: opts.OutputDir, RunID: runID, Profile: opts.ProfileName,
		ToolVersion: opts.ToolVersion, TargetPIDs: opts.PIDs, Libraries: libraryRefs,
		Host: host, Kernel: strings.TrimSpace(string(kernel)), StartedAt: time.Now(),
	})
}
