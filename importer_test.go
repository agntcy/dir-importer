// Copyright AGNTCY Contributors (https://github.com/agntcy)
// SPDX-License-Identifier: Apache-2.0

package importer

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agntcy/dir-importer/config"
	enricherconfig "github.com/agntcy/dir-importer/enricher/config"
	"github.com/agntcy/dir-importer/types"
	corev1 "github.com/agntcy/dir/api/core/v1"
	searchv1 "github.com/agntcy/dir/api/search/v1"
	"github.com/agntcy/dir/client/streaming"
	mcpapiv0 "github.com/modelcontextprotocol/registry/pkg/api/v0"
	"google.golang.org/protobuf/types/known/structpb"
)

const fieldName = "name"

// --- Mocks ---

type mockFetcher struct {
	items []types.SourceItem
	err   error
}

func (m *mockFetcher) Fetch(ctx context.Context) (<-chan types.SourceItem, <-chan error) {
	dataCh := make(chan types.SourceItem)
	errCh := make(chan error, 1)

	go func() {
		defer close(dataCh)
		defer close(errCh)

		if m.err != nil {
			errCh <- m.err

			return
		}

		for _, item := range m.items {
			select {
			case dataCh <- item:
			case <-ctx.Done():
				return
			}
		}
	}()

	return dataCh, errCh
}

func mcpSourceItems(servers ...mcpapiv0.ServerResponse) []types.SourceItem {
	out := make([]types.SourceItem, len(servers))
	for i, s := range servers {
		out[i] = types.MCPSourceItem(s)
	}

	return out
}

// passThroughDedup forwards all items (mirrors "no duplicates" dedup).
type passThroughDedup struct{}

func (passThroughDedup) FilterDuplicates(
	ctx context.Context,
	inputCh <-chan types.SourceItem,
	_ *types.Result,
) <-chan types.SourceItem {
	out := make(chan types.SourceItem)

	go func() {
		defer close(out)

		for {
			select {
			case <-ctx.Done():
				return
			case s, ok := <-inputCh:
				if !ok {
					return
				}

				select {
				case out <- s:
				case <-ctx.Done():
					return
				}
			}
		}
	}()

	return out
}

// denyDedup panics if FilterDuplicates is invoked (used to assert Force bypasses dedup).
type denyDedup struct{}

func (denyDedup) FilterDuplicates(
	context.Context,
	<-chan types.SourceItem,
	*types.Result,
) <-chan types.SourceItem {
	panic("FilterDuplicates must not be called when cfg.Force skips dedup")
}

// mockDedupByName skips items whose Server.Name is in duplicates (mirrors dedup accounting).
type mockDedupByName struct {
	duplicates map[string]struct{}
}

func (m *mockDedupByName) FilterDuplicates(
	ctx context.Context,
	inputCh <-chan types.SourceItem,
	result *types.Result,
) <-chan types.SourceItem {
	out := make(chan types.SourceItem)

	go func() {
		defer close(out)

		for {
			select {
			case <-ctx.Done():
				return
			case s, ok := <-inputCh:
				if !ok {
					return
				}

				var name string
				if s.Kind == types.SourceKindMCP {
					name = s.MCP.Server.Name
				}

				if _, dup := m.duplicates[name]; dup {
					result.Mu.Lock()
					result.TotalRecords++
					result.SkippedCount++
					result.Records = append(result.Records, types.ImportRecord{
						Index:        s.Index,
						CID:          "skipped-" + name,
						ImportStatus: types.ImportStatusSkipped,
					})
					result.Mu.Unlock()

					continue
				}

				select {
				case out <- s:
				case <-ctx.Done():
					return
				}
			}
		}
	}()

	return out
}

type mockTransformer struct {
	shouldFail bool
}

func (m *mockTransformer) Transform(
	ctx context.Context,
	inputCh <-chan types.SourceItem,
	result *types.Result,
) (<-chan types.StagedRecord, <-chan error) {
	out := make(chan types.StagedRecord)
	errCh := make(chan error)

	go func() {
		defer close(out)
		defer close(errCh)

		for {
			select {
			case <-ctx.Done():
				return
			case source, ok := <-inputCh:
				if !ok {
					return
				}

				result.Mu.Lock()
				result.TotalRecords++
				result.Mu.Unlock()

				if m.shouldFail {
					err := errors.New("transform failed")
					result.RecordFailure(source.Index, err)

					select {
					case errCh <- err:
					case <-ctx.Done():
						return
					}

					continue
				}

				var name string
				if source.Kind == types.SourceKindMCP {
					name = source.MCP.Server.Name
				}

				rec := &corev1.Record{
					Data: &structpb.Struct{
						Fields: map[string]*structpb.Value{
							fieldName: structpb.NewStringValue(name),
						},
					},
				}

				select {
				case out <- types.StagedRecord{Index: source.Index, Record: rec}:
				case <-ctx.Done():
					return
				}
			}
		}
	}()

	return out, errCh
}

type mockEnricher struct{}

func (mockEnricher) Enrich(
	ctx context.Context,
	inputCh <-chan types.StagedRecord,
	_ *types.Result,
) (<-chan types.StagedRecord, <-chan error) {
	out := make(chan types.StagedRecord)
	errCh := make(chan error)

	go func() {
		defer close(out)
		defer close(errCh)

		for {
			select {
			case <-ctx.Done():
				return
			case staged, ok := <-inputCh:
				if !ok {
					return
				}

				select {
				case out <- staged:
				case <-ctx.Done():
					return
				}
			}
		}
	}()

	return out, errCh
}

type mockPusher struct {
	shouldFail bool
	pushed     []*corev1.Record
}

func (m *mockPusher) Push(ctx context.Context, inputCh <-chan types.StagedRecord, result *types.Result) (<-chan *corev1.RecordRef, <-chan error) {
	refCh := make(chan *corev1.RecordRef)
	errCh := make(chan error)

	go func() {
		defer close(refCh)
		defer close(errCh)

		for staged := range inputCh {
			m.pushed = append(m.pushed, staged.Record)

			if m.shouldFail {
				err := errors.New("push failed")
				result.RecordFailure(staged.Index, err)

				select {
				case errCh <- err:
				case <-ctx.Done():
					return
				}
			} else {
				result.Mu.Lock()
				result.ImportedCount++
				result.ImportedCIDs = append(result.ImportedCIDs, "bafytestcid")
				result.Records = append(result.Records, types.ImportRecord{
					Index:        staged.Index,
					CID:          "bafytestcid",
					ImportStatus: types.ImportStatusImported,
				})
				result.Mu.Unlock()

				select {
				case refCh <- &corev1.RecordRef{Cid: "bafytestcid"}:
				case <-ctx.Done():
					return
				}
			}
		}
	}()

	return refCh, errCh
}

func testServer(name string) mcpapiv0.ServerResponse {
	return mcpapiv0.ServerResponse{
		Server: mcpapiv0.ServerJSON{Name: name, Version: "1"},
	}
}

func testImporter(
	cfg config.Config,
	fetcher types.Fetcher,
	dedup types.DuplicateChecker,
	tr types.Transformer,
	pu types.Pusher,
) *Importer {
	return &Importer{
		cfg:         cfg,
		fetcher:     fetcher,
		dedup:       dedup,
		transformer: tr,
		enricher:    mockEnricher{},
		pusher:      pu,
	}
}

func baseConfig() config.Config {
	return config.Config{
		Force: false,
	}
}

// --- New (wiring) ---

// emptyStreamResult is a streaming.StreamResult that yields no records and no
// error: its done channel is already closed, so dedup cache-building in New()
// completes immediately without a network round-trip.
type emptyStreamResult struct {
	resCh  chan *searchv1.SearchCIDsResponse
	errCh  chan error
	doneCh chan struct{}
}

func newEmptyStreamResult() *emptyStreamResult {
	r := &emptyStreamResult{
		resCh:  make(chan *searchv1.SearchCIDsResponse),
		errCh:  make(chan error, 1),
		doneCh: make(chan struct{}),
	}
	close(r.doneCh)

	return r
}

func (r *emptyStreamResult) ResCh() <-chan *searchv1.SearchCIDsResponse { return r.resCh }
func (r *emptyStreamResult) ErrCh() <-chan error                        { return r.errCh }
func (r *emptyStreamResult) DoneCh() <-chan struct{}                    { return r.doneCh }

// stubClient is a minimal config.ClientInterface returning empty search
// results, enough to let New() build an (empty) dedup cache without a server.
type stubClient struct{}

func (stubClient) Push(context.Context, *corev1.Record) (*corev1.RecordRef, error) {
	return nil, errors.New("not implemented")
}

func (stubClient) SearchCIDs(
	context.Context,
	*searchv1.SearchCIDsRequest,
) (streaming.StreamResult[searchv1.SearchCIDsResponse], error) {
	return newEmptyStreamResult(), nil
}

func (stubClient) PullBatch(context.Context, []*corev1.RecordRef) ([]*corev1.Record, error) {
	return nil, nil
}

// New must wire the OASF import type to the OASF file fetcher and complete the
// rest of the pipeline construction (dedup, enricher, scanner, pusher). The
// file path is not read at construction time, so a non-existent path is fine.
func TestNew_OASF_WiresFetcher(t *testing.T) {
	t.Parallel()

	cfg := baseConfig()
	cfg.Type = config.ImportTypeOASF
	cfg.FilePath = filepath.Join(t.TempDir(), "records.json")
	// Static enrichment avoids standing up the LLM/MCP enrichment path.
	cfg.Enricher = enricherconfig.Config{Static: &enricherconfig.StaticConfig{}}

	imp, err := New(context.Background(), stubClient{}, cfg)
	if err != nil {
		t.Fatalf("New(OASF) err = %v", err)
	}

	if imp == nil {
		t.Fatal("New(OASF) returned a nil importer")
	}
}

// --- Run tests ---

func TestImporter_Run_Success(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	cfg := baseConfig()

	fetcher := &mockFetcher{items: mcpSourceItems(
		testServer("a"),
		testServer("b"),
		testServer("c"),
	)}

	pusher := &mockPusher{}

	imp := testImporter(cfg, fetcher, passThroughDedup{}, &mockTransformer{}, pusher)

	res := imp.Run(ctx)

	if res.ImportedCount != 3 {
		t.Errorf("ImportedCount = %d, want 3", res.ImportedCount)
	}

	if res.TotalRecords != 3 {
		t.Errorf("TotalRecords = %d, want 3", res.TotalRecords)
	}

	if len(pusher.pushed) != 3 {
		t.Errorf("pushed = %d, want 3", len(pusher.pushed))
	}
}

func TestImporter_Run_FetchError(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	cfg := baseConfig()

	fetcher := &mockFetcher{err: errors.New("fetch failed")}
	pusher := &mockPusher{}

	imp := testImporter(cfg, fetcher, passThroughDedup{}, &mockTransformer{}, pusher)

	res := imp.Run(ctx)

	if len(res.Errors) == 0 {
		t.Fatal("expected fetch error in result.Errors")
	}
}

func TestImporter_Run_TransformError(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	cfg := baseConfig()

	fetcher := &mockFetcher{items: mcpSourceItems(testServer("a"))}
	pusher := &mockPusher{}

	imp := testImporter(cfg, fetcher, passThroughDedup{}, &mockTransformer{shouldFail: true}, pusher)

	res := imp.Run(ctx)

	if res.FailedCount != 1 {
		t.Errorf("FailedCount = %d, want 1", res.FailedCount)
	}

	if res.ImportedCount != 0 {
		t.Errorf("ImportedCount = %d, want 0", res.ImportedCount)
	}

	if len(res.Errors) == 0 {
		t.Error("expected transform error")
	}

	if len(res.Records) != 1 {
		t.Fatalf("len(Records) = %d, want 1", len(res.Records))
	}

	if rec := res.Records[0]; rec.Index != 0 || rec.ImportStatus != types.ImportStatusFailed || rec.Error != "transform failed" {
		t.Errorf("Records[0] = %+v, want index 0 failed %q", rec, "transform failed")
	}
}

func TestImporter_Run_PushError(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	cfg := baseConfig()

	fetcher := &mockFetcher{items: mcpSourceItems(
		testServer("a"),
		testServer("b"),
	)}

	pusher := &mockPusher{shouldFail: true}

	imp := testImporter(cfg, fetcher, passThroughDedup{}, &mockTransformer{}, pusher)

	res := imp.Run(ctx)

	if res.FailedCount != 2 {
		t.Errorf("FailedCount = %d, want 2", res.FailedCount)
	}

	if res.ImportedCount != 0 {
		t.Errorf("ImportedCount = %d, want 0", res.ImportedCount)
	}

	if len(res.Errors) != 2 {
		t.Errorf("len(Errors) = %d, want 2", len(res.Errors))
	}

	if len(res.Records) != 2 {
		t.Fatalf("len(Records) = %d, want 2", len(res.Records))
	}

	for i, rec := range res.Records {
		if rec.Index != i || rec.ImportStatus != types.ImportStatusFailed || rec.Error != "push failed" {
			t.Errorf("Records[%d] = %+v, want index %d failed %q", i, rec, i, "push failed")
		}
	}
}

func TestImporter_Run_WithDuplicateChecker(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	cfg := baseConfig()

	fetcher := &mockFetcher{items: mcpSourceItems(
		testServer("item1"),
		testServer("item2"),
		testServer("item3"),
		testServer("item4"),
		testServer("item5"),
	)}

	dedup := &mockDedupByName{
		duplicates: map[string]struct{}{"item2": {}, "item4": {}},
	}

	pusher := &mockPusher{}

	imp := testImporter(cfg, fetcher, dedup, &mockTransformer{}, pusher)

	res := imp.Run(ctx)

	if res.SkippedCount != 2 {
		t.Errorf("SkippedCount = %d, want 2", res.SkippedCount)
	}

	if res.ImportedCount != 3 {
		t.Errorf("ImportedCount = %d, want 3", res.ImportedCount)
	}

	if res.TotalRecords != 5 {
		t.Errorf("TotalRecords = %d, want 5", res.TotalRecords)
	}

	if len(pusher.pushed) != 3 {
		t.Errorf("pushed = %d, want 3", len(pusher.pushed))
	}

	expected := res.SkippedCount + res.ImportedCount + res.FailedCount
	if res.TotalRecords != expected {
		t.Errorf("TotalRecords %d != skipped+imported+failed = %d", res.TotalRecords, expected)
	}

	want := []types.ImportRecord{
		{Index: 0, CID: "bafytestcid", ImportStatus: types.ImportStatusImported},
		{Index: 1, CID: "skipped-item2", ImportStatus: types.ImportStatusSkipped},
		{Index: 2, CID: "bafytestcid", ImportStatus: types.ImportStatusImported},
		{Index: 3, CID: "skipped-item4", ImportStatus: types.ImportStatusSkipped},
		{Index: 4, CID: "bafytestcid", ImportStatus: types.ImportStatusImported},
	}

	if len(res.Records) != len(want) {
		t.Fatalf("len(Records) = %d, want %d", len(res.Records), len(want))
	}

	for i, rec := range res.Records {
		if rec != want[i] {
			t.Errorf("Records[%d] = %+v, want %+v", i, rec, want[i])
		}
	}
}

func TestImporter_Run_Force_BypassesDedup(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	cfg := baseConfig()
	cfg.Force = true

	fetcher := &mockFetcher{items: mcpSourceItems(testServer("x"))}
	pusher := &mockPusher{}

	// If Run incorrectly called FilterDuplicates, denyDedup would panic.
	imp := testImporter(cfg, fetcher, denyDedup{}, &mockTransformer{}, pusher)

	res := imp.Run(ctx)

	if res.ImportedCount != 1 {
		t.Errorf("ImportedCount = %d, want 1", res.ImportedCount)
	}
}

// --- Dry run & directory output ---

func requirePreviewRows(t *testing.T, records []types.ImportRecord, n int) {
	t.Helper()

	if len(records) != n {
		t.Fatalf("len(Records) = %d, want %d", len(records), n)
	}

	for i, rec := range records {
		if rec.Index != i || rec.ImportStatus != types.ImportStatusPreview || rec.CID == "" {
			t.Errorf("Records[%d] = %+v, want index %d preview and a CID", i, rec, i)
		}
	}
}

func TestImporter_DryRun_WritesDefaultOutputDir(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	t.Chdir(dir)

	cfg := baseConfig()

	fetcher := &mockFetcher{items: mcpSourceItems(
		testServer("a"),
		testServer("b"),
	)}

	imp := testImporter(cfg, fetcher, passThroughDedup{}, &mockTransformer{}, &mockPusher{})

	res := imp.DryRun(ctx)

	if res.TotalRecords != 2 {
		t.Errorf("TotalRecords = %d, want 2", res.TotalRecords)
	}

	requirePreviewRows(t, res.Records, 2)

	if res.OutputDir == "" {
		t.Fatal("OutputDir is empty; expected a default to be generated")
	}

	if !strings.HasPrefix(res.OutputDir, "import-dry-run-") {
		t.Errorf("OutputDir = %q, want prefix %q", res.OutputDir, "import-dry-run-")
	}

	// The default directory is created relative to the current working
	// directory; ensure it actually exists and contains one file per record.
	resolvedDir := filepath.Join(dir, res.OutputDir)

	entries, err := os.ReadDir(resolvedDir)
	if err != nil {
		t.Fatalf("ReadDir(%q): %v", resolvedDir, err)
	}

	if len(entries) != 2 {
		t.Errorf("ReadDir(%q) returned %d entries, want 2", resolvedDir, len(entries))
	}

	for _, e := range entries {
		if e.IsDir() {
			t.Errorf("unexpected sub-directory %q in output dir", e.Name())
		}

		if !strings.HasSuffix(e.Name(), ".json") {
			t.Errorf("file %q does not have .json suffix", e.Name())
		}
	}
}

func TestImporter_DryRun_UsesConfiguredOutputDir(t *testing.T) {
	ctx := context.Background()

	root := t.TempDir()
	configured := filepath.Join(root, "nested", "out")

	cfg := baseConfig()
	cfg.OutputDir = configured

	fetcher := &mockFetcher{items: mcpSourceItems(testServer("only"))}

	imp := testImporter(cfg, fetcher, passThroughDedup{}, &mockTransformer{}, &mockPusher{})

	res := imp.DryRun(ctx)

	if res.OutputDir != configured {
		t.Errorf("OutputDir = %q, want %q", res.OutputDir, configured)
	}

	entries, err := os.ReadDir(configured)
	if err != nil {
		t.Fatalf("ReadDir(%q): %v", configured, err)
	}

	if len(entries) != 1 {
		t.Errorf("got %d entries, want 1", len(entries))
	}
}

func TestImporter_DryRun_ForceBypassesDedup(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	t.Chdir(dir)

	cfg := baseConfig()
	cfg.Force = true

	imp := testImporter(
		cfg,
		&mockFetcher{items: mcpSourceItems(testServer("only"))},
		denyDedup{},
		&mockTransformer{},
		&mockPusher{},
	)

	res := imp.DryRun(ctx)

	if res.TotalRecords != 1 {
		t.Errorf("TotalRecords = %d, want 1", res.TotalRecords)
	}
}

func TestImporter_DryRun_WriteFailureSurfacedAsError(t *testing.T) {
	ctx := context.Background()

	// Point the importer at a configured output directory whose parent is a
	// regular file, which makes os.MkdirAll inside writeRecordsToDir fail.
	parent := t.TempDir()

	notADir := filepath.Join(parent, "blocker")
	if err := os.WriteFile(notADir, []byte("x"), 0o600); err != nil {
		t.Fatalf("seed file: %v", err)
	}

	cfg := baseConfig()
	cfg.OutputDir = filepath.Join(notADir, "out")

	imp := testImporter(
		cfg,
		&mockFetcher{items: mcpSourceItems(testServer("a"))},
		passThroughDedup{},
		&mockTransformer{},
		&mockPusher{},
	)

	res := imp.DryRun(ctx)

	found := false

	for _, e := range res.Errors {
		if e != nil && strings.Contains(e.Error(), "failed to write records") {
			found = true

			break
		}
	}

	if !found {
		t.Errorf("expected write-records error, got %#v", res.Errors)
	}
}

// --- writeRecords helpers ---

func recordWithFields(fields map[string]string) *corev1.Record {
	pbFields := make(map[string]*structpb.Value, len(fields))
	for k, v := range fields {
		pbFields[k] = structpb.NewStringValue(v)
	}

	return &corev1.Record{Data: &structpb.Struct{Fields: pbFields}}
}

//nolint:goconst
func TestWriteRecords_OneFilePerRecord(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "out")

	r1 := recordWithFields(map[string]string{fieldName: "server1", "version": "1.0.0"})
	r2 := recordWithFields(map[string]string{fieldName: "server2", "version": "2.0.0"})

	ch := make(chan types.StagedRecord, 2)

	ch <- types.StagedRecord{Index: 0, Record: r1}

	ch <- types.StagedRecord{Index: 1, Record: r2}

	close(ch)

	result := &types.Result{}
	if err := writeRecords(dir, ch, result); err != nil {
		t.Fatalf("writeRecords: %v", err)
	}

	requirePreviewRows(t, result.Records, 2)

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}

	if len(entries) != 2 {
		t.Fatalf("got %d files, want 2", len(entries))
	}

	wantNames := map[string]bool{
		r1.GetCid() + ".record.json": true,
		r2.GetCid() + ".record.json": true,
	}

	for _, e := range entries {
		if !wantNames[e.Name()] {
			t.Errorf("unexpected filename %q (not a CID-derived name)", e.Name())
		}

		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("ReadFile(%q): %v", e.Name(), err)
		}

		var decoded map[string]any
		if err := json.Unmarshal(data, &decoded); err != nil {
			t.Fatalf("Unmarshal(%q): %v\n%s", e.Name(), err, string(data))
		}

		if _, ok := decoded[fieldName]; !ok {
			t.Errorf("file %q missing %q field: %v", e.Name(), fieldName, decoded)
		}
	}
}

// Identical records share a CID and collapse into a single file (natural
// dedup via content addressing).
func TestWriteRecords_IdenticalRecordsDeduplicate(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "out")

	r := recordWithFields(map[string]string{fieldName: "same", "version": "1.0.0"})

	ch := make(chan types.StagedRecord, 2)

	ch <- types.StagedRecord{Index: 0, Record: r}

	ch <- types.StagedRecord{Index: 1, Record: r}

	close(ch)

	if err := writeRecords(dir, ch, nil); err != nil {
		t.Fatalf("writeRecords: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}

	if len(entries) != 1 {
		t.Fatalf("got %d files, want 1 (identical records dedup by CID)", len(entries))
	}

	want := r.GetCid() + ".record.json"
	if entries[0].Name() != want {
		t.Errorf("filename = %q, want %q", entries[0].Name(), want)
	}
}

// Distinct records produce distinct CIDs and therefore distinct filenames
// without any collision-counter machinery.
func TestWriteRecords_DistinctRecordsDistinctFilenames(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "out")

	r1 := recordWithFields(map[string]string{fieldName: "dup", "version": "1.0.0", "extra": "alpha"})
	r2 := recordWithFields(map[string]string{fieldName: "dup", "version": "1.0.0", "extra": "beta"})

	if r1.GetCid() == r2.GetCid() {
		t.Fatalf("test setup: distinct records produced identical CIDs (%q)", r1.GetCid())
	}

	ch := make(chan types.StagedRecord, 2)

	ch <- types.StagedRecord{Index: 0, Record: r1}

	ch <- types.StagedRecord{Index: 1, Record: r2}

	close(ch)

	if err := writeRecords(dir, ch, nil); err != nil {
		t.Fatalf("writeRecords: %v", err)
	}

	got := map[string]bool{}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}

	for _, e := range entries {
		got[e.Name()] = true
	}

	for _, want := range []string{
		r1.GetCid() + ".record.json",
		r2.GetCid() + ".record.json",
	} {
		if !got[want] {
			t.Errorf("missing expected file %q; got %v", want, got)
		}
	}
}

func TestWriteRecords_SkipsNilRecords(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "out")

	ch := make(chan types.StagedRecord, 3)

	ch <- types.StagedRecord{Index: 0}

	ch <- types.StagedRecord{Index: 1, Record: recordWithFields(map[string]string{fieldName: "kept"})}

	ch <- types.StagedRecord{Index: 2}

	close(ch)

	if err := writeRecords(dir, ch, nil); err != nil {
		t.Fatalf("writeRecords: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}

	if len(entries) != 1 {
		t.Errorf("got %d files, want 1 (nils should be skipped)", len(entries))
	}
}

// --- New() enricher-selection tests ---

// stubNewClient implements config.ClientInterface for New() construction tests.
// SearchCIDs returns an immediately-done empty stream so dedup.NewDuplicateChecker succeeds.
type stubNewClient struct{}

func (stubNewClient) Push(_ context.Context, _ *corev1.Record) (*corev1.RecordRef, error) {
	return nil, errors.New("not implemented")
}

func (stubNewClient) SearchCIDs(_ context.Context, _ *searchv1.SearchCIDsRequest) (streaming.StreamResult[searchv1.SearchCIDsResponse], error) {
	// An already-closed doneCh makes SearchCIDs report "no results" immediately,
	// which is all dedup construction needs. resCh/errCh stay open and unread.
	doneCh := make(chan struct{})
	close(doneCh)

	return &stubNewStreamResult{
		resCh:  make(chan *searchv1.SearchCIDsResponse),
		errCh:  make(chan error),
		doneCh: doneCh,
	}, nil
}

func (stubNewClient) PullBatch(_ context.Context, _ []*corev1.RecordRef) ([]*corev1.Record, error) {
	return nil, nil
}

type stubNewStreamResult struct {
	resCh  chan *searchv1.SearchCIDsResponse
	errCh  chan error
	doneCh chan struct{}
}

func (r *stubNewStreamResult) ResCh() <-chan *searchv1.SearchCIDsResponse { return r.resCh }
func (r *stubNewStreamResult) ErrCh() <-chan error                        { return r.errCh }
func (r *stubNewStreamResult) DoneCh() <-chan struct{}                    { return r.doneCh }

// stubExtractor implements enricherconfig.RecordExtractor for New() construction tests.
type stubExtractor struct{}

func (stubExtractor) Extract(_ context.Context, _ string) (enricherconfig.ExtractResult, error) {
	return enricherconfig.ExtractResult{}, nil
}

// TestNew_SelectsExtractorEnricher proves that when an Extractor method is
// configured, New succeeds without any ToolHost/LLM config.
func TestNew_SelectsExtractorEnricher(t *testing.T) {
	t.Parallel()

	// Write a minimal valid MCP JSON file so NewMCPFileFetcher accepts the path.
	dir := t.TempDir()
	mcpFile := filepath.Join(dir, "server.json")

	mcpJSON := `{"name":"test-server","version":"1.0.0"}`
	if err := os.WriteFile(mcpFile, []byte(mcpJSON), 0o600); err != nil {
		t.Fatalf("write temp MCP file: %v", err)
	}

	cfg := config.Config{
		Type:     config.ImportTypeMCP,
		FilePath: mcpFile,
		Enricher: enricherconfig.Config{
			Extractor: &enricherconfig.ExtractorConfig{Extractor: stubExtractor{}},
		},
	}

	imp, err := New(context.Background(), stubNewClient{}, cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if imp == nil {
		t.Fatal("expected a non-nil importer")
	}
}

// A record with no Data has no derivable CID and must surface a per-record
// error rather than silently writing an unnamed file.
func TestWriteRecords_RecordWithoutDataErrors(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "out")

	ch := make(chan types.StagedRecord, 1)

	ch <- types.StagedRecord{Record: &corev1.Record{}}

	close(ch)

	result := &types.Result{}

	err := writeRecords(dir, ch, result)
	if err == nil {
		t.Fatal("expected error for record without derivable CID")
	}

	if !strings.Contains(err.Error(), "CID") {
		t.Errorf("error %q does not mention CID", err.Error())
	}

	if len(result.Records) != 1 || result.Records[0].ImportStatus != types.ImportStatusFailed || result.Records[0].CID != "" {
		t.Errorf("Records = %+v, want one failed row without a CID", result.Records)
	}
}

func TestWriteRecords_MkdirFails(t *testing.T) {
	t.Parallel()

	parent := t.TempDir()
	notADir := filepath.Join(parent, "blocker")

	if err := os.WriteFile(notADir, []byte("x"), 0o600); err != nil {
		t.Fatalf("seed file: %v", err)
	}

	bad := filepath.Join(notADir, "out")

	ch := make(chan types.StagedRecord)
	close(ch)

	err := writeRecords(bad, ch, nil)
	if err == nil {
		t.Fatal("expected error creating directory under a regular file")
	}

	if !strings.Contains(err.Error(), "failed to create output directory") {
		t.Errorf("error %q does not match expected prefix", err.Error())
	}
}

// writeRecord must remove importer-only debug fields before computing the
// CID and marshaling, so dry-run output is consumable by the server (which
// rejects unknown OASF fields) and the filename CID matches the CID of the
// stripped record.
func TestWriteRecords_StripsImportDebugFields(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "out")

	// Record that mimics what the transformer emits for MCP and A2A sources:
	// real OASF fields plus the importer-only __*_debug_source side-channels.
	r := recordWithFields(map[string]string{
		fieldName:            "srv",
		"version":            "1.0.0",
		"__mcp_debug_source": `{"name":"srv","version":"1.0.0"}`,
		"__a2a_debug_source": `{"name":"srv","version":"1.0.0"}`,
	})

	// Snapshot the CID we expect on disk: the CID computed AFTER stripping
	// the debug fields. We compute it here on a separate record with the
	// same surviving fields so that the assertion documents the contract
	// rather than tautologically re-deriving from the mutated record.
	expected := recordWithFields(map[string]string{
		fieldName: "srv",
		"version": "1.0.0",
	})
	expectedCID := expected.GetCid()

	if expectedCID == "" {
		t.Fatal("test setup: expected CID is empty")
	}

	ch := make(chan types.StagedRecord, 1)
	ch <- types.StagedRecord{Record: r}

	close(ch)

	if err := writeRecords(dir, ch, nil); err != nil {
		t.Fatalf("writeRecords: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}

	if len(entries) != 1 {
		t.Fatalf("got %d files, want 1", len(entries))
	}

	wantName := expectedCID + ".record.json"
	if entries[0].Name() != wantName {
		t.Errorf("filename = %q, want %q (CID must be computed AFTER stripping debug fields)", entries[0].Name(), wantName)
	}

	data, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("Unmarshal: %v\n%s", err, string(data))
	}

	for _, banned := range []string{"__mcp_debug_source", "__a2a_debug_source"} {
		if _, ok := decoded[banned]; ok {
			t.Errorf("written file contains importer-only field %q: %v", banned, decoded)
		}
	}

	// Real fields must survive stripping.
	for _, want := range []string{fieldName, "version"} {
		if _, ok := decoded[want]; !ok {
			t.Errorf("written file is missing OASF field %q: %v", want, decoded)
		}
	}
}
