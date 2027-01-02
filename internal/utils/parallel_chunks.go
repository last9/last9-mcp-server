package utils

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"

	"last9-mcp/internal/auth"
)

// ChunkResult is the per-chunk outcome of RunChunksParallel. Index matches
// the position of the chunk in the input slice so callers can walk results
// in original (newest-first) order regardless of completion order.
type ChunkResult[T any] struct {
	Index int
	Chunk TimeChunk
	Value T
	Err   error
}

// ErrSiblingChunkFailed marks a chunk that was skipped or cut short because
// another chunk failed with an error StopOnClientError stops on.
var ErrSiblingChunkFailed = errors.New("chunk cancelled after a sibling chunk failed")

type ChunkRunOption func(*chunkRunOptions)

type chunkRunOptions struct {
	stopOn func(error) bool
}

// StopOnClientError cancels every other chunk once one returns an upstream
// 400/422: the same query is rejected for every window, so the rest only add load.
func StopOnClientError() ChunkRunOption {
	return func(o *chunkRunOptions) { o.stopOn = isClientRequestError }
}

func isClientRequestError(err error) bool {
	var upstream *UpstreamHTTPError
	return errors.As(err, &upstream) &&
		(upstream.StatusCode == http.StatusBadRequest || upstream.StatusCode == http.StatusUnprocessableEntity)
}

// RunChunksParallel runs fn for every chunk, at most maxConcurrency at once, and returns results in
// input order. Errors stay per chunk unless an option stops the run; no chunk starts once ctx
// (or the stop) is cancelled, and in-flight chunks must honour the ctx passed to fn.
func RunChunksParallel[T any](
	ctx context.Context,
	chunks []TimeChunk,
	maxConcurrency int,
	fn func(ctx context.Context, idx int, chunk TimeChunk) (T, error),
	opts ...ChunkRunOption,
) []ChunkResult[T] {
	if len(chunks) == 0 {
		return nil
	}
	if maxConcurrency < 1 {
		maxConcurrency = 1
	}
	var options chunkRunOptions
	for _, opt := range opts {
		opt(&options)
	}

	runCtx, stop := auth.WithIntentionalCancel(ctx)
	defer stop()
	var stopped atomic.Bool
	skippedErr := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return ErrSiblingChunkFailed
	}

	results := make([]ChunkResult[T], len(chunks))
	sem := make(chan struct{}, maxConcurrency)
	var wg sync.WaitGroup

	for i, chunk := range chunks {
		wg.Add(1)
		go func(i int, chunk TimeChunk) {
			defer wg.Done()

			// Acquire a slot, but exit early if the caller has cancelled.
			select {
			case sem <- struct{}{}:
			case <-runCtx.Done():
				results[i] = ChunkResult[T]{Index: i, Chunk: chunk, Err: skippedErr()}
				return
			}
			defer func() { <-sem }()
			// Guard both runCtx and stopped so a queued chunk cannot slip past a racing sibling release.
			if runCtx.Err() != nil || stopped.Load() {
				results[i] = ChunkResult[T]{Index: i, Chunk: chunk, Err: skippedErr()}
				return
			}

			value, err := fn(runCtx, i, chunk)
			switch {
			case err == nil:
			case options.stopOn != nil && options.stopOn(err):
				// Always cancel runCtx before releasing <-sem so losing racers cannot unblock queued chunks.
				first := stopped.CompareAndSwap(false, true)
				stop()
				if !first && ctx.Err() == nil {
					err = ErrSiblingChunkFailed
				}
			case stopped.Load() && ctx.Err() == nil:
				err = ErrSiblingChunkFailed
			}
			results[i] = ChunkResult[T]{
				Index: i,
				Chunk: chunk,
				Value: value,
				Err:   err,
			}
		}(i, chunk)
	}

	wg.Wait()
	return results
}
