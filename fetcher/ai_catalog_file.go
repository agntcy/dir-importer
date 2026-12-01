// Copyright AGNTCY Contributors (https://github.com/agntcy)
// SPDX-License-Identifier: Apache-2.0

package fetcher

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/agntcy/dir-importer/types"
	catalogv1 "github.com/agntcy/dir/api/catalog/v1"
	"google.golang.org/protobuf/encoding/protojson"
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
	item.FallbackName = strings.TrimSuffix(filepath.Base(name), filepath.Ext(name))

	select {
	case <-ctx.Done():
		return true
	case outputCh <- item:
	}

	return false
}

func decodeCatalog(raw []byte) (*catalogv1.AICatalog, error) {
	raw = bytes.TrimSpace(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")))
	if len(raw) == 0 {
		return nil, errors.New("file is empty")
	}

	if raw[0] != '{' {
		return nil, errors.New("AI Catalog document must be a JSON object")
	}

	var doc catalogv1.AICatalog
	// Published catalogs carry entry fields this proto does not know yet,
	// such as digest and representativeQueries. Ignoring them keeps the
	// import moving; the stored document contains only the known fields.
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("decode AI Catalog: %w", err)
	}

	version := strings.TrimSpace(doc.GetSpecVersion())
	if !supportedCatalogSpec(version) {
		if version == "" {
			return nil, errors.New("catalog is missing spec version")
		}

		return nil, fmt.Errorf("unsupported AI Catalog spec version %q", version)
	}

	return &doc, nil
}

// supportedCatalogSpec reports whether version is a 1.x spec version written as major.minor.
func supportedCatalogSpec(version string) bool {
	major, minor, ok := strings.Cut(version, ".")
	if !ok || major != "1" || minor == "" || strings.Contains(minor, ".") {
		return false
	}

	for _, r := range minor {
		if r < '0' || r > '9' {
			return false
		}
	}

	return true
}
