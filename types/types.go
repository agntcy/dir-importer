// Copyright AGNTCY Contributors (https://github.com/agntcy)
// SPDX-License-Identifier: Apache-2.0

package types

import (
	"context"
	"sort"
	"sync"

	corev1 "github.com/agntcy/dir/api/core/v1"
)

// Importer defines the interface for importing records from external registries.
type Importer interface {
	Run(ctx context.Context) *ImportResult
	DryRun(ctx context.Context) *ImportResult
}

// ImportStatus is the per-record outcome in tabular import output.
type ImportStatus string

const (
	// ImportStatusImported means the record was pushed during this run.
	ImportStatusImported ImportStatus = "imported"
	// ImportStatusSkipped means an identical record already existed and was not pushed.
	// The CID is that existing record.
	ImportStatusSkipped ImportStatus = "skipped"
	// ImportStatusFailed means this input produced no CID.
	ImportStatusFailed ImportStatus = "failed"
	// ImportStatusPreview means a dry run derived the record's CID without pushing it.
	ImportStatusPreview ImportStatus = "preview"
)

// ImportRecord is one row of tabular import output.
// dirctl import --output-cids writes these as JSONL.
// Index is the item's position in the fetched input, starting at 0.
type ImportRecord struct {
	Index        int          `json:"index"`
	CID          string       `json:"cid,omitempty"`
	ImportStatus ImportStatus `json:"importStatus"`
	Error        string       `json:"error,omitempty"`
}

// FailedRecord is the terminal row for an input that produced no CID.
func FailedRecord(index int, err error) ImportRecord {
	rec := ImportRecord{
		Index:        index,
		ImportStatus: ImportStatusFailed,
	}
	if err != nil {
		rec.Error = err.Error()
	}

	return rec
}

// StagedRecord is one OASF record moving through enrich and push,
// tagged with the input index assigned before dedup.
type StagedRecord struct {
	Index  int
	Record *corev1.Record
}

// ImportResult summarizes the outcome of an import operation.
type ImportResult struct {
	TotalRecords  int
	ImportedCount int
	SkippedCount  int
	FailedCount   int
	Errors        []error
	OutputDir     string
	ImportedCIDs  []string
	// Records holds one row per input that reached a terminal outcome, sorted by
	// Index. Index is that item's position in the fetched input. Decode errors
	// that never became an input item are reported only in Errors.
	Records []ImportRecord
}

// Fetcher is an interface for fetching records from an external source.
// Each importer implements this interface to fetch data from their specific registry.
type Fetcher interface {
	// Fetch retrieves records from the external source and sends them to the output channel.
	// It should close the output channel when done and send any errors to the error channel.
	Fetch(ctx context.Context) (<-chan SourceItem, <-chan error)
}

// Transformer is an interface for transforming records from one format to another.
// For example, converting MCP servers to OASF format.
type Transformer interface {
	// Transform converts a source record to a target format.
	Transform(ctx context.Context, inputCh <-chan SourceItem, result *Result) (<-chan StagedRecord, <-chan error)
}

// Enricher is an interface for enriching records with additional data.
type Enricher interface {
	// Enrich enriches a record with additional data.
	Enrich(ctx context.Context, inputCh <-chan StagedRecord, result *Result) (<-chan StagedRecord, <-chan error)
}

// Pusher is an interface for pushing records to the destination (DIR).
type Pusher interface {
	// Push pushes records to the destination and returns the result channel and error channel.
	// It records each input's terminal row on result.
	Push(ctx context.Context, inputCh <-chan StagedRecord, result *Result) (<-chan *corev1.RecordRef, <-chan error)
}

// DuplicateChecker is an interface for checking and filtering duplicate records.
// This allows filtering duplicates before transformation/enrichment.
type DuplicateChecker interface {
	// FilterDuplicates filters out duplicate records from the input channel.
	// It tracks total and skipped counts in the provided result.
	// Returns a channel with only non-duplicate records.
	FilterDuplicates(ctx context.Context, inputCh <-chan SourceItem, result *Result) <-chan SourceItem
}

// Result contains the results of the pipeline execution.
type Result struct {
	TotalRecords  int
	ImportedCount int
	SkippedCount  int
	FailedCount   int
	Errors        []error
	byIndex       map[int]ImportRecord
	Mu            sync.Mutex
}

// SetRecord stores the terminal row for an input index.
// A later call for the same index replaces the earlier row.
func (r *Result) SetRecord(rec ImportRecord) {
	if r == nil {
		return
	}

	r.Mu.Lock()
	defer r.Mu.Unlock()

	if r.byIndex == nil {
		r.byIndex = make(map[int]ImportRecord)
	}

	r.byIndex[rec.Index] = rec
}

// Outcomes returns recorded rows sorted by input index.
func (r *Result) Outcomes() []ImportRecord {
	if r == nil {
		return nil
	}

	r.Mu.Lock()
	defer r.Mu.Unlock()

	if len(r.byIndex) == 0 {
		return nil
	}

	indexes := make([]int, 0, len(r.byIndex))
	for index := range r.byIndex {
		indexes = append(indexes, index)
	}

	sort.Ints(indexes)

	out := make([]ImportRecord, len(indexes))
	for i, index := range indexes {
		out[i] = r.byIndex[index]
	}

	return out
}

// IncrementFailedCount increments the failed record count (thread-safe).
func (r *Result) IncrementFailedCount() {
	if r == nil {
		return
	}

	r.Mu.Lock()
	defer r.Mu.Unlock()

	r.FailedCount++
}
