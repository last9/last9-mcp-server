//go:build !race

package codemode

// workerRuntimeReserve is address space the worker may map beyond its budget:
// the Go runtime reserves 64 MiB heap arenas ahead of use, so baseline plus
// budget alone killed scripts whose heap held under 8 MiB (#895).
const workerRuntimeReserve int64 = 128 << 20
