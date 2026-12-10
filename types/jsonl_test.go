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
		{Index: 2, ImportStatus: ImportStatusFailed, Error: "transform error: boom"},
		{Index: 3, CID: "bafypreview", ImportStatus: ImportStatusPreview},
		{Index: 4, ImportStatus: ImportStatusSkipped, Error: "could not calculate the CID of the existing record"},
	}

	if err := WriteImportRecordsJSONL(&buf, records); err != nil {
		t.Fatalf("WriteImportRecordsJSONL() err = %v", err)
	}

	got := buf.String()
	want := strings.Join([]string{
		`{"index":0,"cid":"bafyimported","importStatus":"imported"}`,
		`{"index":1,"cid":"bafyskipped","importStatus":"skipped"}`,
		`{"index":2,"importStatus":"failed","error":"transform error: boom"}`,
		`{"index":3,"cid":"bafypreview","importStatus":"preview"}`,
		`{"index":4,"importStatus":"skipped","error":"could not calculate the CID of the existing record"}`,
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
