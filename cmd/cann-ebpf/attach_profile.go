package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"cann-ebpf/internal/profile"
	"cann-ebpf/internal/runlog"
)

// attachProfileSummary describes the profile.json written beside the evidence.
type attachProfileSummary struct {
	Path         string   `json:"path"`
	Bytes        int64    `json:"bytes"`
	SHA256       string   `json:"sha256"`
	Ops          int64    `json:"ops"`
	Total        int64    `json:"total"`
	Paths        int      `json:"paths"`
	Completeness float64  `json:"completeness"`
	Warnings     []string `json:"warnings,omitempty"`
}

// generateAttachProfile writes a read-only, folded profile next to a completed
// run and records it as a manifest artifact.
//
// The profile is derived data: it never replaces spans.jsonl/device.jsonl and it
// never invents a measurement. A run without spans is skipped (nil, nil). An
// incomplete evidence read still writes the partial profile but returns a
// warning so the caller can surface it.
func generateAttachProfile(runDir string) (*attachProfileSummary, error) {
	if runDir == "" {
		return nil, nil
	}
	if _, err := os.Stat(filepath.Join(runDir, "spans.jsonl")); err != nil {
		return nil, nil // nothing to profile
	}
	runs, discoverWarnings, err := profile.DiscoverRuns([]string{runDir})
	if err != nil {
		return nil, err
	}
	view, err := profile.Preset("function")
	if err != nil {
		return nil, err
	}
	result, buildErr := profile.Build(runs, view, profile.LoadOptions{Spans: true, Device: true})
	result.Warnings = append(result.Warnings, discoverWarnings...)

	outPath := filepath.Join(runDir, "profile.json")
	file, err := os.CreateTemp(runDir, ".profile.json.tmp-*")
	if err != nil {
		return nil, fmt.Errorf("create profile.json: %w", err)
	}
	tempPath := file.Name()
	defer os.Remove(tempPath)
	if err := file.Chmod(0o600); err != nil {
		file.Close()
		return nil, fmt.Errorf("chmod profile.json: %w", err)
	}
	if err := profile.WriteJSON(file, result); err != nil {
		file.Close()
		return nil, fmt.Errorf("write profile.json: %w", err)
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return nil, fmt.Errorf("sync profile.json: %w", err)
	}
	if err := file.Close(); err != nil {
		return nil, fmt.Errorf("close profile.json: %w", err)
	}
	if err := os.Rename(tempPath, outPath); err != nil {
		return nil, fmt.Errorf("rename profile.json: %w", err)
	}

	digest, size, err := fileSHA256Hex(outPath)
	if err != nil {
		return nil, fmt.Errorf("hash profile.json: %w", err)
	}
	summary := &attachProfileSummary{
		Path:         outPath,
		Bytes:        size,
		SHA256:       digest,
		Ops:          result.Ops,
		Total:        result.Total,
		Paths:        len(result.Samples),
		Completeness: profile.Completeness(result),
		Warnings:     append([]string(nil), result.Warnings...),
	}
	if appendErr := appendManifestArtifact(runDir, outPath, "profile_json", size, digest); appendErr != nil {
		summary.Warnings = append(summary.Warnings, "manifest artifact: "+appendErr.Error())
	}
	if buildErr != nil {
		return summary, fmt.Errorf("profile from partial evidence: %w", buildErr)
	}
	return summary, nil
}

// appendManifestArtifact records a derived file in manifest.json without
// touching the sealed span segments. The manifest is replaced atomically with
// the same 0600 mode used by the writer.
func appendManifestArtifact(runDir, path, kind string, size int64, digest string) error {
	manifestPath := filepath.Join(runDir, "manifest.json")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // no manifest: nothing to extend
		}
		return err
	}
	var manifest runlog.Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return fmt.Errorf("parse manifest: %w", err)
	}
	entry := runlog.ArtifactRef{Path: path, Kind: kind, Bytes: size, SHA256: digest}
	replaced := false
	for i := range manifest.Artifacts {
		if manifest.Artifacts[i].Path == path {
			manifest.Artifacts[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		manifest.Artifacts = append(manifest.Artifacts, entry)
	}
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	temp, err := os.CreateTemp(runDir, ".manifest.json.tmp-*")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)
	if err := temp.Chmod(0o600); err != nil {
		temp.Close()
		return err
	}
	if _, err := temp.Write(encoded); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(tempPath, manifestPath)
}

// fileSHA256Hex returns the SHA-256 and byte size of path.
func fileSHA256Hex(path string) (string, int64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", 0, err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), int64(len(data)), nil
}
