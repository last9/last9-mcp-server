//go:build linux && (amd64 || arm64)

package codemode

import (
	"encoding/binary"
	"testing"

	"golang.org/x/sys/unix"
)

// TestWorkerSyscallFilterProgram runs the filter over the seccomp_data the
// kernel would pass, covering the cases a live process cannot reach: a foreign
// arch tag, x32 calls, and every per-arch denial.
func TestWorkerSyscallFilterProgram(t *testing.T) {
	const (
		allow  = unix.SECCOMP_RET_ALLOW
		kill   = unix.SECCOMP_RET_KILL_PROCESS
		eperm  = unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)
		enosys = unix.SECCOMP_RET_ERRNO | uint32(unix.ENOSYS)
	)
	native := uint32(workerAuditArch)
	foreign := uint32(unix.AUDIT_ARCH_I386)
	cases := []filterCase{
		{"getpid", native, unix.SYS_GETPID, 0, allow},
		{"thread clone", native, unix.SYS_CLONE, unix.CLONE_VM | unix.CLONE_THREAD, allow},
		{"process clone", native, unix.SYS_CLONE, uint64(unix.SIGCHLD), eperm},
		{"clone flags above 32 bits", native, unix.SYS_CLONE, 1 << 32, eperm},
		{"clone3", native, unix.SYS_CLONE3, 0, enosys},
		{"execve", native, unix.SYS_EXECVE, 0, eperm},
		{"execveat", native, unix.SYS_EXECVEAT, 0, eperm},
		{"ptrace", native, unix.SYS_PTRACE, 0, eperm},
		{"process_vm_readv", native, unix.SYS_PROCESS_VM_READV, 0, eperm},
		{"process_vm_writev", native, unix.SYS_PROCESS_VM_WRITEV, 0, eperm},
		{"x32 getpid", native, x32SyscallBit | unix.SYS_GETPID, 0, eperm},
		{"x32 execve", native, x32SyscallBit | unix.SYS_EXECVE, 0, eperm},
		{"foreign arch getpid", foreign, unix.SYS_GETPID, 0, kill},
	}
	cases = append(cases, nativeProcessCreationCases(eperm)...)

	filter := workerSyscallFilter(workerAuditArch, workerDeniedSyscalls)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := runSeccompFilter(t, filter, seccompData(tc.arch, tc.nr, tc.arg0)); got != tc.want {
				t.Fatalf("filter returned %#x, want %#x", got, tc.want)
			}
		})
	}
}

type filterCase struct {
	name string
	arch uint32
	nr   uint32
	arg0 uint64
	want uint32
}

// seccompData lays out struct seccomp_data for a little-endian kernel.
func seccompData(arch, nr uint32, arg0 uint64) []byte {
	data := make([]byte, 64)
	binary.LittleEndian.PutUint32(data[seccompDataNr:], nr)
	binary.LittleEndian.PutUint32(data[seccompDataArch:], arch)
	binary.LittleEndian.PutUint64(data[seccompDataArg0:], arg0)
	return data
}

// runSeccompFilter interprets the classic-BPF subset workerSyscallFilter
// emits and fails on anything else.
func runSeccompFilter(t *testing.T, prog []unix.SockFilter, data []byte) uint32 {
	t.Helper()
	var acc uint32
	for pc := 0; pc < len(prog); pc++ {
		ins := prog[pc]
		switch ins.Code {
		case unix.BPF_LD | unix.BPF_W | unix.BPF_ABS:
			acc = binary.LittleEndian.Uint32(data[ins.K:])
		case unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K, unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K:
			var taken bool
			switch ins.Code &^ (unix.BPF_JMP | unix.BPF_K) {
			case unix.BPF_JEQ:
				taken = acc == ins.K
			case unix.BPF_JGE:
				taken = acc >= ins.K
			case unix.BPF_JSET:
				taken = acc&ins.K != 0
			}
			if taken {
				pc += int(ins.Jt)
			} else {
				pc += int(ins.Jf)
			}
		case unix.BPF_RET | unix.BPF_K:
			return ins.K
		default:
			t.Fatalf("instruction %d has unexpected code %#x", pc, ins.Code)
		}
	}
	t.Fatal("filter ran off its end")
	return 0
}
