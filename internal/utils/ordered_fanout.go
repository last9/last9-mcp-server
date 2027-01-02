package utils

import (
	"context"
	"sync"

	"last9-mcp/internal/auth"
)

// RunOrdered runs jobs concurrently and returns the error a sequential loop
// would: the lowest-index one. A failing job cancels only the jobs after it,
// so an earlier job's own error wins whichever fails first.
func RunOrdered(ctx context.Context, jobs ...func(context.Context) error) error {
	ctxs := make([]context.Context, len(jobs))
	cancels := make([]context.CancelFunc, len(jobs))
	for i := range jobs {
		ctxs[i], cancels[i] = auth.WithIntentionalCancel(ctx)
	}
	defer func() {
		for _, cancel := range cancels {
			cancel()
		}
	}()

	errs := make([]error, len(jobs))
	var wg sync.WaitGroup
	for i, job := range jobs {
		wg.Go(func() {
			if errs[i] = job(ctxs[i]); errs[i] != nil {
				for _, cancel := range cancels[i+1:] {
					cancel()
				}
			}
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}
