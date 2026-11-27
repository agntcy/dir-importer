// Copyright AGNTCY Contributors (https://github.com/agntcy)
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"context"
	"errors"
	"fmt"

	enricherconfig "github.com/agntcy/dir-importer/enricher/config"
	corev1 "github.com/agntcy/dir/api/core/v1"
	searchv1 "github.com/agntcy/dir/api/search/v1"
	"github.com/agntcy/dir/client/streaming"
)

// ImportType identifies what to import and which fetch path to use (registry URL, local file, etc.).
type ImportType string

const (
	// ImportTypeMCPRegistry imports MCP server listings from an HTTP MCP registry (e.g. v0.1 list API).
	ImportTypeMCPRegistry ImportType = "mcp-registry"
	// ImportTypeMCP imports MCP server definition(s) from a local JSON file (one object or an array),
	// or from a directory of such files (see FilePath).
	ImportTypeMCP ImportType = "mcp"
	// ImportTypeA2A imports A2A AgentCard JSON from a local file (one object or an array),
	// or from a directory of such files (see FilePath).
	ImportTypeA2A ImportType = "a2a"
	// ImportTypeAgentSkill imports Agent Skills packages (https://agentskills.io/specification).
	// FilePath must be a skill directory or a root directory whose nested skill directories
	// are discovered recursively.
	// Markdown-only skills (only SKILL.md) are imported as application/agent-skills+md;
	// skills with additional files are imported as application/agent-skills+gzip.
	ImportTypeAgentSkill ImportType = "agent-skill"
	// ImportTypeOASF imports record(s) already in OASF format from a local JSON file
	// (one object or an array), or from a directory of such files (see FilePath).
	// This is the counterpart to --dry-run: the
	// <cid>.record.json files it writes can be reviewed, edited, and re-imported
	// unchanged via this import type instead of switching to the separate push command.
	ImportTypeOASF ImportType = "oasf"
	// ImportTypeAICatalog imports an AI Catalog document (application/ai-catalog+json)
	// from a local JSON file, or from a directory of such files (see FilePath).
	// Each document becomes one OASF record with the document embedded in the
	// integration/ai_catalog module artifact.
	ImportTypeAICatalog ImportType = "ai-catalog"
)

// ClientInterface defines the interface for the DIR client used by importers.
// This allows for easier testing and mocking.
type ClientInterface interface {
	Push(ctx context.Context, record *corev1.Record) (*corev1.RecordRef, error)
	SearchCIDs(ctx context.Context, req *searchv1.SearchCIDsRequest) (streaming.StreamResult[searchv1.SearchCIDsResponse], error)
	PullBatch(ctx context.Context, recordRefs []*corev1.RecordRef) ([]*corev1.Record, error)
}

// SignFunc is a function type for signing records after push.
type SignFunc func(ctx context.Context, cid string) error

// Config contains configuration for an import operation.
type Config struct {
	Type        ImportType // Import kind (--type); see ImportType* constants
	RegistryURL string     // Base URL of the registry (when Type is registry-based)
	// FilePath is the source when Type is file-based. For mcp, a2a, oasf and
	// ai-catalog it is either a JSON file or a directory, in which case every
	// *.json file directly inside it is imported (not recursive). For agent-skill
	// it is a skill directory, or a root whose nested skill directories are found
	// recursively.
	FilePath  string
	Filters   map[string]string // Registry-specific filters
	Limit     int               // Number of records to import (default: 0 for all)
	DryRun    bool              // If true, preview without actually importing
	OutputDir string            // Output directory for dry-run records; when empty, defaults to import-dry-run-<timestamp> in the current working directory
	SignFunc  SignFunc          // Function to sign records (if set, signing is enabled)

	Force bool // If true, push even if record already exists
	Debug bool // If true, enable verbose debug output

	// Authors overrides OASF record authors for imported records (repeatable via --author).
	// When empty, translators derive authors from the source (e.g. SKILL.md metadata).
	Authors []string

	// SchemaVersion sets the OASF schema version written into every translated record.
	// When empty, transformer.DefaultSchemaVersion is used.
	SchemaVersion string

	Enricher enricherconfig.Config // Configuration for the enricher pipeline stage
}

// Validate checks if the configuration is valid.
func (c *Config) Validate() error {
	if c.Type == "" {
		return errors.New("import type is required")
	}

	switch c.Type {
	case ImportTypeMCPRegistry:
		if c.RegistryURL == "" {
			return errors.New("registry URL is required when import type is mcp-registry")
		}
	case ImportTypeMCP, ImportTypeA2A, ImportTypeAgentSkill, ImportTypeOASF, ImportTypeAICatalog:
		if c.FilePath == "" {
			return errors.New("file path is required when import type is mcp, a2a, agent-skill, oasf, or ai-catalog")
		}
	default:
		return fmt.Errorf("unsupported import type: %s", c.Type)
	}

	// Enricher.Validate selects and validates the configured method (Static,
	// Extractor, or LLM) and errors when none is set.
	if err := c.Enricher.Validate(); err != nil {
		return fmt.Errorf("enricher configuration is invalid: %w", err)
	}

	return nil
}
