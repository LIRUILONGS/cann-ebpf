package report

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestFileURL pins the part of the export most likely to break: turning a local
// path into a file:// URL. Both Windows and POSIX shapes are asserted on every
// host because fileURL normalizes separators before deciding what is absolute.
func TestFileURL(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "windows drive backslashes",
			in:   `C:\Users\lirui\AppData\Local\Temp\render-1.html`,
			want: "file:///C:/Users/lirui/AppData/Local/Temp/render-1.html",
		},
		{
			name: "windows drive forward slashes",
			in:   "C:/tmp/render-1.html",
			want: "file:///C:/tmp/render-1.html",
		},
		{
			name: "windows space is escaped",
			in:   `C:\tmp\my report.html`,
			want: "file:///C:/tmp/my%20report.html",
		},
		{
			name: "posix",
			in:   "/tmp/render-1.html",
			want: "file:///tmp/render-1.html",
		},
		{
			name: "posix space is escaped",
			in:   "/tmp/my report.html",
			want: "file:///tmp/my%20report.html",
		},
		{
			name: "unc share",
			in:   `\\server\share\render-1.html`,
			want: "file://server/share/render-1.html",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := fileURL(tc.in); got != tc.want {
				t.Fatalf("fileURL(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestFileURLRelative makes sure a relative path is anchored to the working
// directory and still uses browser-safe syntax.
func TestFileURLRelative(t *testing.T) {
	got := fileURL("render-1.html")
	if !strings.HasPrefix(got, "file:///") {
		t.Fatalf("fileURL(relative) = %q, want file:/// prefix", got)
	}
	if strings.Contains(got, `\`) {
		t.Fatalf("fileURL(relative) = %q, must not contain backslashes", got)
	}
	if !strings.HasSuffix(got, "/render-1.html") {
		t.Fatalf("fileURL(relative) = %q, want /render-1.html suffix", got)
	}
}

func TestFindBrowserEmpty(t *testing.T) {
	got := FindBrowser("")
	if got == "" {
		// The common case on the target NPU host: no browser, no panic.
		t.Log("no browser installed; FindBrowser(\"\") returned \"\"")
		return
	}
	info, err := os.Stat(got)
	if err != nil {
		t.Fatalf("FindBrowser(\"\") = %q, which does not exist: %v", got, err)
	}
	if info.IsDir() {
		t.Fatalf("FindBrowser(\"\") = %q, which is a directory", got)
	}
}

func TestFindBrowserMissingExplicit(t *testing.T) {
	const missing = `C:\definitely\missing.exe`
	got := FindBrowser(missing)
	if got == missing {
		t.Fatalf("FindBrowser(%q) returned the missing path", missing)
	}
	if got != "" {
		if _, err := os.Stat(got); err != nil {
			t.Fatalf("FindBrowser(%q) = %q, which does not exist: %v", missing, got, err)
		}
	}
}

func TestFindBrowserExplicitWins(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "chrome")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := FindBrowser(fake); got != fake {
		t.Fatalf("FindBrowser(%q) = %q, want the explicit path", fake, got)
	}
	// A directory is not an executable and must never be returned.
	if got := FindBrowser(dir); got == dir {
		t.Fatalf("FindBrowser(%q) returned a directory", dir)
	}
}

func TestNormalizeImageOptions(t *testing.T) {
	got := normalizeImageOptions(ImageOptions{})
	if got.Width != 1440 || got.Height != 2400 || got.Scale != 1 || got.Format != "png" || got.Name != "report" {
		t.Fatalf("defaults = %+v", got)
	}
	got = normalizeImageOptions(ImageOptions{Width: 800, Height: 600, Scale: 2, Format: "JPEG", Name: filepath.Join("..", "evil", "unit")})
	if got.Width != 800 || got.Height != 600 || got.Scale != 2 || got.Format != "jpeg" {
		t.Fatalf("explicit opts = %+v", got)
	}
	if strings.ContainsAny(got.Name, `/\`) || got.Name != "unit" {
		t.Fatalf("name = %q, want a bare stem", got.Name)
	}
	if got := normalizeImageOptions(ImageOptions{Format: "gif", Name: ".."}); got.Format != "png" || got.Name != "report" {
		t.Fatalf("fallback = %+v", got)
	}
}

func TestRenderChartImagesWithoutBrowser(t *testing.T) {
	if FindBrowser("") != "" {
		t.Skip("a browser is installed; the no-browser path is covered by TestRenderChartImagesBrowserFailure")
	}
	outDir := t.TempDir()
	got, err := RenderChartImages([]byte("<!doctype html><html><body>tiny</body></html>"), outDir, ImageOptions{Name: "unit"})
	if err != nil {
		t.Fatalf("RenderChartImages() error = %v, want nil degradation", err)
	}
	if got.Available {
		t.Fatalf("Available = true without a browser: %+v", got)
	}
	if strings.TrimSpace(got.Reason) == "" {
		t.Fatal("Reason is empty when no browser is available")
	}
	if len(got.Images) != 0 {
		t.Fatalf("Images = %+v, want none", got.Images)
	}
	assertNoRenderDebris(t, outDir)
}

// TestRenderChartImagesBrowserFailure exercises the failure path on every
// machine: an existing file that is not a browser must degrade, clean up the
// temporary HTML and leave no image behind.
func TestRenderChartImagesBrowserFailure(t *testing.T) {
	base := t.TempDir()
	fake := filepath.Join(base, "not-a-browser.exe")
	if err := os.WriteFile(fake, []byte("this is not an executable"), 0o644); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(base, "out")
	got, err := RenderChartImages([]byte("<!doctype html><html><body>tiny</body></html>"), outDir, ImageOptions{BrowserPath: fake, Name: "unit"})
	if err != nil {
		t.Fatalf("RenderChartImages() error = %v, want nil degradation", err)
	}
	if got.Available {
		t.Fatalf("Available = true with a bogus browser: %+v", got)
	}
	if strings.TrimSpace(got.Reason) == "" {
		t.Fatal("Reason is empty when the browser fails")
	}
	if len(got.Images) != 0 {
		t.Fatalf("Images = %+v, want none", got.Images)
	}
	assertNoRenderDebris(t, outDir)
}

// TestRenderChartImagesEndToEnd renders a real page when a browser exists; it
// is skipped on the NPU hosts where none is installed.
func TestRenderChartImagesEndToEnd(t *testing.T) {
	browser := FindBrowser("")
	if browser == "" {
		t.Skip("no browser installed; nothing to render with")
	}
	const doc = `<!doctype html>
<html><head><meta charset="utf-8"><style>
html,body{margin:0;background:#0b1020}
canvas{display:block;width:700px;height:520px}
</style></head>
<body><canvas id="c" width="700" height="520"></canvas>
<script>
const ctx = document.getElementById('c').getContext('2d');
for (let i = 0; i < 4000; i++) {
  ctx.fillStyle = 'hsl(' + ((i * 37) % 360) + ',85%,50%)';
  ctx.fillRect((i * 97) % 700, (i * 53) % 520, 14, 14);
}
</script></body></html>`

	outDir := t.TempDir()
	got, err := RenderChartImages([]byte(doc), outDir, ImageOptions{
		BrowserPath: browser,
		Width:       700,
		Height:      520,
		Name:        "unit",
	})
	if err != nil {
		t.Fatalf("RenderChartImages() error = %v", err)
	}
	if !got.Available {
		t.Fatalf("Available = false with browser %q: %s", browser, got.Reason)
	}
	if got.Browser != browser {
		t.Fatalf("Browser = %q, want %q", got.Browser, browser)
	}
	if len(got.Images) != 1 {
		t.Fatalf("Images = %+v, want exactly one", got.Images)
	}
	img := got.Images[0]
	if img.Name != "unit.png" {
		t.Fatalf("image name = %q, want unit.png", img.Name)
	}
	info, err := os.Stat(img.Path)
	if err != nil {
		t.Fatalf("stat rendered image %q: %v", img.Path, err)
	}
	if info.Size() != int64(img.Bytes) {
		t.Fatalf("Bytes = %d, file size = %d", img.Bytes, info.Size())
	}
	if info.Size() <= 5*1024 {
		t.Fatalf("rendered PNG is only %d bytes, want > 5 KiB", info.Size())
	}
	t.Logf("rendered %s (%d bytes) with %s", img.Path, img.Bytes, got.Browser)
	assertNoRenderDebris(t, outDir)
}

// assertNoRenderDebris fails when a render left the temporary HTML (or a
// half-written image) behind. The successful render's own PNG is allowed.
func assertNoRenderDebris(t *testing.T, outDir string) {
	t.Helper()
	entries, err := os.ReadDir(outDir)
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		t.Fatalf("read outDir %q: %v", outDir, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, "render-") && strings.HasSuffix(name, ".html") {
			t.Fatalf("temporary HTML %q was not cleaned up", filepath.Join(outDir, name))
		}
		if strings.HasPrefix(name, "browser-") || strings.HasPrefix(name, "profile-") {
			t.Fatalf("temporary profile %q was not cleaned up", filepath.Join(outDir, name))
		}
		if strings.HasSuffix(name, ".png") || strings.HasSuffix(name, ".jpeg") {
			info, statErr := entry.Info()
			if statErr == nil && info.Size() == 0 {
				t.Fatalf("zero-byte image %q was left behind", filepath.Join(outDir, name))
			}
		}
	}
}
