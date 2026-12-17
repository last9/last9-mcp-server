package utils

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunChunksParallelPreservesOrder(t *testing.T) {
	chunks := []TimeChunk{
		{StartMs: 0, EndMs: 100},
		{StartMs: 100, EndMs: 200},
		{StartMs: 200, EndMs: 300},
		{StartMs: 300, EndMs: 400},
	}

	// fn returns sleep based on index — later indices finish first, but the
	// returned slice must be ordered by Index.
	results := RunChunksParallel(context.Background(), chunks, 4,
		func(_ context.Context, idx int, chunk TimeChunk) (int, error) {
			time.Sleep(time.Duration(len(chunks)-idx) * 10 * time.Millisecond)
			return idx, nil
		})

	if len(results) != len(chunks) {
		t.Fatalf("expected %d results, got %d", len(chunks), len(results))
	}
	for i, r := range results {
		if r.Index != i {
			t.Fatalf("result %d has Index=%d (want %d)", i, r.Index, i)
		}
		if r.Value != i {
			t.Fatalf("result %d Value=%d (want %d)", i, r.Value, i)
		}
		if r.Chunk != chunks[i] {
			t.Fatalf("result %d Chunk mismatch: got %#v want %#v", i, r.Chunk, chunks[i])
		}
	}
}

func TestRunChunksParallelCapturesPerChunkError(t *testing.T) {
	chunks := []TimeChunk{
		{StartMs: 0, EndMs: 100},
		{StartMs: 100, EndMs: 200},
		{StartMs: 200, EndMs: 300},
	}
	bad := errors.New("chunk 1 boom")

	results := RunChunksParallel(context.Background(), chunks, 3,
		func(_ context.Context, idx int, _ TimeChunk) (int, error) {
			if idx == 1 {
				return 0, bad
			}
			return idx, nil
		})

	if results[0].Err != nil || results[2].Err != nil {
		t.Fatalf("expected successful sibling chunks, got %#v / %#v", results[0], results[2])
	}
	if !errors.Is(results[1].Err, bad) {
		t.Fatalf("expected chunk 1 error to be captured, got %#v", results[1])
	}
}

func TestRunChunksParallelRespectsConcurrencyCap(t *testing.T) {
	chunks := make([]TimeChunk, 20)
	var (
		inflight    atomic.Int32
		maxObserved atomic.Int32
	)

	results := RunChunksParallel(context.Background(), chunks, 5,
		func(_ context.Context, _ int, _ TimeChunk) (int, error) {
			cur := inflight.Add(1)
			for {
				prev := maxObserved.Load()
				if cur <= prev || maxObserved.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(10 * time.Millisecond)
			inflight.Add(-1)
			return 0, nil
		})

	if len(results) != len(chunks) {
		t.Fatalf("expected %d results, got %d", len(chunks), len(results))
	}
	if got := maxObserved.Load(); got > 5 {
		t.Fatalf("expected at most 5 concurrent goroutines, observed %d", got)
	}
	if got := maxObserved.Load(); got < 2 {
		t.Fatalf("expected concurrency > 1 to validate parallelism, observed %d", got)
	}
}

func TestRunChunksParallelEmptyInputReturnsNil(t *testing.T) {
	results := RunChunksParallel(context.Background(), nil, 5,
		func(_ context.Context, _ int, _ TimeChunk) (int, error) { return 0, nil })
	if results != nil {
		t.Fatalf("expected nil results for empty chunks, got %#v", results)
	}
}

func TestRunChunksParallelCancelsQueuedChunksOnContextCancel(t *testing.T) {
	chunks := make([]TimeChunk, 10) // many more than maxConcurrency=2
	started := make(chan struct{}, 10)
	release := make(chan struct{})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go func() {
		// Wait until the first batch of 2 chunks has started, then cancel.
		<-started
		<-started
		cancel()
		close(release)
	}()

	results := RunChunksParallel(ctx, chunks, 2,
		func(c context.Context, _ int, _ TimeChunk) (int, error) {
			started <- struct{}{}
			<-release
			return 0, c.Err()
		})

	cancelled := 0
	for _, r := range results {
		if errors.Is(r.Err, context.Canceled) {
			cancelled++
		}
	}
	// At minimum, the 8 queued chunks should observe Canceled without ever
	// being admitted past the semaphore.
	if cancelled < 8 {
		t.Fatalf("expected >=8 chunks to report context.Canceled, got %d (results=%#v)", cancelled, results)
	}
}

func TestRunChunksParallelStartsNoChunkOnceContextIsCancelled(t *testing.T) {
	// Free slots and a cancelled context are both ready at once, which is the
	// state a queued chunk sees when an in-flight chunk returns after a cancel.
	chunks := make([]TimeChunk, 32)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var started atomic.Int32
	results := RunChunksParallel(ctx, chunks, len(chunks),
		func(context.Context, int, TimeChunk) (int, error) {
			started.Add(1)
			return 0, nil
		})

	if n := started.Load(); n != 0 {
		t.Fatalf("%d chunks started after cancel, want 0", n)
	}
	for _, r := range results {
		if !errors.Is(r.Err, context.Canceled) {
			t.Fatalf("chunk %d err = %v, want context.Canceled", r.Index, r.Err)
		}
	}
}

func TestRunChunksParallelHonorsPerCallContextTimeout(t *testing.T) {
	chunks := []TimeChunk{{StartMs: 0, EndMs: 100}}

	results := RunChunksParallel(context.Background(), chunks, 1,
		func(ctx context.Context, _ int, _ TimeChunk) (int, error) {
			deadlineCtx, cancel := context.WithTimeout(ctx, 5*time.Millisecond)
			defer cancel()
			// The fallback must dwarf the deadline: a goroutine scheduled late
			// under -race finds both cases ready, and select picks at random.
			select {
			case <-deadlineCtx.Done():
				return 0, deadlineCtx.Err()
			case <-time.After(10 * time.Second):
				return 0, nil
			}
		})

	if results[0].Err == nil {
		t.Fatal("expected context deadline error from chunk fn")
	}
}

func TestRunChunksParallelStopOnClientErrorCancelsSiblings(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnprocessableEntity} {
		chunks := make([]TimeChunk, 24)
		clientErr := &UpstreamHTTPError{StatusCode: status, message: "logs query failed"}
		var started atomic.Int32

		results := RunChunksParallel(context.Background(), chunks, 2,
			func(ctx context.Context, idx int, _ TimeChunk) (int, error) {
				if started.Add(1) == 1 {
					return 0, fmt.Errorf("request failed: %w", clientErr)
				}
				select {
				case <-ctx.Done():
					return 0, ctx.Err()
				case <-time.After(10 * time.Second):
					return idx, nil
				}
			}, StopOnClientError())

		if n := started.Load(); n > 2 {
			t.Fatalf("HTTP %d: %d chunks started, want at most the 2 admitted before the error", status, n)
		}
		clientErrs := 0
		for _, r := range results {
			switch {
			case errors.Is(r.Err, clientErr):
				clientErrs++
			case !errors.Is(r.Err, ErrSiblingChunkFailed):
				t.Fatalf("HTTP %d: chunk %d err = %v, want ErrSiblingChunkFailed", status, r.Index, r.Err)
			}
		}
		if clientErrs != 1 {
			t.Fatalf("HTTP %d: %d chunks report the client error, want 1", status, clientErrs)
		}
	}
}

func TestRunChunksParallelStopOnClientErrorReportsOnlyFirstSimultaneousFailure(t *testing.T) {
	const admitted = 3
	chunks := make([]TimeChunk, 12)
	clientErr := &UpstreamHTTPError{StatusCode: http.StatusBadRequest, message: "logs query failed"}
	var barrier sync.WaitGroup
	barrier.Add(admitted)

	results := RunChunksParallel(context.Background(), chunks, admitted,
		func(context.Context, int, TimeChunk) (int, error) {
			// Every admitted chunk returns the 400 only once all of them are in flight.
			barrier.Done()
			barrier.Wait()
			return 0, clientErr
		}, StopOnClientError())

	clientErrs := 0
	for _, r := range results {
		switch {
		case errors.Is(r.Err, clientErr):
			clientErrs++
		case !errors.Is(r.Err, ErrSiblingChunkFailed):
			t.Fatalf("chunk %d err = %v, want ErrSiblingChunkFailed", r.Index, r.Err)
		}
	}
	if clientErrs != 1 {
		t.Fatalf("%d chunks report the simultaneous client error, want exactly 1", clientErrs)
	}
}

func TestRunChunksParallelStopOnClientErrorKeepsSiblingsAfterTransientError(t *testing.T) {
	for _, err := range []error{
		&UpstreamHTTPError{StatusCode: http.StatusBadGateway},
		&UpstreamHTTPError{StatusCode: http.StatusGatewayTimeout},
		&UpstreamHTTPError{StatusCode: http.StatusTooManyRequests},
		context.DeadlineExceeded,
	} {
		chunks := make([]TimeChunk, 12)
		results := RunChunksParallel(context.Background(), chunks, 3,
			func(_ context.Context, idx int, _ TimeChunk) (int, error) {
				if idx == 2 {
					return 0, err
				}
				return idx, nil
			}, StopOnClientError())

		for _, r := range results {
			if r.Index == 2 {
				if !errors.Is(r.Err, err) {
					t.Fatalf("%v: chunk 2 err = %v", err, r.Err)
				}
				continue
			}
			if r.Err != nil || r.Value != r.Index {
				t.Fatalf("%v: sibling chunk %d = %#v, want success", err, r.Index, r)
			}
		}
	}
}

func TestRunChunksParallelRunsEveryChunkAfterClientErrorByDefault(t *testing.T) {
	var started atomic.Int32
	RunChunksParallel(context.Background(), make([]TimeChunk, 6), 1,
		func(context.Context, int, TimeChunk) (int, error) {
			started.Add(1)
			return 0, &UpstreamHTTPError{StatusCode: http.StatusBadRequest}
		})
	if n := started.Load(); n != 6 {
		t.Fatalf("%d chunks started without StopOnClientError, want 6", n)
	}
}

func TestRunChunksParallelStopOnClientErrorReportsCallerCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	results := RunChunksParallel(ctx, make([]TimeChunk, 4), 2,
		func(context.Context, int, TimeChunk) (int, error) { return 0, nil }, StopOnClientError())
	for _, r := range results {
		if !errors.Is(r.Err, context.Canceled) {
			t.Fatalf("chunk %d err = %v, want context.Canceled", r.Index, r.Err)
		}
	}
}
