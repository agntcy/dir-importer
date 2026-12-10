// Copyright AGNTCY Contributors (https://github.com/agntcy)
// SPDX-License-Identifier: Apache-2.0

package pusher

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/agntcy/dir-importer/types"
	corev1 "github.com/agntcy/dir/api/core/v1"
	searchv1 "github.com/agntcy/dir/api/search/v1"
	"github.com/agntcy/dir/client/streaming"
	"google.golang.org/protobuf/types/known/structpb"
)

type stubClient struct {
	pushFn func(ctx context.Context, record *corev1.Record) (*corev1.RecordRef, error)
}

func (s *stubClient) Push(ctx context.Context, record *corev1.Record) (*corev1.RecordRef, error) {
	if s.pushFn != nil {
		return s.pushFn(ctx, record)
	}

	return &corev1.RecordRef{Cid: "defaultcid"}, nil
}

func (s *stubClient) SearchCIDs(ctx context.Context, req *searchv1.SearchCIDsRequest) (streaming.StreamResult[searchv1.SearchCIDsResponse], error) {
	return nil, errors.New("not implemented")
}

func (s *stubClient) PullBatch(ctx context.Context, recordRefs []*corev1.RecordRef) ([]*corev1.Record, error) {
	return nil, errors.New("not implemented")
}

func recordWithNameVer(name, version string) *corev1.Record {
	return &corev1.Record{
		Data: &structpb.Struct{
			Fields: map[string]*structpb.Value{
				"name":    structpb.NewStringValue(name),
				"version": structpb.NewStringValue(version),
			},
		},
	}
}

func TestClientPusher_Push_Success(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	client := &stubClient{
		pushFn: func(ctx context.Context, record *corev1.Record) (*corev1.RecordRef, error) {
			return &corev1.RecordRef{Cid: "bafygood"}, nil
		},
	}

	p := NewClientPusher(client, false, nil)

	in := make(chan types.StagedRecord, 1)
	in <- types.StagedRecord{Index: 0, Record: recordWithNameVer("a", "1")}

	close(in)

	result := &types.Result{}
	refCh, errCh := p.Push(ctx, in, result)

	var cids []string

	for r := range refCh {
		if r != nil {
			cids = append(cids, r.GetCid())
		}
	}

	for e := range errCh {
		if e != nil {
			t.Fatalf("unexpected err: %v", e)
		}
	}

	if len(cids) != 1 || cids[0] != "bafygood" {
		t.Errorf("refs = %v", cids)
	}

	if len(result.Records) != 1 || result.Records[0].Index != 0 || result.Records[0].CID != "bafygood" || result.Records[0].ImportStatus != types.ImportStatusImported {
		t.Errorf("Records = %+v, want index 0 imported bafygood", result.Records)
	}
}

func TestClientPusher_Push_ErrorContinues(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	calls := 0

	client := &stubClient{
		pushFn: func(ctx context.Context, record *corev1.Record) (*corev1.RecordRef, error) {
			calls++
			if calls == 1 {
				return nil, errors.New("first push failed")
			}

			return &corev1.RecordRef{Cid: "ok"}, nil
		},
	}

	p := NewClientPusher(client, false, nil)

	in := make(chan types.StagedRecord, 2)
	in <- types.StagedRecord{Index: 0, Record: recordWithNameVer("a", "1")}

	in <- types.StagedRecord{Index: 1, Record: recordWithNameVer("b", "1")}

	close(in)

	result := &types.Result{}
	refCh, errCh := p.Push(ctx, in, result)

	var (
		refs int
		errs int
		wg   sync.WaitGroup
	)

	wg.Add(2)

	go func() {
		defer wg.Done()

		for r := range refCh {
			if r != nil && r.GetCid() != "" {
				refs++
			}
		}
	}()

	go func() {
		defer wg.Done()

		for e := range errCh {
			if e != nil {
				errs++
			}
		}
	}()

	wg.Wait()

	if errs != 1 {
		t.Fatalf("errors = %d, want 1", errs)
	}

	if refs != 1 {
		t.Fatalf("refs = %d, want 1", refs)
	}

	if calls != 2 {
		t.Errorf("Push calls = %d, want 2", calls)
	}

	if len(result.Records) != 2 {
		t.Fatalf("len(Records) = %d, want 2", len(result.Records))
	}

	if result.Records[0] != (types.ImportRecord{Index: 0, ImportStatus: types.ImportStatusFailed, Error: "first push failed"}) {
		t.Errorf("Records[0] = %+v, want index 0 failed", result.Records[0])
	}

	if result.Records[1] != (types.ImportRecord{Index: 1, CID: "ok", ImportStatus: types.ImportStatusImported}) {
		t.Errorf("Records[1] = %+v, want index 1 imported ok", result.Records[1])
	}
}

func TestClientPusher_Push_SignErrorNonFatal(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	client := &stubClient{
		pushFn: func(ctx context.Context, record *corev1.Record) (*corev1.RecordRef, error) {
			return &corev1.RecordRef{Cid: "cid1"}, nil
		},
	}

	signErr := errors.New("sign failed")

	p := NewClientPusher(client, false, func(ctx context.Context, cid string) error {
		return signErr
	})

	in := make(chan types.StagedRecord, 1)
	in <- types.StagedRecord{Index: 4, Record: recordWithNameVer("a", "1")}

	close(in)

	result := &types.Result{}
	refCh, errCh := p.Push(ctx, in, result)

	var (
		refs       int
		signErrors int
		wg         sync.WaitGroup
	)

	wg.Add(2)

	go func() {
		defer wg.Done()

		for r := range refCh {
			if r != nil && r.GetCid() != "" {
				refs++
			}
		}
	}()

	go func() {
		defer wg.Done()

		for e := range errCh {
			if e != nil {
				signErrors++
			}
		}
	}()

	wg.Wait()

	if refs != 1 {
		t.Errorf("refs = %d, want 1", refs)
	}

	if signErrors != 1 {
		t.Errorf("sign errors = %d, want 1", signErrors)
	}

	if result.FailedCount != 1 {
		t.Errorf("FailedCount = %d, want 1", result.FailedCount)
	}

	if len(result.Records) != 1 || result.Records[0].Index != 4 || result.Records[0].CID != "cid1" || result.Records[0].ImportStatus != types.ImportStatusImported {
		t.Errorf("Records = %+v, want index 4 imported cid1", result.Records)
	}
}

func TestExtractNameVersion(t *testing.T) {
	t.Parallel()

	nv, err := ExtractNameVersion(recordWithNameVer("x", "y"))
	if err != nil {
		t.Fatal(err)
	}

	if nv != "x@y" {
		t.Errorf("got %q", nv)
	}

	_, err = ExtractNameVersion(nil)
	if err == nil {
		t.Fatal("expected error for nil record")
	}
}
