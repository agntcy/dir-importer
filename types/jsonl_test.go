// Copyright AGNTCY Contributors (https://github.com/agntcy)
// SPDX-License-Identifier: Apache-2.0

package types

import (
	"bytes"
	"strings"
	"testing"
)

func TestWriteImportRecordsJSONL(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	records := []ImportRecord{
		{Index: 0, CID: "bafyimported", ImportStatus: ImportStatusImported},
		{Index: 1, CID: "bafyskipped", ImportStatus: ImportStatusSkipped},
	}

	if err := WriteImportRecordsJSONL(&buf, records); err != nil {
		t.Fatalf("WriteImportRecordsJSONL() err = %v", err)
	}

	got := buf.String()
	want := strings.Join([]string{
		`{"index":0,"cid":"bafyimported","importStatus":"imported"}`,
		`{"index":1,"cid":"bafyskipped","importStatus":"skipped"}`,
		"",
	}, "\n")

	if got != want {
		t.Errorf("WriteImportRecordsJSONL() = %q, want %q", got, want)
	}
}

func TestWriteImportRecordsJSONL_Empty(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	if err := WriteImportRecordsJSONL(&buf, nil); err != nil {
		t.Fatalf("WriteImportRecordsJSONL() err = %v", err)
	}

	if buf.Len() != 0 {
		t.Errorf("WriteImportRecordsJSONL() wrote %q, want empty", buf.String())
	}
}
