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

func TestResult_IncrementFailedCount_nil(t *testing.T) {
	t.Parallel()

	var r *Result
	r.IncrementFailedCount() // must not panic
	r.RecordFailure(0, nil)
}

func TestResult_RecordFailure(t *testing.T) {
	t.Parallel()

	r := &Result{}
	r.RecordFailure(1, boomError{})

	if r.FailedCount != 1 {
		t.Errorf("FailedCount = %d, want 1", r.FailedCount)
	}

	if len(r.Records) != 1 || r.Records[0].Index != 1 || r.Records[0].ImportStatus != ImportStatusFailed || r.Records[0].Error != "boom" {
		t.Errorf("Records = %+v, want index 1 failed boom", r.Records)
	}
}

type boomError struct{}

func (boomError) Error() string { return "boom" }
