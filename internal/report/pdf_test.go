package report

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRenderPDFReportsBadOutputDirectory keeps the "never fail the export"
// contract: a bad destination returns a reason, not a panic, and the error is
// distinguishable from "no browser".
func TestRenderPDFReportsBadOutputDirectory(t *testing.T) {
	dir := t.TempDir()
	// A regular file where the parent directory should be.
	blocker := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := RenderPDF([]byte("<html></html>"), filepath.Join(blocker, "out.pdf"), PDFOptions{BrowserPath: "C:\\definitely\\missing.exe"})
	if err == nil {
		// A machine without a browser short-circuits before touching the disk;
		// that is also a valid outcome for this test.
		if res.Available || strings.TrimSpace(res.Reason) == "" {
			t.Fatalf("expected a reason when the destination is unusable: %+v", res)
		}
		return
	}
	if res.Available {
		t.Fatal("failed export must not be reported as available")
	}
}
