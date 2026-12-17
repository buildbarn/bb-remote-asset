package fetch

import (
	remoteasset "github.com/bazelbuild/remote-apis/build/bazel/remote/asset/v1"
)

// CoalescingFetcherWaiters returns how many requests wait on the shared
// fetch that req would join, for tests that need to know a request has
// joined before letting the fetch finish.
func CoalescingFetcherWaiters(fetcher Fetcher, req *remoteasset.FetchBlobRequest) int {
	cf := fetcher.(*coalescingFetcher)
	key, _, ok := blobCoalescingKey(req)
	if !ok {
		return 0
	}
	cf.lock.Lock()
	defer cf.lock.Unlock()
	if f, ok := cf.inFlight[key]; ok {
		return f.waiters
	}
	return 0
}
