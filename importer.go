// Copyright AGNTCY Contributors (https://github.com/agntcy)
// SPDX-License-Identifier: Apache-2.0

package importer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/agntcy/dir-importer/config"
	"github.com/agntcy/dir-importer/dedup"
	"github.com/agntcy/dir-importer/enricher"
	enricherconfig "github.com/agntcy/dir-importer/enricher/config"
	"github.com/agntcy/dir-importer/fetcher"
	"github.com/agntcy/dir-importer/pusher"
	"github.com/agntcy/dir-importer/shared"
	"github.com/agntcy/dir-importer/transformer"
	"github.com/agntcy/dir-importer/types"
	corev1 "github.com/agntcy/dir/api/core/v1"
)

// Importer implements the Importer interface for MCP registry using a pipeline architecture.
type Importer struct {
	cfg         config.Config
	client      config.ClientInterface
	fetcher     types.Fetcher
	dedup       types.DuplicateChecker
	transformer types.Transformer
	enricher    types.Enricher
	pusher      types.Pusher
}

// New creates a new importer instance (MCP registry/file, A2A file, Agent Skill directory tree, OASF file, or AI Catalog file).
func New(ctx context.Context, client config.ClientInterface, cfg config.Config) (types.Importer, error) {
	var (
		fetch types.Fetcher
		err   error
	)

	switch cfg.Type {
	case config.ImportTypeMCPRegistry:
		fetch, err = fetcher.NewMCPRegistryFetcher(cfg.RegistryURL, cfg.Filters, cfg.Limit)
	case config.ImportTypeMCP:
		fetch, err = fetcher.NewMCPFileFetcher(cfg.FilePath)
	case config.ImportTypeA2A:
		fetch, err = fetcher.NewA2AFileFetcher(cfg.FilePath)
	case config.ImportTypeAgentSkill:
		fetch, err = fetcher.NewAgentSkillDirFetcher(cfg.FilePath)
	case config.ImportTypeOASF:
		fetch, err = fetcher.NewOASFFileFetcher(cfg.FilePath)
	case config.ImportTypeAICatalog:
		fetch, err = fetcher.NewAICatalogFileFetcher(cfg.FilePath)
	default:
		return nil, fmt.Errorf("unsupported import type: %s", cfg.Type)
	}

	if err != nil {
		return nil, fmt.Errorf("failed to create fetcher: %w", err)
	}

	// Built before the duplicate checker so dedup can transform each fetched
	// item to its pre-enrichment OASF representation for content hashing,
	// using the same config (authors, schema version) as the real transform
	// stage.
	tr := transformer.NewTransformer(cfg.Debug, cfg.Authors, cfg.SchemaVersion)

	d := dedup.NewDuplicateChecker(client, cfg.Type, cfg.Debug, tr.TransformRecord)

	e, err := newEnricher(ctx, cfg.Enricher)
	if err != nil {
		return nil, err
	}

	return &Importer{
		cfg:         cfg,
		client:      client,
		fetcher:     fetch,
		dedup:       d,
		transformer: tr,
		enricher:    e,
		pusher:      pusher.NewClientPusher(client, cfg.Debug, cfg.SignFunc),
	}, nil
}

// newEnricher builds the enricher for the method configured in cfg, selecting by
// precedence (Static, then Extractor, then LLM) and erroring when none is set.
// Config.Validate rejects configs with more than one method set; callers that
// skip validation and set several will get the first by this precedence.
func newEnricher(ctx context.Context, cfg enricherconfig.Config) (types.Enricher, error) {
	switch {
	case cfg.Static != nil:
		e, err := enricher.NewStaticEnricher(cfg.Static)
		if err != nil {
			return nil, fmt.Errorf("failed to create static enricher: %w", err)
		}

		return e, nil
	case cfg.Extractor != nil:
		e, err := enricher.NewExtractorEnricher(cfg.Extractor)
		if err != nil {
			return nil, fmt.Errorf("failed to create extractor enricher: %w", err)
		}

		return e, nil
	case cfg.LLM != nil:
		e, err := enricher.NewLLMEnricher(ctx, cfg.LLM)
		if err != nil {
			return nil, fmt.Errorf("failed to create LLM enricher: %w", err)
		}

		return e, nil
	default:
		return nil, errors.New("failed to create enricher: no enrichment method configured")
	}
}

//nolint:gocognit,cyclop // Full pipeline wiring and per-stage error collectors; splitting obscures flow.
func (i *Importer) Run(ctx context.Context) *types.ImportResult {
	result := &types.Result{}

	// Stage 1: Fetch records
	fetchedCh, fetchErrCh := i.fetcher.Fetch(ctx)

	// Assign each fetched item its input index before any stage can drop or reorder it.
	indexedCh := indexSources(ctx, fetchedCh)

	// Stage 2: Filter duplicates (optional - only if duplicate checker is available)
	var filteredCh <-chan types.SourceItem
	if !i.cfg.Force {
		filteredCh = i.dedup.FilterDuplicates(ctx, indexedCh, result)
	} else {
		filteredCh = indexedCh
	}

	// Stage 3: Transform records (non-duplicates)
	transformedCh, transformErrCh := i.transformer.Transform(ctx, filteredCh, result)

	// Stage 4: Enrich records
	enrichedCh, enrichErrCh := i.enricher.Enrich(ctx, transformedCh, result)

	// Stage 5: Push records
	refCh, pushErrCh := i.pusher.Push(ctx, enrichedCh, result)

	// Collect errors from all stages
	var wg sync.WaitGroup
	wg.Add(5) //nolint:mnd // fetch, transform, enrich, push refs, push errors

	// Collect fetch errors
	go func() {
		defer wg.Done()

		for err := range fetchErrCh {
			if err != nil {
				result.Mu.Lock()
				result.Errors = append(result.Errors, fmt.Errorf("fetch error: %w", err))
				result.Mu.Unlock()
			}
		}
	}()

	// Collect transform errors
	go func() {
		defer wg.Done()

		for err := range transformErrCh {
			if err != nil {
				result.Mu.Lock()
				result.Errors = append(result.Errors, err)
				result.Mu.Unlock()
			}
		}
	}()

	// Collect enrich errors
	go func() {
		defer wg.Done()

		for err := range enrichErrCh {
			if err != nil {
				result.Mu.Lock()
				result.Errors = append(result.Errors, err)
				result.Mu.Unlock()
			}
		}
	}()

	// Drain push refs. The pusher records imported rows itself; this only
	// keeps the unbuffered ref channel from blocking the push stage.
	go func() {
		defer wg.Done()

		for range refCh {
		}
	}()

	// Track push errors
	go func() {
		defer wg.Done()

		for err := range pushErrCh {
			if err != nil {
				result.Mu.Lock()
				result.FailedCount++
				result.Errors = append(result.Errors, err)
				result.Mu.Unlock()
			}
		}
	}()

	wg.Wait()

	return finishResult(result, "")
}

func (i *Importer) DryRun(ctx context.Context) *types.ImportResult {
	outputDir := i.cfg.OutputDir
	if outputDir == "" {
		outputDir = fmt.Sprintf("import-dry-run-%s", time.Now().Format("2006-01-02-150405"))
	}

	result := &types.Result{}

	// Stage 1: Fetch records
	fetchedCh, fetchErrCh := i.fetcher.Fetch(ctx)

	// Assign each fetched item its input index before any stage can drop or reorder it.
	indexedCh := indexSources(ctx, fetchedCh)

	// Stage 2: Filter duplicates (optional - provides accurate preview)
	var filteredCh <-chan types.SourceItem
	if !i.cfg.Force {
		filteredCh = i.dedup.FilterDuplicates(ctx, indexedCh, result)
	} else {
		filteredCh = indexedCh
	}

	// Stage 3: Transform records
	transformedCh, transformErrCh := i.transformer.Transform(ctx, filteredCh, result)

	// Stage 4: Enrich records
	enrichedCh, enrichErrCh := i.enricher.Enrich(ctx, transformedCh, result)

	// Collect errors from all stages
	var wg sync.WaitGroup
	wg.Add(4) //nolint:mnd // fetch, transform, enrich, file writer

	// Collect fetch errors
	go func() {
		defer wg.Done()

		for err := range fetchErrCh {
			if err != nil {
				result.Mu.Lock()
				result.Errors = append(result.Errors, fmt.Errorf("fetch error: %w", err))
				result.Mu.Unlock()
			}
		}
	}()

	// Collect transform errors
	go func() {
		defer wg.Done()

		for err := range transformErrCh {
			if err != nil {
				result.Mu.Lock()
				result.Errors = append(result.Errors, err)
				result.Mu.Unlock()
			}
		}
	}()

	// Collect enrich errors
	go func() {
		defer wg.Done()

		for err := range enrichErrCh {
			if err != nil {
				result.Mu.Lock()
				result.Errors = append(result.Errors, err)
				result.Mu.Unlock()
			}
		}
	}()

	// Collect records - write to directory, one file per record
	go func() {
		defer wg.Done()

		defer func() {
			for range enrichedCh {
			}
		}()

		if err := writeRecords(outputDir, enrichedCh, result); err != nil {
			result.Mu.Lock()
			result.Errors = append(result.Errors, fmt.Errorf("failed to write records: %w", err))
			result.Mu.Unlock()
		}
	}()

	wg.Wait()

	return finishResult(result, outputDir)
}

// indexSources stamps each fetched item with its position in the input.
// Index 0 is the first item the fetcher emitted.
func indexSources(ctx context.Context, in <-chan types.SourceItem) <-chan types.SourceItem {
	out := make(chan types.SourceItem)

	go func() {
		defer close(out)

		index := 0

		for {
			select {
			case <-ctx.Done():
				return
			case src, ok := <-in:
				if !ok {
					return
				}

				src.Index = index
				index++

				select {
				case out <- src:
				case <-ctx.Done():
					return
				}
			}
		}
	}()

	return out
}

// finishResult copies pipeline counters into the public result and orders
// rows by input index. ImportedCIDs follows that same order.
func finishResult(result *types.Result, outputDir string) *types.ImportResult {
	records := result.Outcomes()

	var cids []string

	for _, rec := range records {
		if rec.ImportStatus == types.ImportStatusImported && rec.CID != "" {
			cids = append(cids, rec.CID)
		}
	}

	return &types.ImportResult{
		TotalRecords:  result.TotalRecords,
		ImportedCount: result.ImportedCount,
		SkippedCount:  result.SkippedCount,
		FailedCount:   result.FailedCount,
		Errors:        result.Errors,
		OutputDir:     outputDir,
		ImportedCIDs:  cids,
		Records:       records,
	}
}

// writeRecords writes one JSON file per record into outputDir, named by the
// record's CID (`<cid>.record.json`). Each written record is stored on result
// as a preview row at its input index.
func writeRecords(outputDir string, recordsCh <-chan types.StagedRecord, result *types.Result) error {
	if err := os.MkdirAll(outputDir, 0o750); err != nil { //nolint:mnd
		// Drain to avoid blocking upstream stages, and keep each input's row.
		for staged := range recordsCh {
			noteFailure(result, staged.Index, err)
		}

		return fmt.Errorf("failed to create output directory %q: %w", outputDir, err)
	}

	var writeErrs []error

	for staged := range recordsCh {
		if staged.Record == nil {
			continue
		}

		cid, err := writeRecord(outputDir, staged.Record)
		if err != nil {
			noteFailure(result, staged.Index, err)
			writeErrs = append(writeErrs, err)

			continue
		}

		notePreview(result, staged.Index, cid)
	}

	if len(writeErrs) > 0 {
		return errors.Join(writeErrs...)
	}

	return nil
}

func noteFailure(result *types.Result, index int, err error) {
	if result == nil {
		return
	}

	result.Mu.Lock()
	result.FailedCount++
	result.Mu.Unlock()

	result.SetRecord(types.FailedRecord(index, err))
}

func notePreview(result *types.Result, index int, cid string) {
	if result == nil {
		return
	}

	result.SetRecord(types.ImportRecord{
		Index:        index,
		CID:          cid,
		ImportStatus: types.ImportStatusPreview,
	})
}

func writeRecord(outputDir string, record *corev1.Record) (string, error) {
	// Remove importer-only debug fields (e.g. __mcp_debug_source)
	_ = shared.StripImportDebugFields(record)

	cid := record.GetCid()
	if cid == "" {
		return "", errors.New("failed to derive CID for record")
	}

	payload, err := json.Marshal(record.GetData())
	if err != nil {
		return "", fmt.Errorf("failed to encode record %q: %w", cid, err)
	}

	fileName := cid + ".record.json"

	// CIDs have no path separators, so Join cannot escape outputDir.
	outputPath := filepath.Join(outputDir, fileName)

	if err := os.WriteFile(outputPath, payload, 0o640); err != nil { //nolint:mnd,gosec
		return "", fmt.Errorf("failed to write record %q: %w", fileName, err)
	}

	return cid, nil
}
