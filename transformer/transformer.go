// Copyright AGNTCY Contributors (https://github.com/agntcy)
// SPDX-License-Identifier: Apache-2.0

package transformer

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/agntcy/dir-importer/types"
	corev1 "github.com/agntcy/dir/api/core/v1"
	"github.com/agntcy/oasf-sdk/pkg/translator"
	mcpapiv0 "github.com/modelcontextprotocol/registry/pkg/api/v0"
	"google.golang.org/protobuf/types/known/structpb"
)

// DefaultSchemaVersion is the OASF schema version used when Config.SchemaVersion is empty.
const DefaultSchemaVersion = "1.2.0"

// unknownNameVersion is used in error messages when SourceItem.NameVersion
// cannot derive a "name@version" for a source that failed conversion.
const unknownNameVersion = "(unknown)"

// Transformer implements the pipeline.Transformer interface for MCP, A2A, Agent Skill, and OASF sources.
type Transformer struct {
	debug         bool
	authors       []string
	schemaVersion string
}

// NewTransformer creates a transformer for MCP, A2A, Agent Skill, and OASF pipeline items.
// authors, when non-empty, overrides OASF record authors via translator.WithAuthors.
// schemaVersion sets the OASF schema version; when empty, DefaultSchemaVersion is used.
func NewTransformer(debug bool, authors []string, schemaVersion string) *Transformer {
	if schemaVersion == "" {
		schemaVersion = DefaultSchemaVersion
	}

	return &Transformer{
		debug:         debug,
		authors:       append([]string{}, authors...),
		schemaVersion: schemaVersion,
	}
}

// runTransformStage runs the transformation stage with concurrent workers.
// This is a shared function used by both Pipeline and DryRunPipeline.
// It always tracks the total records it processes (non-duplicates after filtering).
//
//nolint:gocognit // Complexity is acceptable for concurrent pipeline stage
func (t *Transformer) Transform(ctx context.Context, inputCh <-chan types.SourceItem, result *types.Result) (<-chan types.StagedRecord, <-chan error) {
	outputCh := make(chan types.StagedRecord)
	errCh := make(chan error)

	go func() {
		defer close(outputCh)
		defer close(errCh)

		for {
			select {
			case <-ctx.Done():
				return
			case source, ok := <-inputCh:
				if !ok {
					return
				}

				// Track total records processed by this stage
				result.Mu.Lock()
				result.TotalRecords++
				result.Mu.Unlock()

				// Transform the record
				record, err := t.TransformRecord(source)
				if err != nil {
					err = fmt.Errorf("transform error: %w", err)
					result.RecordFailure(source.Index, err)

					select {
					case errCh <- err:
					case <-ctx.Done():
						return
					}

					continue
				}

				// Send transformed record to output channel
				select {
				case outputCh <- types.StagedRecord{Index: source.Index, Record: record}:
				case <-ctx.Done():
					return
				}
			}
		}
	}()

	return outputCh, errCh
}

// TransformRecord converts a pipeline source item (MCP, A2A, or Agent Skill) to OASF format,
// or validates a source item already in OASF format (passthrough).
//
//nolint:gocognit,cyclop // switch per source kind; complexity acceptable
func (t *Transformer) TransformRecord(item types.SourceItem) (*corev1.Record, error) {
	switch item.Kind {
	case types.SourceKindA2A:
		if item.A2A == nil {
			return nil, fmt.Errorf("A2A source item missing AgentCard struct")
		}

		record, err := t.convertA2AToOASF(item.A2A)
		if err != nil {
			nv := item.NameVersion()
			if nv == "" {
				nv = unknownNameVersion
			}

			return nil, fmt.Errorf("failed to convert A2A card %s to OASF: %w", nv, err)
		}

		if t.debug && record.GetData() != nil && record.Data.Fields != nil {
			if dbg, err := json.Marshal(item.A2A.AsMap()); err == nil {
				record.Data.Fields["__a2a_debug_source"] = structpb.NewStringValue(string(dbg))
			}
		}

		return record, nil

	case types.SourceKindAgentSkill:
		if item.Skill == nil {
			return nil, fmt.Errorf("agent skill source item missing skill struct")
		}

		record, err := t.convertAgentSkillToOASF(item.Skill)
		if err != nil {
			nv := item.NameVersion()
			if nv == "" {
				nv = unknownNameVersion
			}

			return nil, fmt.Errorf("failed to convert agent skill %s to OASF: %w", nv, err)
		}

		// Do not attach __agentskill_debug_source: server-side OASF validation rejects unknown record fields.

		return record, nil

	case types.SourceKindMCP:
		record, err := t.convertMCPToOASF(item.MCP, item.MCPRaw)
		if err != nil {
			return nil, fmt.Errorf("failed to convert server %s:%s to OASF: %w",
				item.MCP.Server.Name, item.MCP.Server.Version, err)
		}

		// Attach MCP source for debugging push failures
		if t.debug && record.GetData() != nil && record.Data.Fields != nil {
			if mcpBytes, err := json.Marshal(item.MCP.Server); err == nil {
				record.Data.Fields["__mcp_debug_source"] = structpb.NewStringValue(string(mcpBytes))
			}
		}

		return record, nil

	case types.SourceKindAICatalog:
		record, err := t.convertAICatalogToOASF(item.Catalog, item.CatalogRaw, item.FallbackName)
		if err != nil {
			nv := item.NameVersion()
			if nv == "" {
				nv = unknownNameVersion
			}

			return nil, fmt.Errorf("failed to convert AI Catalog %s to OASF: %w", nv, err)
		}

		return record, nil

	case types.SourceKindOASF:
		if item.OASF == nil {
			return nil, fmt.Errorf("OASF source item missing record struct")
		}

		// Passthrough/validator: the input is already in target schema, so there is
		// nothing to convert. Decode confirms the record is well-formed OASF before
		// it is allowed further into the pipeline (dedup, enrich, scan, push).
		record := &corev1.Record{Data: item.OASF}

		if _, err := record.Decode(); err != nil {
			nv := item.NameVersion()
			if nv == "" {
				nv = unknownNameVersion
			}

			return nil, fmt.Errorf("invalid OASF record %s: %w", nv, err)
		}

		return record, nil

	default:
		return nil, fmt.Errorf("unknown source kind: %v", item.Kind)
	}
}

func (t *Transformer) translatorOptions() []translator.TranslatorOption {
	opts := []translator.TranslatorOption{translator.WithVersion(t.schemaVersion)}
	if len(t.authors) > 0 {
		opts = append(opts, translator.WithAuthors(t.authors))
	}

	return opts
}

// convertAgentSkillToOASF converts a parsed Agent Skill payload to an OASF record.
func (t *Transformer) convertAgentSkillToOASF(skill *structpb.Struct) (*corev1.Record, error) {
	opts := t.translatorOptions()

	var (
		data *structpb.Struct
		err  error
	)

	if hasSkillArchive(skill) {
		data, err = translator.SkillBundleToRecord(skill, opts...)
		if err != nil {
			return nil, fmt.Errorf("SkillBundleToRecord: %w", err)
		}
	} else {
		data, err = translator.SkillMarkdownToRecord(skill, opts...)
		if err != nil {
			return nil, fmt.Errorf("SkillMarkdownToRecord: %w", err)
		}
	}

	return &corev1.Record{Data: data}, nil
}

func hasSkillArchive(skill *structpb.Struct) bool {
	if skill == nil {
		return false
	}

	v, ok := skill.GetFields()["skillArchive"]
	if !ok {
		return false
	}

	return strings.TrimSpace(v.GetStringValue()) != ""
}

func (t *Transformer) convertA2AToOASF(card *structpb.Struct) (*corev1.Record, error) {
	recordStruct, err := translator.A2AToRecord(card, t.translatorOptions()...)
	if err != nil {
		return nil, fmt.Errorf("A2AToRecord: %w", err)
	}

	return &corev1.Record{
		Data: recordStruct,
	}, nil
}

// convertMCPToOASF converts an MCP server response to OASF format.
func (t *Transformer) convertMCPToOASF(response mcpapiv0.ServerResponse, rawServer json.RawMessage) (*corev1.Record, error) {
	server := response.Server

	// Prefer the raw server JSON so nothing is added or dropped; fall back to the typed value.
	serverBytes := []byte(rawServer)
	if len(serverBytes) == 0 {
		var err error

		serverBytes, err = json.Marshal(server)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal server to JSON: %w", err)
		}
	}

	var serverMap map[string]any
	if err := json.Unmarshal(serverBytes, &serverMap); err != nil {
		return nil, fmt.Errorf("failed to unmarshal server JSON to map: %w", err)
	}

	serverStruct, err := structpb.NewStruct(serverMap)
	if err != nil {
		return nil, fmt.Errorf("failed to convert server map to structpb.Struct: %w", err)
	}

	mcpData := &structpb.Struct{
		Fields: map[string]*structpb.Value{
			"server": structpb.NewStructValue(serverStruct),
		},
	}

	// Translate MCP struct to OASF record struct
	recordStruct, err := translator.MCPToRecord(mcpData, t.translatorOptions()...)
	if err != nil {
		// Print MCP source on translation failure
		if mcpBytes, jsonErr := json.MarshalIndent(server, "", "  "); jsonErr == nil {
			fmt.Fprintf(os.Stderr, "\n========================================\n")
			fmt.Fprintf(os.Stderr, "TRANSLATION FAILED for: %s@%s\n", server.Name, server.Version)
			fmt.Fprintf(os.Stderr, "========================================\n")
			fmt.Fprintf(os.Stderr, "MCP Source:\n%s\n", string(mcpBytes))
			fmt.Fprintf(os.Stderr, "========================================\n\n")
			os.Stderr.Sync()
		}

		return nil, fmt.Errorf("failed to convert MCP data to OASF record: %w", err)
	}

	return &corev1.Record{
		Data: recordStruct,
	}, nil
}
