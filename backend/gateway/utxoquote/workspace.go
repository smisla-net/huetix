package utxoquote

import (
	"context"
	"net/http"
	"sync"
	"time"
)

// WorkspaceQuotes returns independent current observations in stock strategy
// order for the Workspace rate editor. The issuance Fetch path is separate.
func WorkspaceQuotes(ctx context.Context, method string) []Quote {
	sources, ok := sourcesFor(method)
	if !ok {
		return nil
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	var wg sync.WaitGroup
	observed := make([]Quote, len(sources))
	for i, s := range sources {
		wg.Go(func() {
			if rate, at, ok := fetchSource(ctx, client, s, time.Now); ok {
				observed[i] = Quote{Method: method, RateUSDPerAsset: rate, SourceVersion: s.version, ObservedAt: at}
			}
		})
	}
	wg.Wait()
	return observed
}
