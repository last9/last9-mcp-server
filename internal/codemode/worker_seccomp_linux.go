//go:build linux

package codemode

import (
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Offsets into struct seccomp_data. Both supported architectures are
// little-endian, so the low 32 bits of an argument come first.
const (
	seccompDataNr   = 0
	seccompDataArch = 4
	seccompDataArg0 = 16
)

// x32 system calls on amd64 carry this bit and the native arch tag, so they
// would otherwise bypass the per-number denials.
const x32SyscallBit = 0x40000000

// filterWorkerSyscalls stops all worker threads from starting processes,
// exec'ing, or touching another process's memory. RLIMIT_NPROC cannot: it
// counts the server's threads too, and the worker still needs new threads.
func filterWorkerSyscalls() error {
	if err := ValidatePlatform(); err != nil {
		return err
	}
	filter := workerSyscallFilter(workerAuditArch, workerDeniedSyscalls)
	prog := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	// The kernel accepts a filter only from a thread with no_new_privs. The
	// worker inherits it at fork; setting it again keeps this self-contained.
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("set worker no_new_privs: %w", err)
	}
	// TSYNC applies the filter to the runtime's existing threads too.
	tid, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC, uintptr(unsafe.Pointer(&prog)))
	runtime.KeepAlive(filter)
	if errno != 0 {
		return fmt.Errorf("install worker syscall filter: %w", errno)
	}
	if tid != 0 {
		return fmt.Errorf("install worker syscall filter: thread %d could not be synchronized", tid)
	}
	return nil
}

// workerSyscallFilter kills on a foreign arch tag and fails denied calls with
// EPERM. clone is allowed only for threads; clone3 hides its flags from BPF,
// so it fails with ENOSYS, which makes callers fall back to clone.
func workerSyscallFilter(arch uint32, denied []uint32) []unix.SockFilter {
	// Indexes of the three returns that end the program built below.
	allow := 9 + len(denied)
	deny := allow + 1
	noClone3 := deny + 1

	var prog []unix.SockFilter
	jump := func(op uint16, k uint32, jt, jf int) {
		next := len(prog) + 1
		prog = append(prog, unix.SockFilter{Code: unix.BPF_JMP | op | unix.BPF_K, K: k, Jt: uint8(jt - next), Jf: uint8(jf - next)})
	}
	load := func(offset uint32) {
		prog = append(prog, unix.SockFilter{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: offset})
	}
	ret := func(action uint32) {
		prog = append(prog, unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: action})
	}

	load(seccompDataArch)
	jump(unix.BPF_JEQ, arch, 3, 2)
	ret(unix.SECCOMP_RET_KILL_PROCESS)
	load(seccompDataNr)
	jump(unix.BPF_JGE, x32SyscallBit, deny, len(prog)+1)
	for _, nr := range denied {
		jump(unix.BPF_JEQ, nr, deny, len(prog)+1)
	}
	jump(unix.BPF_JEQ, unix.SYS_CLONE3, noClone3, len(prog)+1)
	jump(unix.BPF_JEQ, unix.SYS_CLONE, len(prog)+1, allow)
	load(seccompDataArg0)
	jump(unix.BPF_JSET, unix.CLONE_THREAD, allow, deny)
	ret(unix.SECCOMP_RET_ALLOW)
	ret(unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM))
	ret(unix.SECCOMP_RET_ERRNO | uint32(unix.ENOSYS))
	return prog
}
