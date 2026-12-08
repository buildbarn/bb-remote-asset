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
	fetcher    Fetcher
	assetStore storage.AssetStore
}

// NewCachingFetcher creates a decorator for remoteasset.FetchServer implementations to avoid having to fetch the
// blob remotely multiple times. Blobs are also cached by checksum.sri, so
// requests whose URIs change on every call, such as presigned URLs, still
// hit the cache.
func NewCachingFetcher(fetcher Fetcher, assetStore storage.AssetStore) Fetcher {
	return &cachingFetcher{
		fetcher:    fetcher,
		assetStore: assetStore,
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

	checksumRef := checksumAssetReference(req.Qualifiers)
	if checksumRef != nil {
		assetData, err := getAndCheckAssetReference(ctx, cf.assetStore, checksumRef, digestFunction, oldestContentAccepted)
		if err == nil {
			// None of the request's URIs was used to fetch this blob.
			return &remoteasset.FetchBlobResponse{
				Status:         status.New(codes.OK, "Blob fetched successfully from asset cache by checksum").Proto(),
				Qualifiers:     req.Qualifiers,
				BlobDigest:     assetData.Digest,
				DigestFunction: digestFunction.GetEnumValue(),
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

	// Cache fetched blob with single URI. The URI is empty for a request
	// that joined a coalesced fetch by checksum.
	stableQualifiers := removeVolatileQualifiers(response.Qualifiers)
	assetData := storage.NewBlobAsset(response.BlobDigest, getDefaultTimestamp())
	if response.Uri != "" {
		err = cf.assetStore.Put(ctx, storage.NewAssetReference([]string{response.Uri}, stableQualifiers), assetData, digestFunction)
		if err != nil {
			return response, err
		}
	}
	if len(req.Uris) > 1 {
		// Cache fetched blob with list of URIs
		assetRef := storage.NewAssetReference(req.Uris, stableQualifiers)
		err = cf.assetStore.Put(ctx, assetRef, assetData, digestFunction)
		if err != nil {
			return response, err
		}
	}

	// The wrapped fetcher may not have verified the checksum.
	if checksumRef != nil && blobMatchesChecksum(req.Qualifiers, response.BlobDigest, digestFunction) {
		err = cf.assetStore.Put(ctx, checksumRef, assetData, digestFunction)
		if err != nil {
			return response, err
		}
	}

	return response, nil
}

// checksumAssetReference returns the reference a blob is cached under by
// checksum, or nil without a checksum.sri qualifier. bazel.canonical_id is
// part of the key because Bazel's repository cache requires it to match too.
func checksumAssetReference(qualifiers []*remoteasset.Qualifier) *asset.AssetReference {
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

// blobMatchesChecksum reports whether blobDigest has the hash named by the
// checksum.sri qualifier.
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
