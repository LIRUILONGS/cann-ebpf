package report

// Chart-to-image export.
//
// The Markdown report is text-only by design, so a reader who wants the charts
// in a Markdown viewer (GitHub, VS Code preview, an IM client) needs them as
// image files next to the .md. The charts live in the HTML report as canvas, so
// the only faithful conversion is to render that HTML in a browser and
// screenshot each chart card. This file owns that pipeline; it must degrade to
// "images unavailable, here is why" when no browser is installed, never fail
// the whole export.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// ImageOptions controls chart image generation.
type ImageOptions struct {
	// BrowserPath is a Chrome/Chromium/Edge executable. Empty means search the
	// usual locations and PATH.
	BrowserPath string
	// Width is the viewport width in CSS pixels; 0 means 1440.
	Width int
	// Format is "png" (default) or "jpeg".
	Format string
	// Scale is the device scale factor; 0 means 1.
	Scale float64
	// Name is the output file stem, e.g. "device". Defaults to "report".
	Name string
	// Height is the viewport height in CSS pixels before scrolling; 0 means 2400.
	Height int
}

// ChartImage is one rendered chart.
type ChartImage struct {
	Name  string `json:"name"` // file name, e.g. "device-hbm.png"
	Path  string `json:"path"` // absolute or export-relative path
	Bytes int    `json:"bytes"`
}

// ImageResult reports what was rendered and what could not be.
type ImageResult struct {
	Available bool         `json:"available"`
	Reason    string       `json:"reason,omitempty"`
	Browser   string       `json:"browser,omitempty"`
	Images    []ChartImage `json:"images,omitempty"`
}

const (
	defaultImageWidth  = 1440
	defaultImageHeight = 2400
	defaultImageName   = "report"
	// imageRenderTimeout bounds one browser run: a hung browser (or a page that
	// never reaches its virtual-time budget) must not hang the whole export.
	imageRenderTimeout = 120 * time.Second
	// noBrowserReason surfaces verbatim in reports, so it must stay actionable
	// in the user's language.
	noBrowserReason = "未找到 Chrome/Chromium/Edge，无法把图表渲染成图片（可用 --browser 指定路径）"
)

// FindBrowser locates a headless-capable browser. It returns "" when none is
// installed; callers must treat that as "images unavailable", not as an error.
//
// An explicit path wins when it exists. Otherwise the well-known install
// locations are probed first, then the executables that distributions put on
// PATH. The first hit is returned, and "" means nothing is installed.
func FindBrowser(explicit string) string {
	if explicit != "" && isRegularFile(explicit) {
		return explicit
	}
	for _, candidate := range browserInstallPaths() {
		if isRegularFile(candidate) {
			return candidate
		}
	}
	for _, name := range browserSearchNames() {
		if path, err := exec.LookPath(name); err == nil && isRegularFile(path) {
			return path
		}
	}
	return ""
}

// browserSearchNames lists executable names to resolve through PATH, in the
// order we prefer them. Linux distributions use several spellings for the same
// product; Windows ships the executables in Program Files, so those are found
// by browserInstallPaths instead.
func browserSearchNames() []string {
	switch runtime.GOOS {
	case "windows":
		return []string{"chrome.exe", "msedge.exe"}
	case "darwin":
		return []string{"google-chrome", "chromium", "microsoft-edge"}
	default:
		return []string{
			"google-chrome",
			"google-chrome-stable",
			"chromium",
			"chromium-browser",
			"microsoft-edge",
		}
	}
}

// browserInstallPaths lists absolute install locations, in priority order.
// Windows paths follow the documented Program Files order (Chrome first, Edge
// second); per-user installs follow because Chrome and Edge both offer them.
// POSIX installs are probed under the directory tree that packages and snaps
// use, mirroring the PATH names above.
func browserInstallPaths() []string {
	if runtime.GOOS == "windows" {
		programFiles := os.Getenv("ProgramFiles")
		programFilesX86 := os.Getenv("ProgramFiles(x86)")
		localAppData := os.Getenv("LOCALAPPDATA")
		return []string{
			joinIfRooted(programFiles, `Google\Chrome\Application\chrome.exe`),
			joinIfRooted(programFilesX86, `Google\Chrome\Application\chrome.exe`),
			joinIfRooted(programFilesX86, `Microsoft\Edge\Application\msedge.exe`),
			joinIfRooted(programFiles, `Microsoft\Edge\Application\msedge.exe`),
			joinIfRooted(localAppData, `Google\Chrome\Application\chrome.exe`),
			joinIfRooted(localAppData, `Microsoft\Edge\Application\msedge.exe`),
		}
	}
	var paths []string
	for _, dir := range []string{"/usr/bin", "/usr/local/bin", "/snap/bin", "/opt/google/chrome", "/opt/microsoft/msedge"} {
		for _, name := range []string{
			"google-chrome",
			"google-chrome-stable",
			"chromium",
			"chromium-browser",
			"microsoft-edge",
			"chrome",
			"msedge",
		} {
			paths = append(paths, filepath.Join(dir, name))
		}
	}
	return paths
}

// joinIfRooted joins a location under root, returning "" when root is unset so
// the caller can skip it while keeping the priority order intact.
func joinIfRooted(root, relative string) string {
	if strings.TrimSpace(root) == "" {
		return ""
	}
	return filepath.Join(root, relative)
}

// isRegularFile reports whether path names an existing non-directory.
func isRegularFile(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// RenderChartImages renders one exported document to a single full-page image in
// outDir. One image per category is deliberate: the Markdown report embeds it as
// an overview, while the per-chart detail stays in the HTML.
// When no browser is available it returns Available=false with a reason instead
// of an error.
func RenderChartImages(htmlDoc []byte, outDir string, opts ImageOptions) (ImageResult, error) {
	opts = normalizeImageOptions(opts)

	browser := FindBrowser(opts.BrowserPath)
	if browser == "" {
		// The target NPU host commonly has no browser at all: this is an
		// expected degradation, not a failure.
		return ImageResult{Available: false, Reason: noBrowserReason}, nil
	}
	if strings.TrimSpace(outDir) == "" {
		return ImageResult{Available: false, Reason: "图片输出目录为空"}, fmt.Errorf("report: image output directory is empty")
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return ImageResult{Available: false, Reason: "无法创建图片输出目录：" + err.Error()}, fmt.Errorf("create image output directory: %w", err)
	}
	// Chrome resolves --screenshot and --user-data-dir against its own working
	// directory; a relative path makes it abort with STATUS_BREAKPOINT
	// (0x80000003) before it writes anything. Always hand it absolute paths.
	if abs, absErr := filepath.Abs(outDir); absErr == nil {
		outDir = abs
	}

	// The document is written inside outDir because the browser loads it from
	// the filesystem; the deferred remove guarantees a failed render leaves no
	// render-*.html debris behind.
	doc, err := os.CreateTemp(outDir, "render-*.html")
	if err != nil {
		return ImageResult{Available: false, Reason: "无法创建临时 HTML 文件：" + err.Error()}, fmt.Errorf("create temporary report html: %w", err)
	}
	tmpHTML := doc.Name()
	defer os.Remove(tmpHTML)
	if _, err := doc.Write(htmlDoc); err != nil {
		doc.Close()
		return ImageResult{Available: false, Reason: "无法写入临时 HTML 文件：" + err.Error()}, fmt.Errorf("write temporary report html: %w", err)
	}
	if err := doc.Close(); err != nil {
		return ImageResult{Available: false, Reason: "无法写入临时 HTML 文件：" + err.Error()}, fmt.Errorf("close temporary report html: %w", err)
	}

	outPath := filepath.Join(outDir, opts.Name+"."+opts.Format)

	// A throwaway profile keeps this run independent of a Chrome/Edge instance
	// the user already has open: with the default profile Chrome can hand the
	// command to the running instance and exit without writing a screenshot.
	// It lives in the system temp dir, never among the caller's report files.
	// headless=new REFUSES to run without a user data dir ("Missing headless user
	// data directory"), so this directory is mandatory, not an optimisation.
	// Prefer the system temp dir, but fall back to the export directory because a
	// sandboxed or read-only TEMP would otherwise disable image export entirely.
	profileDir, profileErr := os.MkdirTemp("", "cann-ebpf-chrome-*")
	if profileErr != nil {
		fallback := filepath.Join(outDir, ".browser-profile")
		if err := os.MkdirAll(fallback, 0o755); err == nil {
			profileDir, profileErr = fallback, nil
		}
	}
	if profileErr == nil {
		defer os.RemoveAll(profileDir)
	}

	ctx, cancel := context.WithTimeout(context.Background(), imageRenderTimeout)
	defer cancel()

	args := []string{
		"--headless=new",
		"--disable-gpu",
		"--no-sandbox",
		"--hide-scrollbars",
		"--no-first-run",
		"--no-default-browser-check",
		// Crashpad writes settings.dat under the *real* per-user profile on
		// Windows even when --user-data-dir is set, and fails with access denied
		// when a normal browser already holds it. Disabling the crash reporter
		// plus the throwaway profile below keeps the run independent.
		"--disable-breakpad",
		"--force-device-scale-factor=" + strconv.FormatFloat(opts.Scale, 'f', -1, 64),
		"--window-size=" + strconv.Itoa(opts.Width) + "," + strconv.Itoa(opts.Height),
		"--virtual-time-budget=15000",
		"--screenshot=" + outPath,
	}

	// headless=new requires --user-data-dir; crash dumps go next to the profile so
	// nothing is written into the user's real Chrome profile.
	//
	// Crashpad still resolves its settings file from LOCALAPPDATA regardless of
	// --user-data-dir, and fails with access denied while a normal browser holds
	// it. Redirecting only the Windows per-user directories (not HOME/USERPROFILE,
	// which made Chrome abort with 0x80000003) keeps the run isolated.
	var childEnv []string
	logDir := outDir
	if profileErr == nil {
		localAppData := filepath.Join(profileDir, "LocalAppData")
		appData := filepath.Join(profileDir, "AppData")
		tmpDir := filepath.Join(profileDir, "tmp")
		for _, sub := range []string{"crash", localAppData, appData, tmpDir} {
			_ = os.MkdirAll(sub, 0o755)
		}
		args = append(args,
			"--user-data-dir="+profileDir,
			"--crash-dumps-dir="+filepath.Join(profileDir, "crash"),
		)
		logDir = filepath.Join(outDir, "logs")
		_ = os.MkdirAll(logDir, 0o755)
		childEnv = imageChildEnv(os.Environ(), map[string]string{
			"LOCALAPPDATA": localAppData,
			"APPDATA":      appData,
			"TEMP":         tmpDir,
			"TMP":          tmpDir,
		})
	}
	args = append(args, fileURL(tmpHTML))

	cmd := exec.CommandContext(ctx, browser, args...)
	if childEnv != nil {
		cmd.Env = childEnv
	}
	// Capture the browser output through FILES, not pipes. In sandboxed
	// environments pipe creation can be denied, and Chrome reacts to that by
	// aborting (STATUS_BREAKPOINT) instead of printing an error.
	stdoutPath := filepath.Join(logDir, "browser-stdout.log")
	stderrPath := filepath.Join(logDir, "browser-stderr.log")
	stdoutFile, ferr := os.Create(stdoutPath)
	stderrFile, ferr2 := os.Create(stderrPath)
	if ferr == nil && ferr2 == nil {
		cmd.Stdout = stdoutFile
		cmd.Stderr = stderrFile
	}
	runErr := cmd.Run()
	if stdoutFile != nil {
		_ = stdoutFile.Close()
	}
	if stderrFile != nil {
		_ = stderrFile.Close()
	}
	var stdout, stderr bytes.Buffer
	if b, err := os.ReadFile(stdoutPath); err == nil {
		stdout.Write(b)
	}
	if b, err := os.ReadFile(stderrPath); err == nil {
		stderr.Write(b)
	}

	info, statErr := os.Stat(outPath)
	missing := statErr != nil
	empty := !missing && info.Size() == 0

	// A written, non-empty screenshot is success even when the browser exits
	// non-zero: Chrome returns an error status for benign problems (a crashpad
	// or update-check failure is common on Windows) after the capture finished.
	// Discarding that image was hiding working screenshots.
	if !missing && !empty {
		return ImageResult{
			Available: true,
			Browser:   browser,
			Images: []ChartImage{{
				Name:  filepath.Base(outPath),
				Path:  outPath,
				Bytes: int(info.Size()),
			}},
		}, nil
	}

	if runErr != nil || missing || empty {
		if !missing {
			// Do not leave a truncated or zero-byte image where the Markdown
			// report would link it.
			_ = os.Remove(outPath)
		}
		timedOut := errors.Is(ctx.Err(), context.DeadlineExceeded)
		return ImageResult{
			Available: false,
			Reason:    imageFailureReason(runErr, stderr.String(), stdout.String(), missing, empty, timedOut),
		}, nil
	}

	return ImageResult{
		Available: true,
		Browser:   browser,
		Images: []ChartImage{{
			Name:  filepath.Base(outPath),
			Path:  outPath,
			Bytes: int(info.Size()),
		}},
	}, nil
}

// normalizeImageOptions applies the documented defaults and reduces Name to a
// safe file stem so a caller cannot write outside outDir.
func normalizeImageOptions(opts ImageOptions) ImageOptions {
	if opts.Width <= 0 {
		opts.Width = defaultImageWidth
	}
	if opts.Height <= 0 {
		opts.Height = defaultImageHeight
	}
	if opts.Scale <= 0 {
		opts.Scale = 1
	}
	switch strings.ToLower(strings.TrimSpace(opts.Format)) {
	case "jpg", "jpeg":
		opts.Format = "jpeg"
	default:
		opts.Format = "png"
	}
	if name := imageFileStem(opts.Name); name != "" {
		opts.Name = name
	} else {
		opts.Name = defaultImageName
	}
	return opts
}

// imageFileStem turns arbitrary user input into a bare file stem: no
// directories, no characters that Windows rejects, no trailing dots.
func imageFileStem(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	name = filepath.Base(name)
	name = strings.Map(func(r rune) rune {
		switch r {
		case '<', '>', ':', '"', '/', '\\', '|', '?', '*':
			return '_'
		}
		if r < 0x20 {
			return -1
		}
		return r
	}, name)
	name = strings.Trim(name, " .")
	if name == "" {
		return ""
	}
	return name
}

// imageFailureReason builds the report-facing explanation for a failed render.
// The browser's own diagnostics are the most useful part, so the first lines of
// stderr (or stdout when stderr is silent) are included, bounded to a readable
// length.
func imageFailureReason(runErr error, stderr, stdout string, missing, empty, timedOut bool) string {
	header := "浏览器渲染图表失败"
	if timedOut {
		header = "浏览器渲染图表超时（120 秒）"
	}
	var notes []string
	if timedOut {
		notes = append(notes, "已终止浏览器进程")
	}
	if missing {
		notes = append(notes, "未生成截图文件")
	} else if empty {
		notes = append(notes, "截图文件为空")
	}
	detail := firstNonEmptyLines(stderr, 3)
	if detail == "" {
		detail = firstNonEmptyLines(stdout, 3)
	}
	if detail == "" && runErr != nil {
		detail = runErr.Error()
	}
	detail = truncateRunes(detail, 300)

	reason := header
	if len(notes) > 0 {
		reason += "：" + strings.Join(notes, "，")
	}
	if detail != "" {
		if len(notes) > 0 {
			reason += "；" + detail
		} else {
			reason += "：" + detail
		}
	}
	return reason
}

// firstNonEmptyLines returns up to n trimmed, non-empty lines joined by a space.
func firstNonEmptyLines(text string, n int) string {
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		lines = append(lines, line)
		if len(lines) == n {
			break
		}
	}
	return strings.Join(lines, " ")
}

// truncateRunes shortens text to limit runes, marking the cut with an ellipsis.
func truncateRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
}

// fileURL converts a filesystem path into the file:// URL a browser accepts.
// Windows drive paths become file:///C:/dir/page.html and POSIX paths become
// file:///tmp/page.html; backslashes are normalized and reserved characters are
// percent-encoded, so paths containing spaces work on both platforms.
func fileURL(path string) string {
	p := strings.TrimSpace(path)
	if p == "" {
		return "file:///"
	}
	// Browsers only accept forward slashes. Normalize before testing for an
	// absolute path so the Windows drive check also works off Windows, which is
	// what makes this helper testable on any host.
	p = strings.ReplaceAll(p, `\`, "/")
	if !isAbsolutePath(p) {
		if abs, err := filepath.Abs(p); err == nil {
			p = strings.ReplaceAll(abs, `\`, "/")
		}
	}

	u := url.URL{Scheme: "file"}
	if strings.HasPrefix(p, "//") {
		// UNC path (\\server\share\file): the server belongs in the URL
		// authority, producing file://server/share/file.
		host, rest, _ := strings.Cut(strings.TrimPrefix(p, "//"), "/")
		u.Host = host
		u.Path = "/" + rest
	} else {
		if !strings.HasPrefix(p, "/") {
			p = "/" + p
		}
		u.Path = p
	}
	return u.String()
}

// isAbsolutePath reports whether p is rooted: a leading slash, or a Windows
// drive letter followed by a slash. p is expected to use forward slashes.
func isAbsolutePath(p string) bool {
	if strings.HasPrefix(p, "/") {
		return true
	}
	if len(p) >= 3 && p[1] == ':' && p[2] == '/' {
		c := p[0]
		return ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
	}
	return false
}

// imageChildEnv returns os.Environ with the given keys replaced (not appended),
// so the child sees exactly one value per variable. Duplicate entries in a
// Windows environment block have unspecified precedence.
func imageChildEnv(base []string, override map[string]string) []string {
	lower := make(map[string]string, len(override))
	for k, v := range override {
		lower[strings.ToLower(k)] = v
	}
	out := make([]string, 0, len(base)+len(override))
	for _, kv := range base {
		i := strings.IndexByte(kv, '=')
		if i <= 0 {
			continue
		}
		if _, hit := lower[strings.ToLower(kv[:i])]; hit {
			continue
		}
		out = append(out, kv)
	}
	for k, v := range override {
		out = append(out, k+"="+v)
	}
	return out
}
