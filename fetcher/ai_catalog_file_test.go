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
	"google.golang.org/protobuf/types/known/structpb"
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
	assert.Equal(t, "Example", hostDisplayName(items[0].Catalog))
	entries := catalogEntries(t, items[0].Catalog)
	require.Len(t, entries, 2)
	assert.Equal(t, "https://example.invalid/card.json", entries[1].GetStructValue().GetFields()["url"].GetStringValue())
	assert.Equal(t, body, string(items[0].CatalogRaw), "the document's bytes are passed on as read")
}

func TestAICatalogFileFetcher_DropsAByteOrderMarkFromRawBytes(t *testing.T) {
	t.Parallel()

	body := `{"specVersion": "1.0", "host": {"displayName": "Example"}, "entries": []}` + "\n"
	path := filepath.Join(t.TempDir(), "catalog.json")
	require.NoError(t, os.WriteFile(path, append([]byte("\xef\xbb\xbf"), body...), 0o600))

	fetch, err := NewAICatalogFileFetcher(path)
	require.NoError(t, err)

	items, errs := collectCatalog(t, fetch)
	require.Empty(t, errs)
	require.Len(t, items, 1)
	assert.Equal(t, body, string(items[0].CatalogRaw))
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
	assert.Nil(t, items[0].Catalog.GetFields()["host"].GetStructValue())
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
		hostDisplayName(items[0].Catalog),
		hostDisplayName(items[1].Catalog),
	}
	assert.ElementsMatch(t, []string{"Alpha", "Beta"}, names)
}

func TestDecodeCatalog_RejectsUnknownSpec(t *testing.T) {
	t.Parallel()

	_, err := decodeCatalog([]byte(`{"specVersion":"2.0","host":{"displayName":"a"}}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported specVersion major version")

	_, err = decodeCatalog([]byte(`{"specVersion":"10.0","host":{"displayName":"a"}}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported specVersion major version")

	_, err = decodeCatalog([]byte(`{"specVersion":"1.0.0","host":{"displayName":"a"}}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Major.Minor")
}

func TestDecodeCatalog_RejectsSpecMajorZero(t *testing.T) {
	t.Parallel()

	_, err := decodeCatalog([]byte(`{"specVersion":"0.1","host":{"displayName":"a"}}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported AI Catalog spec version")
}

func TestDecodeCatalog_RejectsMissingSpec(t *testing.T) {
	t.Parallel()

	_, err := decodeCatalog([]byte(`{"host":{"displayName":"a"},"entries":[]}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "specVersion must not be empty")
}

func TestDecodeCatalog_RejectsEntryWithoutArtifact(t *testing.T) {
	t.Parallel()

	_, err := decodeCatalog([]byte(`{
		"specVersion": "1.0",
		"host": {"displayName": "a"},
		"entries": [{"identifier": "urn:example:a", "type": "application/a2a-agent-card+json"}]
	}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "exactly one of 'url' or 'data'")
}

func TestDecodeCatalog_AllowsIdentifierWarning(t *testing.T) {
	t.Parallel()

	doc, err := decodeCatalog([]byte(`{
		"specVersion": "1.0",
		"host": {"displayName": "a"},
		"entries": [{
			"identifier": "not-a-uri",
			"type": "application/a2a-agent-card+json",
			"url": "https://example.invalid/card.json"
		}]
	}`))
	require.NoError(t, err)
	entries := catalogEntries(t, doc)
	require.Len(t, entries, 1)
	assert.Equal(t, "not-a-uri", entries[0].GetStructValue().GetFields()["identifier"].GetStringValue())
}

func TestDecodeCatalog_KeepsUnknownEntryFields(t *testing.T) {
	t.Parallel()

	doc, err := decodeCatalog([]byte(`{
		"specVersion": "1.0",
		"host": {"displayName": "a"},
		"entries": [{
			"identifier": "urn:example:a",
			"type": "application/mcp-server-card+json",
			"url": "https://example.invalid/a",
			"digest": "sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
			"representativeQueries": ["q"]
		}]
	}`))
	require.NoError(t, err)
	entries := catalogEntries(t, doc)
	require.Len(t, entries, 1)
	entry := entries[0].GetStructValue().GetFields()
	assert.Equal(t, "urn:example:a", entry["identifier"].GetStringValue())
	assert.Equal(t, "sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08", entry["digest"].GetStringValue())
	queries := entry["representativeQueries"].GetListValue().GetValues()
	require.Len(t, queries, 1)
	assert.Equal(t, "q", queries[0].GetStringValue())
}

func TestDecodeCatalog_AllowsEmptyEntries(t *testing.T) {
	t.Parallel()

	doc, err := decodeCatalog([]byte(`{"specVersion":"1.0","host":{"displayName":"a"},"entries":[]}`))
	require.NoError(t, err)
	assert.Empty(t, catalogEntries(t, doc))
}

func hostDisplayName(doc *structpb.Struct) string {
	return doc.GetFields()["host"].GetStructValue().GetFields()["displayName"].GetStringValue()
}

func catalogEntries(t *testing.T, doc *structpb.Struct) []*structpb.Value {
	t.Helper()

	entries := doc.GetFields()["entries"].GetListValue()
	require.NotNil(t, entries)

	return entries.GetValues()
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

func TestSupportedCatalogSpec(t *testing.T) {
	for version, want := range map[string]bool{"0.9": true, "1.0": true, "1.12": true, "0.1": false, "2.0": false, "1": false, "1.0.1": false} {
		if got := supportedCatalogSpec(version); got != want {
			t.Errorf("supportedCatalogSpec(%q) = %v, want %v", version, got, want)
		}
	}
}
