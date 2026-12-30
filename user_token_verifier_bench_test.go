package main

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

func BenchmarkUserTokenVerifier_FullCache(b *testing.B) {
	v := newUserTokenVerifier(func(context.Context, string) error { return nil })
	exp := time.Now().Add(time.Hour)
	for i := range maxVerifiedUserTokens {
		if got := v.verify(context.Background(), fmt.Sprintf("live-token-%d", i), exp); got != "ok" {
			b.Fatalf("seed verify = %q", got)
		}
	}
	var seq atomic.Int64
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			tok := fmt.Sprintf("miss-token-%d", seq.Add(1))
			if got := v.verify(context.Background(), tok, exp); got != "ok" {
				b.Errorf("verify = %q", got)
			}
		}
	})
}
