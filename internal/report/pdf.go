package report

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// PDF export.
//
// A PDF is the same HTML printed by a browser; there is no second renderer and
// no layout to maintain. Reuse the browser discovery from images.go, and treat a
// missing browser the same way: degrade with a reason, never fail the export.

// PDFOptions controls print-to-PDF.
type PDFOptions struct {
	// BrowserPath is a Chrome/Chromium/Edge executable. Empty means auto-detect.
	BrowserPath string
	// Timeout bounds the whole print. 0 means 120s.
	Timeout time.Duration
}

// PDFResult reports what happened.
type PDFResult struct {
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	Browser   string `json:"browser,omitempty"`
	Path      string `json:"path,omitempty"`
	Bytes     int64  `json:"bytes,omitempty"`
}

// RenderPDF prints htmlDoc to outPath with a headless browser.
func RenderPDF(htmlDoc []byte, outPath string, opts PDFOptions) (PDFResult, error) {
	browser := FindBrowser(opts.BrowserPath)
	if browser == "" {
		return PDFResult{Reason: "未找到 Chrome/Chromium/Edge，无法生成 PDF（可用 --browser 指定路径）"}, nil
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 120 * time.Second
	}

	outDir := filepath.Dir(outPath)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return PDFResult{Reason: "无法创建输出目录：" + err.Error()}, fmt.Errorf("create pdf output directory: %w", err)
	}
	// Chrome resolves --print-to-pdf and --user-data-dir against its own working
	// directory; relative paths make it abort before writing anything.
	if abs, err := filepath.Abs(outPath); err == nil {
		outPath = abs
		outDir = filepath.Dir(abs)
	}

	doc, err := os.CreateTemp(outDir, "print-*.html")
	if err != nil {
		return PDFResult{Reason: "无法创建临时 HTML：" + err.Error()}, fmt.Errorf("create temporary print html: %w", err)
	}
	tmpHTML := doc.Name()
	defer os.Remove(tmpHTML)
	if _, err := doc.Write(htmlDoc); err != nil {
		doc.Close()
		return PDFResult{Reason: "无法写入临时 HTML：" + err.Error()}, fmt.Errorf("write temporary print html: %w", err)
	}
	if err := doc.Close(); err != nil {
		return PDFResult{Reason: "无法关闭临时 HTML：" + err.Error()}, fmt.Errorf("close temporary print html: %w", err)
	}

	profileDir, profileErr := os.MkdirTemp("", "cann-ebpf-print-*")
	if profileErr != nil {
		fallback := filepath.Join(outDir, ".print-profile")
		if err := os.MkdirAll(fallback, 0o755); err == nil {
			profileDir, profileErr = fallback, nil
		}
	}
	if profileErr == nil {
		defer os.RemoveAll(profileDir)
	}

	_ = os.Remove(outPath)
	// Printing several documents back to back occasionally loses a race inside
	// the browser and writes nothing. One retry with a fresh profile turns a
	// spurious gap into a success; a real failure still reports.
	for attempt := 0; attempt < 2; attempt++ {
		res, done := printOnce(browser, profileDir, profileErr, tmpHTML, outPath, timeout, outDir)
		if done {
			return res, nil
		}
	}
	return PDFResult{Reason: "PDF 生成失败：浏览器连续两次未产出文件"}, nil
}

// printOnce runs one browser print. done=false means "retry is worthwhile".
func printOnce(browser, profileDir string, profileErr error, tmpHTML, outPath string, timeout time.Duration, outDir string) (PDFResult, bool) {
	args := []string{
		"--headless=new",
		"--disable-gpu",
		"--no-sandbox",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-breakpad",
		"--no-pdf-header-footer",
		"--print-to-pdf=" + outPath,
		"--virtual-time-budget=15000",
	}
	if profileErr == nil {
		args = append(args, "--user-data-dir="+profileDir)
	}
	args = append(args, fileURL(tmpHTML))

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, browser, args...)

	// Capture output through files: pipe creation can be denied in sandboxes and
	// Chrome reacts to that by aborting.
	logDir := filepath.Join(outDir, "logs")
	_ = os.MkdirAll(logDir, 0o755)
	stdoutPath := filepath.Join(logDir, "print-stdout.log")
	stderrPath := filepath.Join(logDir, "print-stderr.log")
	fo, foErr := os.Create(stdoutPath)
	fe, feErr := os.Create(stderrPath)
	if foErr == nil && feErr == nil {
		cmd.Stdout = fo
		cmd.Stderr = fe
	}
	runErr := cmd.Run()
	if fo != nil {
		_ = fo.Close()
	}
	if fe != nil {
		_ = fe.Close()
	}

	info, statErr := os.Stat(outPath)
	// A written, non-empty PDF is success even when the browser exits non-zero
	// (crashpad and update-check failures are common and harmless).
	if statErr == nil && info.Size() > 0 {
		return PDFResult{Available: true, Browser: browser, Path: outPath, Bytes: info.Size()}, true
	}

	detail := ""
	if b, err := os.ReadFile(stderrPath); err == nil {
		detail = truncateRunes(strings.TrimSpace(string(b)), 300)
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return PDFResult{Reason: "生成 PDF 超时（" + strconv.Itoa(int(timeout.Seconds())) + "s）"}, true
	}
	if detail == "" && runErr != nil {
		detail = runErr.Error()
	}
	if detail == "" {
		detail = "浏览器未生成 PDF"
	}
	return PDFResult{Reason: "PDF 生成失败：" + detail}, false
}
