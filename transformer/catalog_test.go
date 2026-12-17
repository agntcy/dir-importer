// Copyright AGNTCY Contributors (https://github.com/agntcy)
// SPDX-License-Identifier: Apache-2.0

package transformer

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"

	"github.com/agntcy/dir-importer/types"
	catalogv1 "github.com/agntcy/dir/api/catalog/v1"
	corev1 "github.com/agntcy/dir/api/core/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestConvertAICatalogToOASF_EmbedsDocument(t *testing.T) {
	t.Parallel()

	raw := `{
		"specVersion": "1.0",
		"host": {"displayName": "Example", "identifier": "https://example.com"},
		"entries": [
			{
				"identifier": "urn:example:agent",
				"displayName": "Agent",
				"type": "application/a2a-agent-card+json",
				"url": "https://example.com/card.json",
				"digest": "sha256:ab",
				"representativeQueries": ["q"]
			},
			{
				"identifier": "urn:example:mcp",
				"displayName": "MCP",
				"type": "application/mcp-server-card+json",
				"data": {"name": "mcp"}
			}
		]
	}`
	doc := catalogDocument(t, raw)

	record, err := NewTransformer(false, []string{"Ada"}, "1.0.0").convertAICatalogToOASF(doc, []byte(raw), "")
	require.NoError(t, err)

	decoded, err := record.Decode()
	require.NoError(t, err)
	assert.Equal(t, "Example", decoded.GetName())
	assert.Equal(t, defaultCatalogVersion, decoded.GetVersion())
	// The integration/ai_catalog module first appears in schema 1.2.0.
	assert.Equal(t, "1.2.0", decoded.GetSchemaVersion())
	assert.Equal(t, []string{"Ada"}, decoded.GetAuthors())
	assert.Equal(t, "AI Catalog published by Example", decoded.GetDescription())
	_, err = time.Parse(time.RFC3339, decoded.GetCreatedAt())
	require.NoError(t, err)

	require.Len(t, decoded.GetModules(), 1)
	module := decoded.GetModules()[0]
	assert.Equal(t, aiCatalogModuleName, module.GetName())
	assert.Equal(t, "1.0", module.GetData()["spec_version"])
	assert.Equal(t, []any{"sha256:ab"}, module.GetData()["entry_digests"])
	assert.NotContains(t, module.GetData(), "entry_types")
	assert.Equal(t, catalogv1.CatalogMediaType, module.GetArtifactMediaType())

	// The artifact embeds the document's bytes as published, and its digest and size are theirs.
	artifact := moduleArtifact(t, record)
	assert.NotContains(t, artifact.GetFields(), "json")

	embedded, err := base64.StdEncoding.DecodeString(artifact.GetFields()["data"].GetStringValue())
	require.NoError(t, err)
	assert.Equal(t, raw, string(embedded))

	sum := sha256.Sum256([]byte(raw))
	assert.Equal(t, "sha256:"+hex.EncodeToString(sum[:]), artifact.GetFields()["digest"].GetStringValue())
	assert.Equal(t, len(raw), int(artifact.GetFields()["size"].GetNumberValue()))

	stored := catalogDocument(t, string(embedded))

	assert.Equal(t, "1.0", stored.GetFields()["specVersion"].GetStringValue())
	entries := stored.GetFields()["entries"].GetListValue().GetValues()
	require.Len(t, entries, 2)
	assert.Equal(t, "https://example.com/card.json", entries[0].GetStructValue().GetFields()["url"].GetStringValue())
	assert.Equal(t, "sha256:ab", entries[0].GetStructValue().GetFields()["digest"].GetStringValue())
	queries := entries[0].GetStructValue().GetFields()["representativeQueries"].GetListValue().GetValues()
	require.Len(t, queries, 1)
	assert.Equal(t, "q", queries[0].GetStringValue())
	assert.Equal(t, "mcp", entries[1].GetStructValue().GetFields()["data"].GetStructValue().GetFields()["name"].GetStringValue())
}

func TestConvertAICatalogToOASF_UsesHostIdentifier(t *testing.T) {
	t.Parallel()

	doc := catalogDocument(t, `{
		"specVersion": "1.2",
		"host": {"displayName": "", "identifier": "https://example.com"}
	}`)

	record, err := NewTransformer(false, nil, "1.0.0").convertAICatalogToOASF(doc, nil, "")
	require.NoError(t, err)

	decoded, err := record.Decode()
	require.NoError(t, err)
	assert.Equal(t, "https://example.com", decoded.GetName())
	assert.Equal(t, []string{defaultCatalogAuthor}, decoded.GetAuthors())
	assert.Equal(t, "1.2", decoded.GetModules()[0].GetData()["spec_version"])
	assert.NotContains(t, decoded.GetModules()[0].GetData(), "entry_types")
	assert.NotContains(t, decoded.GetModules()[0].GetData(), "entry_digests")
}

func TestConvertAICatalogToOASF_IndexesDistinctEntryDigests(t *testing.T) {
	t.Parallel()

	doc := catalogDocument(t, `{
		"specVersion": "1.0",
		"host": {"identifier": "https://example.com"},
		"entries": [
			{"identifier": "a", "type": "t", "digest": "sha256:bb"},
			{"identifier": "b", "type": "t"},
			{"identifier": "c", "type": "t", "digest": "sha256:aa"},
			{"identifier": "d", "type": "t", "digest": "sha256:bb"}
		]
	}`)

	record, err := NewTransformer(false, nil, "1.0.0").convertAICatalogToOASF(doc, nil, "")
	require.NoError(t, err)

	decoded, err := record.Decode()
	require.NoError(t, err)
	assert.Equal(t, []any{"sha256:bb", "sha256:aa"}, decoded.GetModules()[0].GetData()["entry_digests"])
}

func TestCatalogSchemaVersion(t *testing.T) {
	t.Parallel()

	for configured, want := range map[string]string{
		"":          "1.2.0",
		"1.0.0":     "1.2.0",
		"1.1.0":     "1.2.0",
		"1.2.0-dev": "1.2.0",
		"1.2.0":     "1.2.0",
		"1.3.0":     "1.3.0",
		"not-a-ver": "1.2.0",
	} {
		assert.Equal(t, want, catalogSchemaVersion(configured), configured)
	}
}

func TestConvertAICatalogToOASF_EncodesADocumentWithoutRawBytes(t *testing.T) {
	t.Parallel()

	doc := catalogDocument(t, `{"specVersion": "1.0", "host": {"identifier": "https://example.com"}, "entries": []}`)

	record, err := NewTransformer(false, nil, "").convertAICatalogToOASF(doc, nil, "")
	require.NoError(t, err)

	embedded, err := base64.StdEncoding.DecodeString(moduleArtifact(t, record).GetFields()["data"].GetStringValue())
	require.NoError(t, err)

	want, err := json.Marshal(doc.AsMap())
	require.NoError(t, err)
	assert.Equal(t, string(want), string(embedded))
}

func TestConvertAICatalogToOASF_RequiresHost(t *testing.T) {
	t.Parallel()

	doc := catalogDocument(t, `{"specVersion": "1.0", "entries": []}`)

	_, err := NewTransformer(false, nil, "1.0.0").convertAICatalogToOASF(doc, nil, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no host")
}

func TestConvertAICatalogToOASF_UsesFileNameWhenHostIsMissing(t *testing.T) {
	t.Parallel()

	doc := catalogDocument(t, `{"specVersion": "1.0", "entries": []}`)

	record, err := NewTransformer(false, nil, "1.0.0").convertAICatalogToOASF(doc, nil, "clairvoyance.fyi")
	require.NoError(t, err)

	decoded, err := record.Decode()
	require.NoError(t, err)
	assert.Equal(t, "clairvoyance.fyi", decoded.GetName())
}

func TestAICatalogSourceItemNameVersion(t *testing.T) {
	t.Parallel()

	doc := catalogDocument(t, `{
		"specVersion": "1.0",
		"host": {"displayName": "Example"}
	}`)
	assert.Equal(t, "Example@"+defaultCatalogVersion, types.AICatalogSourceItem(doc).NameVersion())

	missing := catalogDocument(t, `{"specVersion": "1.0"}`)
	item := types.AICatalogSourceItem(missing)
	item.FallbackName = "clairvoyance.fyi"
	assert.Equal(t, "clairvoyance.fyi@"+defaultCatalogVersion, item.NameVersion())
}

func catalogDocument(t *testing.T, raw string) *structpb.Struct {
	t.Helper()

	var document map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &document))

	doc, err := structpb.NewStruct(document)
	require.NoError(t, err)

	return doc
}

func moduleArtifact(t *testing.T, record *corev1.Record) *structpb.Struct {
	t.Helper()

	modules := record.GetData().GetFields()["modules"].GetListValue().GetValues()
	require.Len(t, modules, 1)

	artifact := modules[0].GetStructValue().GetFields()["artifact"].GetStructValue()
	require.NotNil(t, artifact)

	return artifact
}
