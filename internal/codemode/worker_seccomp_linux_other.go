//go:build linux && !amd64 && !arm64

package codemode

// Code Mode is released for amd64 and arm64 only; elsewhere the worker refuses
// to run scripts rather than run them unfiltered.
const workerAuditArch = 0

var workerDeniedSyscalls []uint32
