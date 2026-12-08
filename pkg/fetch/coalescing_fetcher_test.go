package fetch_test

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"sync"
	"testing"
	"time"

	remoteasset "github.com/bazelbuild/remote-apis/build/bazel/remote/asset/v1"
	remoteexecution "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"github.com/buildbarn/bb-remote-asset/pkg/fetch"
	"github.com/buildbarn/bb-remote-asset/pkg/qualifier"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type fetchResult struct {
	response *remoteasset.FetchBlobResponse
	err      error
}

// blockingFetcher holds every FetchBlob call until the test sends it a
// result, or until the call's context is cancelled.
type blockingFetcher struct {
	lock      sync.Mutex
	calls     int
	started   chan *remoteasset.FetchBlobRequest
	results   chan fetchResult
	cancelled chan struct{}
}

func newBlockingFetcher() *blockingFetcher {
	return &blockingFetcher{
		started:   make(chan *remoteasset.FetchBlobRequest, 10),
		results:   make(chan fetchResult, 10),
		cancelled: make(chan struct{}, 10),
	}
}

func (f *blockingFetcher) FetchBlob(ctx context.Context, req *remoteasset.FetchBlobRequest) (*remoteasset.FetchBlobResponse, error) {
	f.lock.Lock()
	f.calls++
	f.lock.Unlock()
	f.started <- req
	select {
	case r := <-f.results:
		return r.response, r.err
	case <-ctx.Done():
		f.cancelled <- struct{}{}
		return nil, ctx.Err()
	}
}

func (f *blockingFetcher) FetchDirectory(ctx context.Context, req *remoteasset.FetchDirectoryRequest) (*remoteasset.FetchDirectoryResponse, error) {
	return nil, status.Error(codes.Unimplemented, "not used")
}

func (f *blockingFetcher) CheckQualifiers(qualifiers qualifier.Set) qualifier.Set {
	return qualifier.NewSet(nil)
}

func (f *blockingFetcher) callCount() int {
	f.lock.Lock()
	defer f.lock.Unlock()
	return f.calls
}

func okResponse(uri string, digest *remoteexecution.Digest) fetchResult {
	return fetchResult{response: &remoteasset.FetchBlobResponse{
		Status:     status.New(codes.OK, "Success!").Proto(),
		Uri:        uri,
		BlobDigest: digest,
	}}
}

type fetchOutcome struct {
	response *remoteasset.FetchBlobResponse
	err      error
}

func fetchAsync(ctx context.Context, fetcher fetch.Fetcher, req *remoteasset.FetchBlobRequest) chan fetchOutcome {
	out := make(chan fetchOutcome, 1)
	go func() {
		response, err := fetcher.FetchBlob(ctx, req)
		out <- fetchOutcome{response: response, err: err}
	}()
	return out
}

func waitForWaiters(t *testing.T, fetcher fetch.Fetcher, req *remoteasset.FetchBlobRequest, n int) {
	require.Eventually(t, func() bool {
		return fetch.CoalescingFetcherWaiters(fetcher, req) == n
	}, 5*time.Second, time.Millisecond)
}

func TestCoalescingFetcher(t *testing.T) {
	ctx := context.Background()

	blobDigest := &remoteexecution.Digest{Hash: "d0d829c4c0ce64787cb1c998a9c29a109f8ed005633132fda4f29982487b04db", SizeBytes: 123}
	hashBytes, err := hex.DecodeString(blobDigest.Hash)
	require.NoError(t, err)
	checksum := &remoteasset.Qualifier{Name: "checksum.sri", Value: "sha256-" + base64.StdEncoding.EncodeToString(hashBytes)}
	request := func(uri string, qualifiers ...*remoteasset.Qualifier) *remoteasset.FetchBlobRequest {
		return &remoteasset.FetchBlobRequest{Uris: []string{uri}, Qualifiers: qualifiers}
	}

	t.Run("SameChecksumOtherURIsShareOneFetch", func(t *testing.T) {
		base := newBlockingFetcher()
		fetcher := fetch.NewCoalescingFetcher(base)
		first := request("https://example.com/a?sig=1", checksum)
		second := request("https://example.com/a?sig=2", checksum)

		firstOut := fetchAsync(ctx, fetcher, first)
		<-base.started
		secondOut := fetchAsync(ctx, fetcher, second)
		waitForWaiters(t, fetcher, first, 2)
		base.results <- okResponse(first.Uris[0], blobDigest)

		r1, r2 := <-firstOut, <-secondOut
		require.NoError(t, r1.err)
		require.NoError(t, r2.err)
		require.Equal(t, first.Uris[0], r1.response.Uri)
		require.Equal(t, second.Uris[0], r2.response.Uri)
		require.Equal(t, blobDigest.Hash, r2.response.BlobDigest.Hash)
		require.Equal(t, 1, base.callCount())
	})

	t.Run("SameURIWithoutChecksumShareOneFetch", func(t *testing.T) {
		base := newBlockingFetcher()
		fetcher := fetch.NewCoalescingFetcher(base)
		req := request("https://example.com/b")

		firstOut := fetchAsync(ctx, fetcher, req)
		<-base.started
		secondOut := fetchAsync(ctx, fetcher, req)
		waitForWaiters(t, fetcher, req, 2)
		base.results <- okResponse(req.Uris[0], blobDigest)

		require.NoError(t, (<-firstOut).err)
		require.NoError(t, (<-secondOut).err)
		require.Equal(t, 1, base.callCount())
	})

	t.Run("OtherURIsWithoutChecksumDoNotShare", func(t *testing.T) {
		base := newBlockingFetcher()
		fetcher := fetch.NewCoalescingFetcher(base)

		firstOut := fetchAsync(ctx, fetcher, request("https://example.com/c?sig=1"))
		secondOut := fetchAsync(ctx, fetcher, request("https://example.com/c?sig=2"))
		<-base.started
		<-base.started
		base.results <- okResponse("", blobDigest)
		base.results <- okResponse("", blobDigest)

		require.NoError(t, (<-firstOut).err)
		require.NoError(t, (<-secondOut).err)
		require.Equal(t, 2, base.callCount())
	})

	t.Run("JoinerFetchesOnItsOwnAfterSharedFailure", func(t *testing.T) {
		base := newBlockingFetcher()
		fetcher := fetch.NewCoalescingFetcher(base)
		first := request("https://example.com/d?sig=expired", checksum)
		second := request("https://example.com/d?sig=fresh", checksum)

		firstOut := fetchAsync(ctx, fetcher, first)
		<-base.started
		secondOut := fetchAsync(ctx, fetcher, second)
		waitForWaiters(t, fetcher, first, 2)
		base.results <- fetchResult{err: status.Error(codes.NotFound, "403 Forbidden")}

		r1 := <-firstOut
		require.Equal(t, codes.NotFound, status.Code(r1.err))
		retried := <-base.started
		require.Equal(t, second.Uris, retried.Uris)
		base.results <- okResponse(second.Uris[0], blobDigest)
		r2 := <-secondOut
		require.NoError(t, r2.err)
		require.Equal(t, 2, base.callCount())
	})

	t.Run("JoinerFetchesOnItsOwnAfterChecksumMismatch", func(t *testing.T) {
		base := newBlockingFetcher()
		fetcher := fetch.NewCoalescingFetcher(base)
		first := request("https://example.com/e?sig=1", checksum)
		second := request("https://example.com/e?sig=2", checksum)
		otherDigest := &remoteexecution.Digest{Hash: "8d4a8c4e1fa5df6ca8cbbe2a6d6f9b6b8f0b1d1f0e6b8f1d1f0e6b8f1d1f0e6b", SizeBytes: 123}

		firstOut := fetchAsync(ctx, fetcher, first)
		<-base.started
		secondOut := fetchAsync(ctx, fetcher, second)
		waitForWaiters(t, fetcher, first, 2)
		base.results <- okResponse(first.Uris[0], otherDigest)

		require.NoError(t, (<-firstOut).err)
		<-base.started
		base.results <- okResponse(second.Uris[0], blobDigest)
		r2 := <-secondOut
		require.NoError(t, r2.err)
		require.Equal(t, blobDigest.Hash, r2.response.BlobDigest.Hash)
		require.Equal(t, 2, base.callCount())
	})

	t.Run("CancelledRequestLeavesSharedFetchRunning", func(t *testing.T) {
		base := newBlockingFetcher()
		fetcher := fetch.NewCoalescingFetcher(base)
		req := request("https://example.com/f", checksum)

		firstCtx, cancelFirst := context.WithCancel(ctx)
		firstOut := fetchAsync(firstCtx, fetcher, req)
		<-base.started
		secondOut := fetchAsync(ctx, fetcher, req)
		waitForWaiters(t, fetcher, req, 2)

		cancelFirst()
		require.Equal(t, codes.Canceled, status.Code((<-firstOut).err))
		waitForWaiters(t, fetcher, req, 1)
		base.results <- okResponse(req.Uris[0], blobDigest)
		require.NoError(t, (<-secondOut).err)
		require.Equal(t, 1, base.callCount())
		require.Empty(t, base.cancelled)
	})

	t.Run("LastCancelledRequestStopsFetch", func(t *testing.T) {
		base := newBlockingFetcher()
		fetcher := fetch.NewCoalescingFetcher(base)
		req := request("https://example.com/g", checksum)

		reqCtx, cancel := context.WithCancel(ctx)
		out := fetchAsync(reqCtx, fetcher, req)
		<-base.started
		cancel()
		require.Equal(t, codes.Canceled, status.Code((<-out).err))
		<-base.cancelled

		// A later request starts a fresh fetch instead of joining the
		// cancelled one.
		nextOut := fetchAsync(ctx, fetcher, req)
		<-base.started
		base.results <- okResponse(req.Uris[0], blobDigest)
		require.NoError(t, (<-nextOut).err)
		require.Equal(t, 2, base.callCount())
	})
}
