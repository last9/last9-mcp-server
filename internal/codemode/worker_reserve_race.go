//go:build race

package codemode

// Race instrumentation grows its shadow state after the worker baseline is measured.
const workerRuntimeReserve int64 = 64 << 20
