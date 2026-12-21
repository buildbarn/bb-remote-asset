package fetch_test

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"testing"
	"time"

	remoteasset "github.com/bazelbuild/remote-apis/build/bazel/remote/asset/v1"
	remoteexecution "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"github.com/buildbarn/bb-remote-asset/internal/mock"
	"github.com/buildbarn/bb-remote-asset/pkg/fetch"
	"github.com/buildbarn/bb-remote-asset/pkg/proto/asset"
	"github.com/buildbarn/bb-remote-asset/pkg/storage"
	"github.com/buildbarn/bb-storage/pkg/digest"
	bb_digest "github.com/buildbarn/bb-storage/pkg/digest"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/require"
	protostatus "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestFetchBlobCaching(t *testing.T) {
	ctrl, ctx := gomock.WithContext(context.Background(), t)

	instanceName, err := bb_digest.NewInstanceName("")
	require.NoError(t, err)
	digestFunction, err := instanceName.GetDigestFunction(remoteexecution.DigestFunction_SHA256, 0)
	require.NoError(t, err)

	uri := "www.example.com"
	request := &remoteasset.FetchBlobRequest{
		InstanceName: "",
		Uris:         []string{uri},
	}
	blobDigest := &remoteexecution.Digest{Hash: "d0d829c4c0ce64787cb1c998a9c29a109f8ed005633132fda4f29982487b04db", SizeBytes: 123}
	_, refDigest, err := storage.SerialiseProto(storage.NewAssetReference([]string{uri}, []*remoteasset.Qualifier{}), digestFunction)
	require.NoError(t, err)

	t.Logf("Ref digest was %v", refDigest)

	backend := mock.NewMockBlobAccess[*asset.Asset](ctrl)
	assetStore := storage.NewBlobAccessAssetStore(backend)
	mockFetcher := mock.NewMockFetcher(ctrl)
	cachingFetcher := fetch.NewCachingFetcher(mockFetcher, assetStore)

	t.Run("Success", func(t *testing.T) {
		backendGetCall := backend.EXPECT().Get(ctx, refDigest).Return(nil, status.Error(codes.NotFound, "Blob not found"))
		fetchBlobCall := mockFetcher.EXPECT().FetchBlob(ctx, request).Return(&remoteasset.FetchBlobResponse{
			Status:     status.New(codes.OK, "Success!").Proto(),
			Uri:        uri,
			BlobDigest: blobDigest,
		}, nil).After(backendGetCall)
		backend.EXPECT().Put(ctx, refDigest, gomock.Any()).DoAndReturn(
			func(ctx context.Context, digest bb_digest.Digest, a *asset.Asset) error {
				require.True(t, proto.Equal(a.Digest, blobDigest))
				require.Equal(t, asset.Asset_BLOB, a.Type)
				return nil
			},
		).After(fetchBlobCall)
		response, err := cachingFetcher.FetchBlob(ctx, request)
		require.Nil(t, err)
		require.Equal(t, response.Status.Code, int32(codes.OK))
	})

	t.Run("Failure", func(t *testing.T) {
		backendGetCall := backend.EXPECT().Get(ctx, gomock.Any()).Return(nil, status.Error(codes.NotFound, "Blob not found"))
		mockFetcher.EXPECT().FetchBlob(ctx, request).Return(nil, status.Error(codes.NotFound, "Not Found!")).After(backendGetCall)
		_, err := cachingFetcher.FetchBlob(ctx, request)
		require.NotNil(t, err)
	})

	t.Run("Cached", func(t *testing.T) {
		backend.EXPECT().Get(ctx, refDigest).Return(storage.NewBlobAsset(blobDigest, nil), nil)
		response, err := cachingFetcher.FetchBlob(ctx, request)
		require.Nil(t, err)
		require.Equal(t, response.Status.Code, int32(codes.OK))
	})
}

func TestFetchDirectoryCaching(t *testing.T) {
	ctrl, ctx := gomock.WithContext(context.Background(), t)

	instanceName, err := bb_digest.NewInstanceName("")
	require.NoError(t, err)
	digestFunction, err := instanceName.GetDigestFunction(remoteexecution.DigestFunction_SHA256, 0)
	require.NoError(t, err)

	uri := "www.example.com"
	request := &remoteasset.FetchDirectoryRequest{
		InstanceName: "",
		Uris:         []string{uri},
	}
	dirDigest := &remoteexecution.Digest{Hash: "d0d829c4c0ce64787cb1c998a9c29a109f8ed005633132fda4f29982487b04db", SizeBytes: 123}
	_, refDigest, err := storage.SerialiseProto(storage.NewAssetReference([]string{uri}, []*remoteasset.Qualifier{}), digestFunction)
	require.NoError(t, err)

	backend := mock.NewMockBlobAccess[*asset.Asset](ctrl)
	assetStore := storage.NewBlobAccessAssetStore(backend)
	mockFetcher := mock.NewMockFetcher(ctrl)
	cachingFetcher := fetch.NewCachingFetcher(mockFetcher, assetStore)

	t.Run("Success", func(t *testing.T) {
		backendGetCall := backend.EXPECT().Get(ctx, refDigest).Return(nil, status.Error(codes.NotFound, "Directory not found"))
		fetchDirectoryCall := mockFetcher.EXPECT().FetchDirectory(ctx, request).Return(&remoteasset.FetchDirectoryResponse{
			Status:              status.New(codes.OK, "Success!").Proto(),
			Uri:                 uri,
			RootDirectoryDigest: dirDigest,
		}, nil).After(backendGetCall)
		backend.EXPECT().Put(ctx, refDigest, gomock.Any()).DoAndReturn(
			func(ctx context.Context, digest bb_digest.Digest, a *asset.Asset) error {
				require.True(t, proto.Equal(a.Digest, dirDigest))
				require.Equal(t, asset.Asset_DIRECTORY, a.Type)
				return nil
			},
		).After(fetchDirectoryCall)
		response, err := cachingFetcher.FetchDirectory(ctx, request)
		require.Nil(t, err)
		require.Equal(t, response.Status.Code, int32(codes.OK))
	})

	t.Run("Failure", func(t *testing.T) {
		backendGetCall := backend.EXPECT().Get(ctx, gomock.Any()).Return(nil, status.Error(codes.NotFound, "Directory not found"))
		mockFetcher.EXPECT().FetchDirectory(ctx, request).Return(nil, status.Error(codes.NotFound, "Not Found!")).After(backendGetCall)
		_, err := cachingFetcher.FetchDirectory(ctx, request)
		require.NotNil(t, err)
	})

	t.Run("Cached", func(t *testing.T) {
		backend.EXPECT().Get(ctx, refDigest).Return(storage.NewBlobAsset(dirDigest, nil), nil)
		response, err := cachingFetcher.FetchDirectory(ctx, request)
		require.Nil(t, err)
		require.Equal(t, response.Status.Code, int32(codes.OK))
	})
}

func TestCachingFetcherExpiry(t *testing.T) {
	ctrl, ctx := gomock.WithContext(context.Background(), t)

	instanceName, err := digest.NewInstanceName("foo")
	require.NoError(t, err)
	digestFunction, err := instanceName.GetDigestFunction(remoteexecution.DigestFunction_SHA256, 0)
	require.NoError(t, err)

	uri := "https://example.com/example.tar.gz"
	request := &remoteasset.FetchBlobRequest{
		InstanceName: "foo",
		Uris:         []string{uri},
	}
	_, refDigest, err := storage.SerialiseProto(storage.NewAssetReference([]string{uri}, []*remoteasset.Qualifier{}), digestFunction)
	require.NoError(t, err)

	backend := mock.NewMockBlobAccess[*asset.Asset](ctrl)
	buf := &asset.Asset{
		Digest: &remoteexecution.Digest{
			Hash:      "d1bc8d3ba4afc7e109612cb73acbdddac052c93025aa1f82942edabb7deb82a1",
			SizeBytes: 121,
		},
		ExpireAt:    timestamppb.Now(),
		LastUpdated: timestamppb.Now(),
	}
	backend.EXPECT().Get(ctx, refDigest).Return(buf, nil)
	assetStore := storage.NewBlobAccessAssetStore(backend)
	baseFetcher := fetch.NewErrorFetcher(&protostatus.Status{
		Code:    5,
		Message: "Not found",
	})
	cacheFetcher := fetch.NewCachingFetcher(baseFetcher, assetStore)

	_, err = cacheFetcher.FetchBlob(ctx, request)

	errAsStatus := status.Convert(err)
	require.Contains(t, errAsStatus.Message(), "Not found")
	require.Contains(t, errAsStatus.Message(), "Asset expired at")
	require.Equal(t, errAsStatus.Code(), codes.NotFound)
}

func TestCachingFetcherOldestContentAccepted(t *testing.T) {
	ctrl, ctx := gomock.WithContext(context.Background(), t)

	instanceName, err := digest.NewInstanceName("bar")
	require.NoError(t, err)
	digestFunction, err := instanceName.GetDigestFunction(remoteexecution.DigestFunction_SHA256, 0)
	require.NoError(t, err)

	uri := "https://example.com/exampleblob.zip"
	request := &remoteasset.FetchBlobRequest{
		InstanceName:          "bar",
		Uris:                  []string{uri},
		OldestContentAccepted: timestamppb.Now(),
	}
	_, refDigest, err := storage.SerialiseProto(storage.NewAssetReference([]string{uri}, []*remoteasset.Qualifier{}), digestFunction)
	require.NoError(t, err)

	backend := mock.NewMockBlobAccess[*asset.Asset](ctrl)
	ts := timestamppb.New(time.Unix(1, 1))
	buf := &asset.Asset{
		Digest: &remoteexecution.Digest{
			Hash:      "ad84ffc44bab3f84fc3396b4678c1fd39770fa373c3f14eedc5d60e648067960",
			SizeBytes: 234,
		},
		LastUpdated: ts,
		Type:        asset.Asset_BLOB,
	}
	backend.EXPECT().Get(ctx, refDigest).Return(buf, nil)
	assetStore := storage.NewBlobAccessAssetStore(backend)
	baseFetcher := fetch.NewErrorFetcher(&protostatus.Status{
		Code:    5,
		Message: "Not found",
	})
	cacheFetcher := fetch.NewCachingFetcher(baseFetcher, assetStore)

	_, err = cacheFetcher.FetchBlob(ctx, request)
	errAsStatus := status.Convert(err)
	require.Contains(t, errAsStatus.Message(), "Not found")
	require.Contains(t, errAsStatus.Message(), "Asset older than")
	require.Equal(t, errAsStatus.Code(), codes.NotFound)
}

func TestFetchBlobVolatileQualifiersIgnored(t *testing.T) {
	ctrl, ctx := gomock.WithContext(context.Background(), t)

	uri := "https://example.com/blob.tar.gz"

	req1 := &remoteasset.FetchBlobRequest{
		InstanceName: "",
		Uris:         []string{uri},
		Qualifiers: []*remoteasset.Qualifier{
			{Name: "checksum.sri", Value: "sha256-aaa"},
			{Name: "http_header_url:0:Authorization", Value: "Bearer first"},
			{Name: "bazel.auth_headers", Value: "token‑one"},
		},
	}

	// 2nd request differs only in auth headers.
	req2 := proto.Clone(req1).(*remoteasset.FetchBlobRequest)
	req2.Qualifiers[1].Value = "Bearer second"
	req2.Qualifiers[2].Value = "token‑two"

	// 3rd request differs in non-auth headers and should be a cache miss from the first.
	req3 := proto.Clone(req1).(*remoteasset.FetchBlobRequest)
	req3.Qualifiers[0].Value = "Windows"

	blobDigest := &remoteexecution.Digest{
		Hash:      "1111111111111111111111111111111111111111111111111111111111111111",
		SizeBytes: 42,
	}

	backend := mock.NewMockBlobAccess[*asset.Asset](ctrl)
	assetStore := storage.NewBlobAccessAssetStore(backend)
	mockFetcher := mock.NewMockFetcher(ctrl)
	cachingFetcher := fetch.NewCachingFetcher(mockFetcher, assetStore)

	// 1st fetch is a cache miss, and we'll record the digest used.
	var firstDigest bb_digest.Digest
	getMiss := backend.
		EXPECT().
		Get(ctx, gomock.Any()).
		Do(func(_ context.Context, d bb_digest.Digest) {
			firstDigest = d
		}).
		Return(nil, status.Error(codes.NotFound, "miss"))
	checksumMiss := backend.
		EXPECT().
		Get(ctx, gomock.Any()).
		After(getMiss).
		Return(nil, status.Error(codes.NotFound, "miss"))
	mockFetcher.
		EXPECT().
		FetchBlob(ctx, req1).
		After(checksumMiss).
		Return(&remoteasset.FetchBlobResponse{
			Status:     status.New(codes.OK, "fetched").Proto(),
			Uri:        uri,
			BlobDigest: blobDigest,
			Qualifiers: req1.Qualifiers,
		}, nil)
	backend.
		EXPECT().
		Put(ctx, gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, d bb_digest.Digest, a *asset.Asset) error {
			require.Equal(t, firstDigest, d)
			return nil
		})

	_, err := cachingFetcher.FetchBlob(ctx, req1)
	require.NoError(t, err)

	// 2nd fetch should be a cache hit, despite the auth qualifiers being different.
	backend.
		EXPECT().
		Get(ctx, firstDigest).
		Return(storage.NewBlobAsset(blobDigest, nil), nil)

	_, err = cachingFetcher.FetchBlob(ctx, req2)
	require.NoError(t, err)

	// 3rd fetch should be a cache miss since non-auth qualifiers differ.
	var thirdDigest bb_digest.Digest
	getMiss = backend.
		EXPECT().
		Get(ctx, gomock.Any()).
		Do(func(_ context.Context, d bb_digest.Digest) {
			require.NotEqual(t, firstDigest, d)
			thirdDigest = d
		}).
		Return(nil, status.Error(codes.NotFound, "miss"))
	checksumMiss = backend.
		EXPECT().
		Get(ctx, gomock.Any()).
		After(getMiss).
		Return(nil, status.Error(codes.NotFound, "miss"))
	mockFetcher.
		EXPECT().
		FetchBlob(ctx, req3).
		After(checksumMiss).
		Return(&remoteasset.FetchBlobResponse{
			Status:     status.New(codes.OK, "fetched").Proto(),
			Uri:        uri,
			BlobDigest: blobDigest,
			Qualifiers: req3.Qualifiers,
		}, nil)
	backend.
		EXPECT().
		Put(ctx, gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, d bb_digest.Digest, a *asset.Asset) error {
			require.Equal(t, thirdDigest, d)
			return nil
		})
	_, err = cachingFetcher.FetchBlob(ctx, req3)
	require.NoError(t, err)
}

func TestFetchDirectoryVolatileQualifiersIgnored(t *testing.T) {
	ctrl, ctx := gomock.WithContext(context.Background(), t)

	uri := "https://example.com/dir.zip"

	req1 := &remoteasset.FetchDirectoryRequest{
		InstanceName: "",
		Uris:         []string{uri},
		Qualifiers: []*remoteasset.Qualifier{
			{Name: "checksum.sri", Value: "sha256-aaa"},
			{Name: "http_header_url:0:Authorization", Value: "application/zip"},
			{Name: "bazel.auth_headers", Value: "token‑A"},
		},
	}

	// 2nd request differs only in auth headers.
	req2 := proto.Clone(req1).(*remoteasset.FetchDirectoryRequest)
	req2.Qualifiers[1].Value = "Bearer second"
	req2.Qualifiers[2].Value = "token‑two"

	// 3rd request differs in non-auth headers and should be a cache miss from the first.
	req3 := proto.Clone(req1).(*remoteasset.FetchDirectoryRequest)
	req3.Qualifiers[0].Value = "Windows"

	dirDigest := &remoteexecution.Digest{
		Hash:      "2222222222222222222222222222222222222222222222222222222222222222",
		SizeBytes: 99,
	}

	backend := mock.NewMockBlobAccess[*asset.Asset](ctrl)
	assetStore := storage.NewBlobAccessAssetStore(backend)
	mockFetcher := mock.NewMockFetcher(ctrl)
	cachingFetcher := fetch.NewCachingFetcher(mockFetcher, assetStore)

	// 1st fetch is a cache miss, and we'll record the digest used.
	var firstDigest bb_digest.Digest
	getMiss := backend.
		EXPECT().
		Get(ctx, gomock.Any()).
		Do(func(_ context.Context, d bb_digest.Digest) {
			firstDigest = d
		}).
		Return(nil, status.Error(codes.NotFound, "miss"))
	mockFetcher.
		EXPECT().
		FetchDirectory(ctx, req1).
		After(getMiss).
		Return(&remoteasset.FetchDirectoryResponse{
			Status:              status.New(codes.OK, "fetched").Proto(),
			Uri:                 uri,
			RootDirectoryDigest: dirDigest,
			Qualifiers:          req1.Qualifiers,
		}, nil)
	backend.
		EXPECT().
		Put(ctx, gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, d bb_digest.Digest, a *asset.Asset) error {
			require.Equal(t, firstDigest, d)
			return nil
		})

	_, err := cachingFetcher.FetchDirectory(ctx, req1)
	require.NoError(t, err)

	// 2nd fetch should be a cache hit, despite the auth qualifiers being different.
	backend.
		EXPECT().
		Get(ctx, firstDigest).
		Return(storage.NewBlobAsset(dirDigest, nil), nil)

	_, err = cachingFetcher.FetchDirectory(ctx, req2)
	require.NoError(t, err)

	// 3rd fetch should be a cache miss since non-auth qualifiers differ.
	var thirdDigest bb_digest.Digest
	getMiss = backend.
		EXPECT().
		Get(ctx, gomock.Any()).
		Do(func(_ context.Context, d bb_digest.Digest) {
			require.NotEqual(t, firstDigest, d)
			thirdDigest = d
		}).
		Return(nil, status.Error(codes.NotFound, "miss"))
	mockFetcher.
		EXPECT().
		FetchDirectory(ctx, req3).
		After(getMiss).
		Return(&remoteasset.FetchDirectoryResponse{
			Status:              status.New(codes.OK, "fetched").Proto(),
			Uri:                 uri,
			RootDirectoryDigest: dirDigest,
			Qualifiers:          req3.Qualifiers,
		}, nil)
	backend.
		EXPECT().
		Put(ctx, gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, d bb_digest.Digest, a *asset.Asset) error {
			require.Equal(t, thirdDigest, d)
			return nil
		})
	_, err = cachingFetcher.FetchDirectory(ctx, req3)
	require.NoError(t, err)
}

func TestFetchBlobCachingByChecksum(t *testing.T) {
	ctrl, ctx := gomock.WithContext(context.Background(), t)

	instanceName, err := bb_digest.NewInstanceName("")
	require.NoError(t, err)
	digestFunction, err := instanceName.GetDigestFunction(remoteexecution.DigestFunction_SHA256, 0)
	require.NoError(t, err)

	blobDigest := &remoteexecution.Digest{Hash: "d0d829c4c0ce64787cb1c998a9c29a109f8ed005633132fda4f29982487b04db", SizeBytes: 123}
	hashBytes, err := hex.DecodeString(blobDigest.Hash)
	require.NoError(t, err)
	checksum := &remoteasset.Qualifier{Name: "checksum.sri", Value: "sha256-" + base64.StdEncoding.EncodeToString(hashBytes)}
	canonicalID := &remoteasset.Qualifier{Name: "bazel.canonical_id", Value: "s3://bucket/archive.tar.gz"}
	qualifiers := []*remoteasset.Qualifier{checksum, canonicalID}

	refDigest := func(uris []string, qualifiers []*remoteasset.Qualifier) bb_digest.Digest {
		_, d, err := storage.SerialiseProto(storage.NewAssetReference(uris, qualifiers), digestFunction)
		require.NoError(t, err)
		return d
	}
	notFound := status.Error(codes.NotFound, "Blob not found")
	checksumRefDigest := refDigest(nil, qualifiers)

	backend := mock.NewMockBlobAccess[*asset.Asset](ctrl)
	assetStore := storage.NewBlobAccessAssetStore(backend)
	mockFetcher := mock.NewMockFetcher(ctrl)
	cachingFetcher := fetch.NewCachingFetcher(mockFetcher, assetStore)

	t.Run("MissStoresUnderURIAndChecksum", func(t *testing.T) {
		uri := "https://bucket.s3.amazonaws.com/archive.tar.gz?X-Amz-Signature=1"
		request := &remoteasset.FetchBlobRequest{Uris: []string{uri}, Qualifiers: qualifiers}
		uriRefDigest := refDigest([]string{uri}, qualifiers)

		gomock.InOrder(
			backend.EXPECT().Get(ctx, uriRefDigest).Return(nil, notFound),
			backend.EXPECT().Get(ctx, checksumRefDigest).Return(nil, notFound),
			mockFetcher.EXPECT().FetchBlob(ctx, request).Return(&remoteasset.FetchBlobResponse{
				Status:     status.New(codes.OK, "Success!").Proto(),
				Uri:        uri,
				Qualifiers: qualifiers,
				BlobDigest: blobDigest,
			}, nil),
			backend.EXPECT().Put(ctx, uriRefDigest, gomock.Any()).Return(nil),
			backend.EXPECT().Put(ctx, checksumRefDigest, gomock.Any()).DoAndReturn(
				func(ctx context.Context, digest bb_digest.Digest, a *asset.Asset) error {
					require.True(t, proto.Equal(a.Digest, blobDigest))
					return nil
				},
			),
		)
		response, err := cachingFetcher.FetchBlob(ctx, request)
		require.NoError(t, err)
		require.Equal(t, int32(codes.OK), response.Status.Code)
	})

	t.Run("HitByChecksumWithOtherURI", func(t *testing.T) {
		uri := "https://bucket.s3.amazonaws.com/archive.tar.gz?X-Amz-Signature=2"
		request := &remoteasset.FetchBlobRequest{Uris: []string{uri}, Qualifiers: qualifiers}

		gomock.InOrder(
			backend.EXPECT().Get(ctx, refDigest([]string{uri}, qualifiers)).Return(nil, notFound),
			backend.EXPECT().Get(ctx, checksumRefDigest).Return(storage.NewBlobAsset(blobDigest, nil), nil),
		)
		response, err := cachingFetcher.FetchBlob(ctx, request)
		require.NoError(t, err)
		require.Equal(t, int32(codes.OK), response.Status.Code)
		require.Empty(t, response.Uri)
		require.True(t, proto.Equal(blobDigest, response.BlobDigest))
		require.Equal(t, remoteexecution.DigestFunction_SHA256, response.DigestFunction)
	})

	t.Run("OtherCanonicalIDMisses", func(t *testing.T) {
		uri := "https://mirror.example.com/archive.tar.gz"
		otherQualifiers := []*remoteasset.Qualifier{checksum, {Name: "bazel.canonical_id", Value: "https://mirror.example.com/archive.tar.gz"}}
		request := &remoteasset.FetchBlobRequest{Uris: []string{uri}, Qualifiers: otherQualifiers}

		gomock.InOrder(
			backend.EXPECT().Get(ctx, refDigest([]string{uri}, otherQualifiers)).Return(nil, notFound),
			backend.EXPECT().Get(ctx, refDigest(nil, otherQualifiers)).Return(nil, notFound),
			mockFetcher.EXPECT().FetchBlob(ctx, request).Return(nil, status.Error(codes.NotFound, "Not Found!")),
		)
		_, err := cachingFetcher.FetchBlob(ctx, request)
		require.Error(t, err)
	})

	t.Run("NoURIStoredOnlyUnderChecksum", func(t *testing.T) {
		uri := "https://bucket.s3.amazonaws.com/archive.tar.gz?X-Amz-Signature=3"
		request := &remoteasset.FetchBlobRequest{Uris: []string{uri}, Qualifiers: qualifiers}

		gomock.InOrder(
			backend.EXPECT().Get(ctx, refDigest([]string{uri}, qualifiers)).Return(nil, notFound),
			backend.EXPECT().Get(ctx, checksumRefDigest).Return(nil, notFound),
			mockFetcher.EXPECT().FetchBlob(ctx, request).Return(&remoteasset.FetchBlobResponse{
				Status:     status.New(codes.OK, "Success!").Proto(),
				Qualifiers: qualifiers,
				BlobDigest: blobDigest,
			}, nil),
			backend.EXPECT().Put(ctx, checksumRefDigest, gomock.Any()).Return(nil),
		)
		_, err := cachingFetcher.FetchBlob(ctx, request)
		require.NoError(t, err)
	})

	t.Run("MismatchedDigestNotStoredUnderChecksum", func(t *testing.T) {
		uri := "https://example.com/unverified"
		request := &remoteasset.FetchBlobRequest{Uris: []string{uri}, Qualifiers: qualifiers}
		otherDigest := &remoteexecution.Digest{Hash: "8d4a8c4e1fa5df6ca8cbbe2a6d6f9b6b8f0b1d1f0e6b8f1d1f0e6b8f1d1f0e6b", SizeBytes: 123}
		uriRefDigest := refDigest([]string{uri}, qualifiers)

		gomock.InOrder(
			backend.EXPECT().Get(ctx, uriRefDigest).Return(nil, notFound),
			backend.EXPECT().Get(ctx, checksumRefDigest).Return(nil, notFound),
			mockFetcher.EXPECT().FetchBlob(ctx, request).Return(&remoteasset.FetchBlobResponse{
				Status:     status.New(codes.OK, "Success!").Proto(),
				Uri:        uri,
				Qualifiers: qualifiers,
				BlobDigest: otherDigest,
			}, nil),
			backend.EXPECT().Put(ctx, uriRefDigest, gomock.Any()).Return(nil),
		)
		_, err := cachingFetcher.FetchBlob(ctx, request)
		require.NoError(t, err)
	})
}
