package fetch

import (
	"context"
	"strconv"
	"sync"

	"github.com/buildbarn/bb-remote-asset/pkg/qualifier"
	"github.com/buildbarn/bb-remote-asset/pkg/storage"
	"github.com/buildbarn/bb-storage/pkg/util"

	remoteasset "github.com/bazelbuild/remote-apis/build/bazel/remote/asset/v1"

	"google.golang.org/protobuf/proto"
)

type inFlightBlobFetch struct {
	done     chan struct{}
	response *remoteasset.FetchBlobResponse
	err      error
	waiters  int
	cancel   context.CancelFunc
}

type coalescingFetcher struct {
	fetcher Fetcher

	lock     sync.Mutex
	inFlight map[string]*inFlightBlobFetch
}

// NewCoalescingFetcher creates a decorator that lets concurrent
// FetchBlob requests for the same blob share one fetch from the
// wrapped fetcher, instead of each starting its own.
//
// Requests share a fetch if they carry the same checksum.sri and
// bazel.canonical_id qualifiers, whatever their URIs, or, without
// checksum.sri, the same URIs and non-volatile qualifiers. Both also
// need the same instance name and digest function. A request that
// joins by checksum accepts the shared result only if the blob's digest
// matches the checksum.
//
// The shared fetch runs until it completes or every request waiting on
// it is cancelled. Errors are not shared: a request whose shared fetch
// fails, other than the one that started it, fetches on its own.
//
// FetchDirectory requests are passed through unchanged.
func NewCoalescingFetcher(fetcher Fetcher) Fetcher {
	return &coalescingFetcher{
		fetcher:  fetcher,
		inFlight: map[string]*inFlightBlobFetch{},
	}
}

func (cf *coalescingFetcher) FetchBlob(ctx context.Context, req *remoteasset.FetchBlobRequest) (*remoteasset.FetchBlobResponse, error) {
	key, byChecksum, ok := blobCoalescingKey(req)
	if !ok {
		return cf.fetcher.FetchBlob(ctx, req)
	}

	cf.lock.Lock()
	f, joined := cf.inFlight[key]
	if !joined {
		// The fetch keeps the values of the context that started it,
		// but not its cancellation, so that it outlives that request
		// while others still wait on it.
		fetchCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		f = &inFlightBlobFetch{done: make(chan struct{}), cancel: cancel}
		cf.inFlight[key] = f
		go func() {
			response, err := cf.fetcher.FetchBlob(fetchCtx, req)
			cf.lock.Lock()
			if cf.inFlight[key] == f {
				delete(cf.inFlight, key)
			}
			f.response, f.err = response, err
			close(f.done)
			cf.lock.Unlock()
			cancel()
		}()
	}
	f.waiters++
	cf.lock.Unlock()

	select {
	case <-f.done:
	case <-ctx.Done():
		cf.lock.Lock()
		f.waiters--
		if f.waiters == 0 {
			// Nobody is waiting anymore. Stop the fetch, and let a new
			// request start a fresh one rather than join this one.
			if cf.inFlight[key] == f {
				delete(cf.inFlight, key)
			}
			f.cancel()
		}
		cf.lock.Unlock()
		return nil, util.StatusFromContext(ctx)
	}

	if !joined {
		return f.response, f.err
	}
	if f.err != nil || f.response.GetStatus().GetCode() != 0 {
		return cf.fetcher.FetchBlob(ctx, req)
	}
	response := proto.Clone(f.response).(*remoteasset.FetchBlobResponse)
	if byChecksum {
		digestFunction, err := getDigestFunction(req.DigestFunction, req.InstanceName)
		if err != nil || !blobMatchesChecksum(req.Qualifiers, response.BlobDigest, digestFunction) {
			return cf.fetcher.FetchBlob(ctx, req)
		}
		// The shared fetch may have used other URIs. Report one of
		// this request's own.
		response.Uri = ""
		if len(req.Uris) > 0 {
			response.Uri = req.Uris[0]
		}
	}
	response.Qualifiers = req.Qualifiers
	return response, nil
}

// blobCoalescingKey returns the key under which a FetchBlob request
// shares a fetch, and whether that key is the request's checksum.
func blobCoalescingKey(req *remoteasset.FetchBlobRequest) (string, bool, bool) {
	var checksumQualifiers []*remoteasset.Qualifier
	hasChecksum := false
	for _, q := range req.Qualifiers {
		switch q.Name {
		case "checksum.sri":
			hasChecksum = true
			checksumQualifiers = append(checksumQualifiers, q)
		case "bazel.canonical_id":
			checksumQualifiers = append(checksumQualifiers, q)
		}
	}

	var ref proto.Message
	if hasChecksum {
		ref = storage.NewAssetReference(nil, checksumQualifiers)
	} else {
		// NewAssetReference sorts the URIs in place.
		uris := append([]string(nil), req.Uris...)
		ref = storage.NewAssetReference(uris, removeVolatileQualifiers(req.Qualifiers))
	}
	refBytes, err := proto.MarshalOptions{Deterministic: true}.Marshal(ref)
	if err != nil {
		return "", false, false
	}
	scope, err := proto.MarshalOptions{Deterministic: true}.Marshal(&remoteasset.FetchBlobRequest{
		InstanceName:   req.InstanceName,
		DigestFunction: req.DigestFunction,
	})
	if err != nil {
		return "", false, false
	}
	return strconv.Itoa(len(scope)) + ":" + string(scope) + string(refBytes), hasChecksum, true
}

func (cf *coalescingFetcher) FetchDirectory(ctx context.Context, req *remoteasset.FetchDirectoryRequest) (*remoteasset.FetchDirectoryResponse, error) {
	return cf.fetcher.FetchDirectory(ctx, req)
}

func (cf *coalescingFetcher) CheckQualifiers(qualifiers qualifier.Set) qualifier.Set {
	return cf.fetcher.CheckQualifiers(qualifiers)
}
