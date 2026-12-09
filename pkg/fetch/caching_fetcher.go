package fetch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/buildbarn/bb-remote-asset/pkg/proto/asset"
	"github.com/buildbarn/bb-remote-asset/pkg/qualifier"
	"github.com/buildbarn/bb-remote-asset/pkg/storage"
	"github.com/buildbarn/bb-storage/pkg/digest"
	"google.golang.org/protobuf/types/known/timestamppb"

	remoteasset "github.com/bazelbuild/remote-apis/build/bazel/remote/asset/v1"
	remoteexecution "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type cachingFetcher struct {
	fetcher         Fetcher
	assetStore      storage.AssetStore
	cacheByChecksum bool
}

// NewCachingFetcher creates a decorator for remoteasset.FetchServer implementations to avoid having to fetch the
// blob remotely multiple times.
//
// With cacheByChecksum, a blob whose request carries a checksum.sri
// qualifier is also cached under that checksum (and the
// bazel.canonical_id qualifier, if any), independent of its URIs. A
// later request with the same checksum is then served from the cache
// even if its URIs differ, such as presigned URLs that change on every
// request.
func NewCachingFetcher(fetcher Fetcher, assetStore storage.AssetStore, cacheByChecksum bool) Fetcher {
	return &cachingFetcher{
		fetcher:         fetcher,
		assetStore:      assetStore,
		cacheByChecksum: cacheByChecksum,
	}
}

func (cf *cachingFetcher) FetchBlob(ctx context.Context, req *remoteasset.FetchBlobRequest) (*remoteasset.FetchBlobResponse, error) {
	digestFunction, err := getDigestFunction(req.DigestFunction, req.InstanceName)
	if err != nil {
		return nil, err
	}

	var oldestContentAccepted time.Time = time.Unix(0, 0)
	if req.OldestContentAccepted != nil {
		if err := req.OldestContentAccepted.CheckValid(); err != nil {
			return nil, err
		}
		oldestContentAccepted = req.OldestContentAccepted.AsTime()
	}

	allCachingErrors := []error{}

	// Check assetStore
	for _, uri := range req.Uris {
		assetData, err := getAndCheckAsset(ctx, cf.assetStore, uri, removeVolatileQualifiers(req.Qualifiers), digestFunction, oldestContentAccepted)
		if err != nil {
			allCachingErrors = append(allCachingErrors, err)
			continue
		}

		// Successful retrieval from the asset reference cache
		return &remoteasset.FetchBlobResponse{
			Status:     status.New(codes.OK, "Blob fetched successfully from asset cache").Proto(),
			Uri:        uri,
			Qualifiers: req.Qualifiers,
			BlobDigest: assetData.Digest,
		}, nil
	}

	checksumRef := cf.checksumAssetReference(req.Qualifiers)
	if checksumRef != nil {
		assetData, err := getAndCheckAssetReference(ctx, cf.assetStore, checksumRef, digestFunction, oldestContentAccepted)
		if err == nil {
			uri := ""
			if len(req.Uris) > 0 {
				uri = req.Uris[0]
			}
			return &remoteasset.FetchBlobResponse{
				Status:     status.New(codes.OK, "Blob fetched successfully from asset cache by checksum").Proto(),
				Uri:        uri,
				Qualifiers: req.Qualifiers,
				BlobDigest: assetData.Digest,
			}, nil
		}
		allCachingErrors = append(allCachingErrors, err)
	}

	// Cache Miss
	// Fetch from wrapped fetcher
	response, err := cf.fetcher.FetchBlob(ctx, req)
	if err != nil {
		errAsStatus := status.Convert(err)
		return nil, status.Errorf(
			errAsStatus.Code(),
			"%s (retrieving cached blob failed with: %v)",
			errAsStatus.Message(),
			errors.Join(allCachingErrors...),
		)
	}
	if response.Status.Code != 0 {
		return response, nil
	}

	// Cache fetched blob with single URI
	assetRef := storage.NewAssetReference([]string{response.Uri}, removeVolatileQualifiers(response.Qualifiers))
	assetData := storage.NewBlobAsset(response.BlobDigest, getDefaultTimestamp())
	err = cf.assetStore.Put(ctx, assetRef, assetData, digestFunction)
	if err != nil {
		return response, err
	}
	if len(req.Uris) > 1 {
		// Cache fetched blob with list of URIs
		assetRef = storage.NewAssetReference(req.Uris, assetRef.Qualifiers)
		err = cf.assetStore.Put(ctx, assetRef, assetData, digestFunction)
		if err != nil {
			return response, err
		}
	}

	// Cache fetched blob by its checksum, but only if the blob is known
	// to match it: the wrapped fetcher may not have verified it.
	if checksumRef != nil && blobMatchesChecksum(req.Qualifiers, response.BlobDigest, digestFunction) {
		err = cf.assetStore.Put(ctx, checksumRef, assetData, digestFunction)
		if err != nil {
			return response, err
		}
	}

	return response, nil
}

// checksumAssetReference returns the reference under which a blob is
// cached by checksum, or nil if cacheByChecksum is off or the request
// carries no checksum.sri qualifier. The reference has no URIs, and
// its only qualifiers are checksum.sri and bazel.canonical_id. Keeping
// bazel.canonical_id follows Bazel's own repository cache, which
// requires both to match.
func (cf *cachingFetcher) checksumAssetReference(qualifiers []*remoteasset.Qualifier) *asset.AssetReference {
	if !cf.cacheByChecksum {
		return nil
	}
	var keyQualifiers []*remoteasset.Qualifier
	hasChecksum := false
	for _, q := range qualifiers {
		switch q.Name {
		case "checksum.sri":
			hasChecksum = true
			keyQualifiers = append(keyQualifiers, q)
		case "bazel.canonical_id":
			keyQualifiers = append(keyQualifiers, q)
		}
	}
	if !hasChecksum {
		return nil
	}
	return storage.NewAssetReference(nil, keyQualifiers)
}

// blobMatchesChecksum returns whether the checksum.sri qualifier uses
// the same hash function as the CAS and names the hash of blobDigest.
// With any other hash function the blob cannot be checked here.
func blobMatchesChecksum(qualifiers []*remoteasset.Qualifier, blobDigest *remoteexecution.Digest, digestFunction digest.Function) bool {
	expectedHash, checksumFunction, err := getChecksumSri(qualifiers)
	if err != nil || expectedHash == "" || blobDigest == nil {
		return false
	}
	return checksumFunction.GetEnumValue() == digestFunction.GetEnumValue() && blobDigest.Hash == expectedHash
}

func getAndCheckAsset(
	ctx context.Context,
	assetStore storage.AssetStore,
	uri string,
	qualifiers []*remoteasset.Qualifier,
	digestFunction digest.Function,
	oldestContentAccepted time.Time,
) (*asset.Asset, error) {
	return getAndCheckAssetReference(ctx, assetStore, storage.NewAssetReference([]string{uri}, qualifiers), digestFunction, oldestContentAccepted)
}

func getAndCheckAssetReference(
	ctx context.Context,
	assetStore storage.AssetStore,
	assetRef *asset.AssetReference,
	digestFunction digest.Function,
	oldestContentAccepted time.Time,
) (*asset.Asset, error) {
	assetData, err := assetStore.Get(ctx, assetRef, digestFunction)
	if err != nil {
		return nil, err
	}

	// Check whether the asset has expired, making sure ExpireAt was set
	if assetData.ExpireAt != nil {
		expireTime := assetData.ExpireAt.AsTime()
		if expireTime.Before(time.Now()) && !expireTime.Equal(time.Unix(0, 0)) {
			return nil, fmt.Errorf("Asset expired at %v", expireTime)
		}
	}

	// Check that content is newer than the oldest accepted by the request
	if oldestContentAccepted != time.Unix(0, 0) {
		updateTime := assetData.LastUpdated.AsTime()
		if updateTime.Before(oldestContentAccepted) {
			return nil, fmt.Errorf("Asset older than %v", oldestContentAccepted)
		}
	}

	return assetData, nil
}

func removeVolatileQualifiers(qualifiers []*remoteasset.Qualifier) []*remoteasset.Qualifier {
	// Remove qualifiers that are volatile, like auth headers which may change frequently.
	var stableQualifiers []*remoteasset.Qualifier
	for _, qualifier := range qualifiers {
		if strings.HasPrefix(qualifier.Name, "http_header_url:") {
			continue
		}
		if qualifier.Name == "bazel.auth_headers" {
			continue
		}
		stableQualifiers = append(stableQualifiers, qualifier)
	}
	return stableQualifiers
}

func (cf *cachingFetcher) FetchDirectory(ctx context.Context, req *remoteasset.FetchDirectoryRequest) (*remoteasset.FetchDirectoryResponse, error) {
	digestFunction, err := getDigestFunction(req.DigestFunction, req.InstanceName)
	if err != nil {
		return nil, err
	}

	oldestContentAccepted := time.Unix(0, 0)
	if req.OldestContentAccepted != nil {
		oldestContentAccepted = req.OldestContentAccepted.AsTime()
	}

	allCachingErrors := []error{}

	// Check refStore
	for _, uri := range req.Uris {
		assetData, err := getAndCheckAsset(ctx, cf.assetStore, uri, removeVolatileQualifiers(req.Qualifiers), digestFunction, oldestContentAccepted)
		if err != nil {
			allCachingErrors = append(allCachingErrors, err)
			continue
		}

		// Successful retrieval from the asset reference cache
		return &remoteasset.FetchDirectoryResponse{
			Status:              status.New(codes.OK, "Directory fetched successfully from asset cache").Proto(),
			Uri:                 uri,
			Qualifiers:          req.Qualifiers,
			RootDirectoryDigest: assetData.Digest,
		}, nil
	}

	// Cache Miss
	// Fetch from wrapped fetcher
	response, err := cf.fetcher.FetchDirectory(ctx, req)
	if err != nil {
		errAsStatus := status.Convert(err)
		return nil, status.Errorf(
			errAsStatus.Code(),
			"%s (retrieving cached directory failed with: %v)",
			errAsStatus.Message(),
			errors.Join(allCachingErrors...),
		)
	}

	// Cache fetched blob with single URI
	assetRef := storage.NewAssetReference([]string{response.Uri}, removeVolatileQualifiers(response.Qualifiers))
	assetData := storage.NewDirectoryAsset(response.RootDirectoryDigest, getDefaultTimestamp())
	err = cf.assetStore.Put(ctx, assetRef, assetData, digestFunction)
	if err != nil {
		return response, err
	}
	if len(req.Uris) > 1 {
		// Cache fetched blob with list of URIs
		assetRef = storage.NewAssetReference(req.Uris, assetRef.Qualifiers)
		err = cf.assetStore.Put(ctx, assetRef, assetData, digestFunction)
		if err != nil {
			return response, err
		}
	}

	return response, nil
}

func (cf *cachingFetcher) CheckQualifiers(qualifiers qualifier.Set) qualifier.Set {
	return cf.fetcher.CheckQualifiers(qualifiers)
}

func getDefaultTimestamp() *timestamppb.Timestamp {
	return timestamppb.New(time.Unix(0, 0))
}
