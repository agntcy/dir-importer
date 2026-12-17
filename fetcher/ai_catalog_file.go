// Copyright AGNTCY Contributors (https://github.com/agntcy)
// SPDX-License-Identifier: Apache-2.0

package fetcher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Agent-Card/ai-catalog-go/catalog"
	"github.com/Agent-Card/ai-catalog-go/validate"
	"github.com/agntcy/dir-importer/types"
	"google.golang.org/protobuf/types/known/structpb"
)

// aiCatalogFileFetcher reads AI Catalog documents from a local JSON file or a
// directory of such files. Each document is one source item.
type aiCatalogFileFetcher struct {
	path string
}

// NewAICatalogFileFetcher creates a fetcher that reads AI Catalog JSON.
// path may be one file or a directory of *.json files (not recursive).
func NewAICatalogFileFetcher(path string) (*aiCatalogFileFetcher, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("file path is empty")
	}

	return &aiCatalogFileFetcher{path: path}, nil
}

// Fetch reads catalog documents and emits one source item per document.
func (f *aiCatalogFileFetcher) Fetch(ctx context.Context) (<-chan types.SourceItem, <-chan error) {
	const chanBuf = 8

	outputCh := make(chan types.SourceItem, chanBuf)
	errCh := make(chan error, chanBuf)

	go func() {
		defer close(outputCh)
		defer close(errCh)

		inputs, err := openInputs(ctx, f.path)
		if err != nil {
			sendStructErr(ctx, errCh, err)

			return
		}
		defer inputs.close()

		for _, name := range inputs.names {
			if emitCatalogFile(ctx, inputs, name, outputCh, errCh) {
				return
			}
		}
	}()

	return outputCh, errCh
}

// emitCatalogFile reports file-level failures on errCh and returns true when
// ctx is canceled.
func emitCatalogFile(
	ctx context.Context,
	inputs *inputSet,
	name string,
	outputCh chan<- types.SourceItem,
	errCh chan<- error,
) bool {
	where := inputs.label(name)

	raw, err := inputs.read(name)
	if err != nil {
		sendStructErr(ctx, errCh, fmt.Errorf("%sread file: %w", where, err))

		return ctx.Err() != nil
	}

	doc, err := decodeCatalog(raw)
	if err != nil {
		sendStructErr(ctx, errCh, fmt.Errorf("%s%w", where, err))

		return ctx.Err() != nil
	}

	item := types.AICatalogSourceItem(doc)
	item.CatalogRaw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	item.FallbackName = strings.TrimSuffix(filepath.Base(name), filepath.Ext(name))

	select {
	case <-ctx.Done():
		return true
	case outputCh <- item:
	}

	return false
}

func decodeCatalog(raw []byte) (*structpb.Struct, error) {
	raw = bytes.TrimSpace(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")))
	if len(raw) == 0 {
		return nil, errors.New("file is empty")
	}

	if raw[0] != '{' {
		return nil, errors.New("AI Catalog document must be a JSON object")
	}

	if err := validateCatalogDocument(raw); err != nil {
		return nil, err
	}

	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		return nil, fmt.Errorf("decode AI Catalog: %w", err)
	}

	// Keep every field from the published object.
	doc, err := structpb.NewStruct(document)
	if err != nil {
		return nil, fmt.Errorf("decode AI Catalog: %w", err)
	}

	return doc, nil
}

// validateCatalogDocument checks raw against the AI Catalog specification.
// The importer takes the current 0.9 and any 1.x; other 0.x drafts are refused.
func validateCatalogDocument(raw []byte) error {
	parsed, err := catalog.Parse(raw)
	if err != nil {
		return fmt.Errorf("decode AI Catalog: %w", err)
	}

	if err := catalogConformanceError(validate.Validate(parsed)); err != nil {
		return err
	}

	version := strings.TrimSpace(parsed.SpecVersion)
	if !supportedCatalogSpec(version) {
		return fmt.Errorf("unsupported AI Catalog spec version %q", version)
	}

	return nil
}

// catalogConformanceError returns an error when result has validation errors.
// Warnings, including did:web profile notes, do not fail the import.
func catalogConformanceError(result validate.Result) error {
	if result.IsValid {
		return nil
	}

	msgs := make([]string, len(result.Errors))
	for i, d := range result.Errors {
		msgs[i] = d.Path + ": " + d.Message
	}

	return fmt.Errorf("invalid AI Catalog: %s", strings.Join(msgs, "; "))
}

// supportedCatalogSpec reports whether version is a 1.x spec version written as major.minor.
func supportedCatalogSpec(version string) bool {
	major, minor, ok := strings.Cut(version, ".")
	if !ok || minor == "" || strings.Contains(minor, ".") || (major != "1" && version != "0.9") {
		return false
	}

	for _, r := range minor {
		if r < '0' || r > '9' {
			return false
		}
	}

	return true
}
