package configuration

import (
	"net/http"

	"github.com/buildbarn/bb-remote-asset/pkg/fetch"
	pb "github.com/buildbarn/bb-remote-asset/pkg/proto/configuration/bb_remote_asset/fetch"
	"github.com/buildbarn/bb-remote-asset/pkg/storage"
	"github.com/buildbarn/bb-storage/pkg/auth"
	"github.com/buildbarn/bb-storage/pkg/capabilities"
	bb_cas "github.com/buildbarn/bb-storage/pkg/cas"
	"github.com/buildbarn/bb-storage/pkg/clock"
	"github.com/buildbarn/bb-storage/pkg/grpc"
	bb_http "github.com/buildbarn/bb-storage/pkg/http/client"
	"github.com/buildbarn/bb-storage/pkg/program"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// NewFetcherFromConfiguration creates a new Remote Asset API Fetch
// server from a jsonnet configuration.
func NewFetcherFromConfiguration(configuration *pb.FetcherConfiguration,
	assetStore storage.AssetStore,
	readerPutter bb_cas.ReaderPutter,
	treeReader bb_cas.StreamReader,
	cdcParametersFetcher capabilities.CDCParametersFetcher,
	grpcClientFactory grpc.ClientFactory,
	dependenciesGroup program.Group,
	fetchAuthorizer auth.Authorizer,
) (fetch.Fetcher, error) {
	var fetcher fetch.Fetcher
	if configuration == nil {
		fetcher = fetch.DefaultFetcher
	} else {
		switch backend := configuration.Backend.(type) {
		case *pb.FetcherConfiguration_Http:
			roundTripper, err := bb_http.NewRoundTripperFromConfiguration(backend.Http.Client)
			if err != nil {
				return nil, err
			}
			fetcher = fetch.NewHTTPFetcher(
				&http.Client{Transport: roundTripper},
				readerPutter,
				cdcParametersFetcher,
			)
		case *pb.FetcherConfiguration_Error:
			fetcher = fetch.NewErrorFetcher(backend.Error)
		case *pb.FetcherConfiguration_RemoteExecution:
			client, err := grpcClientFactory.NewClientFromConfiguration(
				backend.RemoteExecution.ExecutionClient,
				dependenciesGroup,
			)
			if err != nil {
				return nil, err
			}
			fetcher = fetch.NewRemoteExecutionFetcher(
				readerPutter,
				treeReader,
				cdcParametersFetcher,
				client,
			)
		default:
			return nil, status.Errorf(codes.InvalidArgument, "Fetcher configuration is invalid as no supported Fetchers are defined.")
		}
	}
	fetcher = fetch.NewCoalescingFetcher(fetcher)
	if assetStore != nil {
		fetcher = fetch.NewCachingFetcher(fetcher, assetStore)
	}
	if configuration.Policy != nil {
		var err error
		fetcher, err = fetch.NewPolicyFetcher(fetcher, configuration.Policy)
		if err != nil {
			return nil, err
		}
	}
	fetcher = fetch.NewValidatingFetcher(fetcher)
	if configuration.GetLogFetches() {
		fetcher = fetch.NewLoggingFetcher(fetcher, configuration.GetLoggedHeaderNames())
	}
	return fetch.NewAuthorizingFetcher(
		fetch.NewMetricsFetcher(fetcher, clock.SystemClock, "fetch"),
		fetchAuthorizer,
	), nil
}
