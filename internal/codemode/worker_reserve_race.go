//go:build race

package codemode

// Race instrumentation grows its shadow state after the worker baseline is
// measured, on top of the runtime's own reservations (see worker_reserve.go).
const workerRuntimeReserve int64 = (128 + 64) << 20
