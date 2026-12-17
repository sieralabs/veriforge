package fanout

import (
	"context"
	"sync"
)

type Result struct {
	ID  string
	Err error
}

type Fetcher func(ctx context.Context, id string) error

func RunAll(ctx context.Context, ids []string, fetch Fetcher) []Result {
	var (
		wg      sync.WaitGroup
		results []Result
	)
	for _, id := range ids {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			err := fetch(ctx, id)
			results = append(results, Result{ID: id, Err: err})
		}(id)
	}
	wg.Wait()
	return results
}
