//go:build race

package codemode

// Race builds add 64 MiB to the 128 MiB runtime reserve in worker_reserve.go:
// race instrumentation grows its shadow state after the baseline is measured.
const workerRuntimeReserve int64 = (128 + 64) << 20
