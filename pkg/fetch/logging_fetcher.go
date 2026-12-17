package fetch

import (
	"context"
	"log"
	"strings"

	remoteasset "github.com/bazelbuild/remote-apis/build/bazel/remote/asset/v1"
	"github.com/buildbarn/bb-remote-asset/pkg/qualifier"
	"google.golang.org/grpc/status"
)

const redactedValue = "<redacted>"

type loggingFetcher struct {
	fetcher           Fetcher
	loggedHeaderNames map[string]struct{}
}

// NewLoggingFetcher creates a fetcher which logs requests and results.
//
// HTTP header qualifiers may contain secrets such as "Authorization"
// tokens, so their values are redacted from the log unless the header
// name is present in loggedHeaderNames.
func NewLoggingFetcher(fetcher Fetcher, loggedHeaderNames []string) Fetcher {
	names := make(map[string]struct{}, len(loggedHeaderNames))
	for _, name := range loggedHeaderNames {
		names[strings.ToLower(name)] = struct{}{}
	}
	return &loggingFetcher{
		fetcher:           fetcher,
		loggedHeaderNames: names,
	}
}

func (lf *loggingFetcher) FetchBlob(ctx context.Context, req *remoteasset.FetchBlobRequest) (*remoteasset.FetchBlobResponse, error) {
	log.Printf("Fetching Blob %s with qualifiers %s", req.Uris, lf.redactQualifiers(req.Qualifiers))
	resp, err := lf.fetcher.FetchBlob(ctx, req)
	if err == nil {
		log.Printf("FetchBlob completed for %s with status code %d", req.Uris, resp.Status.GetCode())
	} else {
		log.Printf("FetchBlob completed for %s with status code %d", req.Uris, status.Code(err))
	}
	return resp, err
}

func (lf *loggingFetcher) FetchDirectory(ctx context.Context, req *remoteasset.FetchDirectoryRequest) (*remoteasset.FetchDirectoryResponse, error) {
	log.Printf("Fetching Directory %s with qualifiers %s", req.Uris, lf.redactQualifiers(req.Qualifiers))
	resp, err := lf.fetcher.FetchDirectory(ctx, req)
	if err == nil {
		log.Printf("FetchBlob completed for %s with status code %d", req.Uris, resp.Status.GetCode())
	} else {
		log.Printf("FetchBlob completed for %s with status code %d", req.Uris, status.Code(err))
	}
	return resp, err
}

func (lf *loggingFetcher) CheckQualifiers(qualifiers qualifier.Set) qualifier.Set {
	return lf.fetcher.CheckQualifiers(qualifiers)
}

// redactQualifiers returns a copy of the qualifiers for logging, with
// the values of HTTP header qualifiers redacted unless the header name
// is permitted to be logged.
func (lf *loggingFetcher) redactQualifiers(qualifiers []*remoteasset.Qualifier) []*remoteasset.Qualifier {
	redacted := make([]*remoteasset.Qualifier, 0, len(qualifiers))
	for _, q := range qualifiers {
		redacted = append(redacted, &remoteasset.Qualifier{
			Name:  q.Name,
			Value: lf.redactQualifierValue(q),
		})
	}
	return redacted
}

func (lf *loggingFetcher) redactQualifierValue(q *remoteasset.Qualifier) string {
	switch {
	case q.Name == QualifierLegacyBazelHTTPHeaders:
		return redactedValue
	case strings.HasPrefix(q.Name, QualifierHTTPHeaderPrefix):
		return lf.redactHeaderValue(strings.TrimPrefix(q.Name, QualifierHTTPHeaderPrefix), q.Value)
	case strings.HasPrefix(q.Name, QualifierHTTPHeaderURLPrefix):
		_, header, ok := strings.Cut(strings.TrimPrefix(q.Name, QualifierHTTPHeaderURLPrefix), ":")
		if !ok {
			return redactedValue
		}
		return lf.redactHeaderValue(header, q.Value)
	default:
		return q.Value
	}
}

func (lf *loggingFetcher) redactHeaderValue(header, value string) string {
	if _, ok := lf.loggedHeaderNames[strings.ToLower(header)]; ok {
		return value
	}
	return redactedValue
}
