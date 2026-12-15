//go:build !race

package codemode

// workerRuntimeReserve is address space the worker may map beyond its memory
// budget. The Go runtime reserves address space far ahead of heap use (64 MiB
// per heap arena on 64-bit Linux, plus heap metadata), so a cap of baseline
// plus budget alone killed scripts whose heap held under 8 MiB (#895).
const workerRuntimeReserve int64 = 128 << 20
