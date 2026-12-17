package fetch

import (
	"testing"

	remoteasset "github.com/bazelbuild/remote-apis/build/bazel/remote/asset/v1"
	"github.com/stretchr/testify/require"
)

func TestLoggingFetcherRedactQualifierValue(t *testing.T) {
	lf := NewLoggingFetcher(nil, []string{"X-Custom"}).(*loggingFetcher)

	for _, tc := range []struct {
		name      string
		qualifier *remoteasset.Qualifier
		want      string
	}{
		{
			name:      "http_header allowed",
			qualifier: &remoteasset.Qualifier{Name: "http_header:X-Custom", Value: "visible-value"},
			want:      "visible-value",
		},
		{
			name:      "http_header allowed case-insensitive",
			qualifier: &remoteasset.Qualifier{Name: "http_header:x-custom", Value: "visible-value"},
			want:      "visible-value",
		},
		{
			name:      "http_header not allowed",
			qualifier: &remoteasset.Qualifier{Name: "http_header:Authorization", Value: "Bearer secret-token"},
			want:      redactedValue,
		},
		{
			name:      "http_header_url allowed",
			qualifier: &remoteasset.Qualifier{Name: "http_header_url:0:X-Custom", Value: "visible-value"},
			want:      "visible-value",
		},
		{
			name:      "http_header_url not allowed",
			qualifier: &remoteasset.Qualifier{Name: "http_header_url:0:Authorization", Value: "Bearer secret-token"},
			want:      redactedValue,
		},
		{
			name:      "http_header_url malformed",
			qualifier: &remoteasset.Qualifier{Name: "http_header_url:X-Custom", Value: "visible-value"},
			want:      redactedValue,
		},
		{
			name:      "legacy auth headers",
			qualifier: &remoteasset.Qualifier{Name: QualifierLegacyBazelHTTPHeaders, Value: `{"source.test":{"X-Custom":"visible-value"}}`},
			want:      redactedValue,
		},
		{
			name:      "other qualifier",
			qualifier: &remoteasset.Qualifier{Name: "checksum.sri", Value: "sha256-abc123"},
			want:      "sha256-abc123",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, lf.redactQualifierValue(tc.qualifier))
		})
	}
}

func TestLoggingFetcherRedactQualifiers(t *testing.T) {
	lf := NewLoggingFetcher(nil, []string{"X-Custom"}).(*loggingFetcher)
	qualifiers := []*remoteasset.Qualifier{
		{Name: "http_header:X-Custom", Value: "visible-value"},
		{Name: "http_header:Authorization", Value: "Bearer secret-token"},
	}

	redacted := lf.redactQualifiers(qualifiers)

	require.Equal(t, "visible-value", redacted[0].Value)
	require.Equal(t, redactedValue, redacted[1].Value)
	require.Equal(t, "Bearer secret-token", qualifiers[1].Value)
}
