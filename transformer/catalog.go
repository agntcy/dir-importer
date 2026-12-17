// Copyright AGNTCY Contributors (https://github.com/agntcy)
// SPDX-License-Identifier: Apache-2.0

package transformer

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	catalogv1 "github.com/agntcy/dir/api/catalog/v1"
	corev1 "github.com/agntcy/dir/api/core/v1"
	"google.golang.org/protobuf/types/known/structpb"
)

const (
	// aiCatalogModuleName is the OASF module whose artifact.json holds the catalog document.
	aiCatalogModuleName = "integration/ai_catalog"

	// defaultCatalogVersion is the record version. A catalog document has no version of its own.
	defaultCatalogVersion = "v1.0.0"

	// defaultCatalogAuthor is used when the importer was not given authors.
	defaultCatalogAuthor = "Unknown"
)

// aiCatalogSince is the first OASF schema version with the integration/ai_catalog module.
var aiCatalogSince = semver.MustParse("1.2.0")

// convertAICatalogToOASF builds one OASF record for one AI Catalog document.
// The integration/ai_catalog module artifact embeds raw, the document's bytes as
// published, so its digest and size describe exactly the bytes a reader gets from the
// publisher and from this record's export. Without raw, the document is encoded once.
func (t *Transformer) convertAICatalogToOASF(doc *structpb.Struct, raw []byte, fallback string) (*corev1.Record, error) {
	if doc == nil {
		return nil, fmt.Errorf("AI Catalog source item missing document")
	}

	name, err := catalogRecordName(doc, fallback)
	if err != nil {
		return nil, err
	}

	payload := raw
	if len(payload) == 0 {
		payload, err = json.Marshal(doc.AsMap())
		if err != nil {
			return nil, fmt.Errorf("encode AI Catalog: %w", err)
		}
	}

	sum := sha256.Sum256(payload)

	moduleData := map[string]any{
		"spec_version": structString(doc, "specVersion"),
	}
	if digests := catalogEntryDigests(doc); len(digests) > 0 {
		moduleData["entry_digests"] = digests
	}

	data, err := structpb.NewStruct(map[string]any{
		"name":           name,
		"version":        defaultCatalogVersion,
		"schema_version": catalogSchemaVersion(t.schemaVersion),
		"description":    "AI Catalog published by " + name,
		"authors":        catalogAuthors(t.authors),
		"created_at":     time.Now().UTC().Format(time.RFC3339),
		"modules": []any{
			map[string]any{
				"name": aiCatalogModuleName,
				"data": moduleData,
				"artifact": map[string]any{
					"media_type": catalogv1.CatalogMediaType,
					"digest":     "sha256:" + hex.EncodeToString(sum[:]),
					"size":       len(payload),
					"data":       base64.StdEncoding.EncodeToString(payload),
				},
			},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("build OASF record: %w", err)
	}

	record := &corev1.Record{Data: data}
	if _, err := record.Decode(); err != nil {
		return nil, fmt.Errorf("invalid OASF record %s@%s: %w", name, defaultCatalogVersion, err)
	}

	return record, nil
}

func catalogRecordName(doc *structpb.Struct, fallback string) (string, error) {
	host := nestedStruct(doc, "host")

	if name := structString(host, "displayName"); name != "" {
		return name, nil
	}

	if id := structString(host, "identifier"); id != "" {
		return id, nil
	}

	// A catalog can be minimal and omit host. The file name is the domain the
	// document was fetched from, so the Directory record still has a name.
	if name := strings.TrimSpace(fallback); name != "" {
		return name, nil
	}

	if host == nil {
		return "", fmt.Errorf("catalog has no host")
	}

	return "", fmt.Errorf("catalog host has no display name")
}

func nestedStruct(doc *structpb.Struct, key string) *structpb.Struct {
	if doc == nil {
		return nil
	}

	return doc.GetFields()[key].GetStructValue()
}

func structString(doc *structpb.Struct, key string) string {
	if doc == nil {
		return ""
	}

	return strings.TrimSpace(doc.GetFields()[key].GetStringValue())
}

func catalogAuthors(authors []string) []any {
	if len(authors) == 0 {
		authors = []string{defaultCatalogAuthor}
	}

	out := make([]any, len(authors))
	for i, author := range authors {
		out[i] = author
	}

	return out
}

// catalogSchemaVersion returns the configured schema version, or the first one with the
// integration/ai_catalog module when the configured one predates it or does not parse.
func catalogSchemaVersion(configured string) string {
	if v, err := semver.NewVersion(configured); err == nil && !v.LessThan(aiCatalogSince) {
		return configured
	}

	return aiCatalogSince.Original()
}

// catalogEntryDigests returns the distinct non-empty entry digests in document order.
func catalogEntryDigests(doc *structpb.Struct) []any {
	var digests []any

	seen := map[string]bool{}

	for _, entry := range doc.GetFields()["entries"].GetListValue().GetValues() {
		digest := structString(entry.GetStructValue(), "digest")
		if digest == "" || seen[digest] {
			continue
		}

		seen[digest] = true
		digests = append(digests, digest)
	}

	return digests
}
