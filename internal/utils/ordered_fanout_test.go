package utils

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRunOrdered(t *testing.T) {
	t.Run("all succeed", func(t *testing.T) {
		ran := make([]bool, 3)
		jobs := make([]func(context.Context) error, len(ran))
		for i := range jobs {
			jobs[i] = func(context.Context) error { ran[i] = true; return nil }
		}
		if err := RunOrdered(context.Background(), jobs...); err != nil {
			t.Fatalf("err = %v, want nil", err)
		}
		for i, ok := range ran {
			if !ok {
				t.Fatalf("job %d did not run", i)
			}
		}
	})

	t.Run("earlier error wins when a later job fails first", func(t *testing.T) {
		errFirst, errLater := errors.New("first"), errors.New("later")
		laterFailed := make(chan struct{})
		err := RunOrdered(context.Background(),
			func(ctx context.Context) error {
				<-laterFailed
				assertNotCancelled(t, ctx)
				return errFirst
			},
			func(context.Context) error {
				defer close(laterFailed)
				return errLater
			},
		)
		if !errors.Is(err, errFirst) {
			t.Fatalf("err = %v, want %v", err, errFirst)
		}
	})

	t.Run("failure cancels only later jobs", func(t *testing.T) {
		errMiddle := errors.New("middle")
		middleFailed := make(chan struct{})
		err := RunOrdered(context.Background(),
			func(ctx context.Context) error {
				<-middleFailed
				assertNotCancelled(t, ctx)
				return nil
			},
			func(context.Context) error {
				defer close(middleFailed)
				return errMiddle
			},
			func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			},
		)
		if !errors.Is(err, errMiddle) {
			t.Fatalf("err = %v, want %v", err, errMiddle)
		}
	})

	t.Run("parent cancellation reaches every job", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := RunOrdered(ctx,
			func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
			func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
		)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	})
}

// assertNotCancelled gives a sibling's failure time to propagate: the signal a
// job waits on fires just before the failing job returns its error.
func assertNotCancelled(t *testing.T, ctx context.Context) {
	t.Helper()
	select {
	case <-ctx.Done():
		t.Error("earlier job was cancelled by a later job failing")
	case <-time.After(50 * time.Millisecond):
	}
}
