package main

import "testing"

func TestParseFormatsAcceptsPDF(t *testing.T) {
	got, err := parseFormats("html,pdf")
	if err != nil {
		t.Fatalf("pdf must be accepted: %v", err)
	}
	if len(got) != 2 || got[0] != "html" || got[1] != "pdf" {
		t.Errorf("formats = %v", got)
	}
	if _, err := parseFormats("html,docx"); err == nil {
		t.Error("unknown format must be rejected")
	}
}
