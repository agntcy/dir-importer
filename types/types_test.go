// Copyright AGNTCY Contributors (https://github.com/agntcy)
// SPDX-License-Identifier: Apache-2.0

package types

import (
	"testing"
)

func TestResult_IncrementFailedCount(t *testing.T) {
	t.Parallel()

	r := &Result{}
	r.IncrementFailedCount()
	r.IncrementFailedCount()

	if r.FailedCount != 2 {
		t.Errorf("FailedCount = %d, want 2", r.FailedCount)
	}
}

func TestResult_Outcomes_SortsByIndex(t *testing.T) {
	t.Parallel()

	r := &Result{}
	r.SetRecord(ImportRecord{Index: 2, CID: "c", ImportStatus: ImportStatusImported})
	r.SetRecord(ImportRecord{Index: 0, ImportStatus: ImportStatusFailed, Error: "boom"})
	r.SetRecord(ImportRecord{Index: 1, CID: "b", ImportStatus: ImportStatusSkipped})

	got := r.Outcomes()
	if len(got) != 3 {
		t.Fatalf("len(Outcomes) = %d, want 3", len(got))
	}

	for i, rec := range got {
		if rec.Index != i {
			t.Errorf("Outcomes[%d].Index = %d, want %d", i, rec.Index, i)
		}
	}
}

func TestResult_Outcomes_Nil(t *testing.T) {
	t.Parallel()

	var r *Result
	if r.Outcomes() != nil {
		t.Fatal("nil Result should return nil outcomes")
	}

	r.SetRecord(ImportRecord{Index: 0}) // must not panic
}

func TestResult_IncrementFailedCount_nil(t *testing.T) {
	t.Parallel()

	var r *Result
	r.IncrementFailedCount() // must not panic
}
