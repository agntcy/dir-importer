// Copyright AGNTCY Contributors (https://github.com/agntcy)
// SPDX-License-Identifier: Apache-2.0

package types

import (
	"encoding/json"
	"fmt"
	"io"
)

// WriteImportRecordsJSONL writes one JSON object per line.
// Each object has "index" and "importStatus" ("imported", "skipped", "failed", or
// "preview"), plus "cid" when the input has one and "error" when it failed.
func WriteImportRecordsJSONL(w io.Writer, records []ImportRecord) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)

	for _, rec := range records {
		if err := enc.Encode(rec); err != nil {
			return fmt.Errorf("failed to encode import record %q: %w", rec.CID, err)
		}
	}

	return nil
}
