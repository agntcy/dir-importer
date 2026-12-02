// Copyright AGNTCY Contributors (https://github.com/agntcy)
// SPDX-License-Identifier: Apache-2.0

package transformer

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	catalogv1 "github.com/agntcy/dir/api/catalog/v1"
	corev1 "github.com/agntcy/dir/api/core/v1"
	"google.golang.org/protobuf/encoding/protojson"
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

// convertAICatalogToOASF builds one OASF record for one AI Catalog document.
// The document is stored in the integration/ai_catalog module artifact.
func (t *Transformer) convertAICatalogToOASF(doc *catalogv1.AICatalog, fallback string) (*corev1.Record, error) {
	if doc == nil {
		return nil, fmt.Errorf("AI Catalog source item missing document")
	}

	name, err := catalogRecordName(doc, fallback)
	if err != nil {
		return nil, err
	}

	// protojson output changes across builds (insignificant whitespace). Parse it
	// and hash the encoding/json form, the same normalization Record CIDs use.
	payload, err := protojson.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("encode AI Catalog: %w", err)
	}

	var document map[string]any
	if err := json.Unmarshal(payload, &document); err != nil {
		return nil, fmt.Errorf("encode AI Catalog: %w", err)
	}

	canonical, err := json.Marshal(document)
	if err != nil {
		return nil, fmt.Errorf("encode AI Catalog: %w", err)
	}

	sum := sha256.Sum256(canonical)

	data, err := structpb.NewStruct(map[string]any{
		"name":           name,
		"version":        defaultCatalogVersion,
		"schema_version": t.schemaVersion,
		"description":    "AI Catalog published by " + name,
		"authors":        catalogAuthors(t.authors),
		"created_at":     time.Now().UTC().Format(time.RFC3339),
		"modules": []any{
			map[string]any{
				"name": aiCatalogModuleName,
				"data": map[string]any{
					"spec_version": strings.TrimSpace(doc.GetSpecVersion()),
				},
				"artifact": map[string]any{
					"media_type": catalogv1.CatalogMediaType,
					"digest":     "sha256:" + hex.EncodeToString(sum[:]),
					"size":       len(canonical),
					"json":       document,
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

func catalogRecordName(doc *catalogv1.AICatalog, fallback string) (string, error) {
	host := doc.GetHost()

	if name := strings.TrimSpace(host.GetDisplayName()); name != "" {
		return name, nil
	}

	if id := strings.TrimSpace(host.GetIdentifier()); id != "" {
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
