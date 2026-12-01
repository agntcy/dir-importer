// Copyright AGNTCY Contributors (https://github.com/agntcy)
// SPDX-License-Identifier: Apache-2.0

package fetcher

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/agntcy/dir-importer/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAICatalogFileFetcher_EmitsOneDocument(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "catalog.json")
	body := `{
		"specVersion": "1.0",
		"host": {"displayName": "Example"},
		"entries": [
			{
				"identifier": "urn:example:agent",
				"displayName": "agent",
				"type": "application/a2a-agent-card+json",
				"data": {"name": "agent"}
			},
			{
				"identifier": "urn:example:remote",
				"displayName": "remote",
				"type": "application/a2a-agent-card+json",
				"url": "https://example.invalid/card.json"
			}
		]
	}`
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))

	fetch, err := NewAICatalogFileFetcher(path)
	require.NoError(t, err)

	items, errs := collectCatalog(t, fetch)
	require.Empty(t, errs)
	require.Len(t, items, 1)
	assert.Equal(t, types.SourceKindAICatalog, items[0].Kind)
	assert.Equal(t, "Example", items[0].Catalog.GetHost().GetDisplayName())
	require.Len(t, items[0].Catalog.GetEntries(), 2)
	assert.Equal(t, "https://example.invalid/card.json", items[0].Catalog.GetEntries()[1].GetUrl())
}

func TestAICatalogFileFetcher_NamesAHostlessCatalogAfterItsFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "clairvoyance.fyi.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"specVersion":"1.0","entries":[]}`), 0o600))

	fetch, err := NewAICatalogFileFetcher(path)
	require.NoError(t, err)

	items, errs := collectCatalog(t, fetch)
	require.Empty(t, errs)
	require.Len(t, items, 1)
	assert.Nil(t, items[0].Catalog.GetHost())
	assert.Equal(t, "clairvoyance.fyi", items[0].FallbackName)
}

func TestAICatalogFileFetcher_DirectoryEmitsOneItemPerFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeCatalog(t, filepath.Join(dir, "a.json"), "Alpha")
	writeCatalog(t, filepath.Join(dir, "b.json"), "Beta")

	fetch, err := NewAICatalogFileFetcher(dir)
	require.NoError(t, err)

	items, errs := collectCatalog(t, fetch)
	require.Empty(t, errs)
	require.Len(t, items, 2)

	names := []string{
		items[0].Catalog.GetHost().GetDisplayName(),
		items[1].Catalog.GetHost().GetDisplayName(),
	}
	assert.ElementsMatch(t, []string{"Alpha", "Beta"}, names)
}

func TestDecodeCatalog_RejectsUnknownSpec(t *testing.T) {
	t.Parallel()

	_, err := decodeCatalog([]byte(`{"specVersion":"2.0","host":{"displayName":"a"}}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported AI Catalog spec version")

	_, err = decodeCatalog([]byte(`{"specVersion":"10.0","host":{"displayName":"a"}}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported AI Catalog spec version")

	_, err = decodeCatalog([]byte(`{"specVersion":"1.0.0","host":{"displayName":"a"}}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported AI Catalog spec version")
}

func TestDecodeCatalog_RejectsMissingSpec(t *testing.T) {
	t.Parallel()

	_, err := decodeCatalog([]byte(`{"host":{"displayName":"a"},"entries":[]}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing spec version")
}

func TestDecodeCatalog_IgnoresUnknownEntryFields(t *testing.T) {
	t.Parallel()

	doc, err := decodeCatalog([]byte(`{
		"specVersion": "1.0",
		"host": {"displayName": "a"},
		"entries": [{
			"identifier": "urn:example:a",
			"type": "application/mcp-server-card+json",
			"url": "https://example.invalid/a",
			"digest": "sha256:ab",
			"representativeQueries": ["q"]
		}]
	}`))
	require.NoError(t, err)
	require.Len(t, doc.GetEntries(), 1)
	assert.Equal(t, "urn:example:a", doc.GetEntries()[0].GetIdentifier())
}

func TestDecodeCatalog_AllowsEmptyEntries(t *testing.T) {
	t.Parallel()

	doc, err := decodeCatalog([]byte(`{"specVersion":"1.0","host":{"displayName":"a"},"entries":[]}`))
	require.NoError(t, err)
	assert.Empty(t, doc.GetEntries())
}

func writeCatalog(t *testing.T, path, name string) {
	t.Helper()

	body := `{"specVersion":"1.0","host":{"displayName":"` + name + `"}}`
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
}

func collectCatalog(t *testing.T, fetch *aiCatalogFileFetcher) ([]types.SourceItem, []error) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	itemCh, errCh := fetch.Fetch(ctx)

	var (
		items []types.SourceItem
		errs  []error
	)

	for itemCh != nil || errCh != nil {
		select {
		case item, ok := <-itemCh:
			if !ok {
				itemCh = nil

				continue
			}

			items = append(items, item)
		case err, ok := <-errCh:
			if !ok {
				errCh = nil

				continue
			}

			errs = append(errs, err)
		}
	}

	return items, errs
}
