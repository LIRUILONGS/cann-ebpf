package analytics

import (
	"fmt"
	"time"
)

// SchemaV1 is the stable wire contract for aggregated observations.
//
// The raw layer stays cann.metrics.v1 (one JSON object per sample). This layer
// is derived: windowed statistics plus the verdicts computed from them. It is
// versioned separately because the shape differs — a consumer of observations
// never sees individual samples.
const SchemaV1 = "cann.observation.v1"

// Document is the unit of exchange: one window size, one platform fingerprint,
// the aggregated rows, and the conclusions drawn from them.
//
// Platform is deliberately part of the document rather than of each row: a run's
// numbers are only comparable within one driver/firmware/kernel combination, so
// the fingerprint travels with the data.
type Document struct {
	Schema      string            `json:"schema"`
	GeneratedAt string            `json:"generated_at"`
	Window      string            `json:"window"`
	WindowSec   float64           `json:"window_seconds"`
	Platform    map[string]string `json:"platform,omitempty"`
	RowCount    int               `json:"row_count"`
	Rows        []Row             `json:"rows"`
	// Verdicts may be empty; an empty list means "no rule fired", which is
	// different from "the rules did not run".
	Verdicts []Verdict `json:"verdicts"`
}

// NewDocument assembles a document and fills the derived counters so a consumer
// does not have to recompute them.
func NewDocument(window time.Duration, platform map[string]string, rows []Row, verdicts []Verdict) Document {
	if rows == nil {
		rows = []Row{}
	}
	if verdicts == nil {
		verdicts = []Verdict{}
	}
	if platform == nil {
		platform = map[string]string{}
	}
	return Document{
		Schema:      SchemaV1,
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Window:      window.String(),
		WindowSec:   window.Seconds(),
		Platform:    platform,
		RowCount:    len(rows),
		Rows:        rows,
		Verdicts:    verdicts,
	}
}

// Validate rejects a document that cannot be trusted downstream: a missing
// schema version, a non-positive window, or a row whose kind is unknown.
func (d Document) Validate() error {
	if d.Schema != SchemaV1 {
		return errorf("observation: unexpected schema %q (want %q)", d.Schema, SchemaV1)
	}
	if d.WindowSec <= 0 {
		return errorf("observation: window must be positive, got %v", d.WindowSec)
	}
	for _, row := range d.Rows {
		if row.Metric == "" {
			return errorf("observation: row with empty metric name")
		}
		switch row.Kind {
		case "gauge", "counter", "histogram":
		default:
			return errorf("observation: row %q has unknown kind %q", row.Metric, row.Kind)
		}
	}
	return nil
}

func errorf(format string, args ...any) error {
	return fmt.Errorf(format, args...)
}
