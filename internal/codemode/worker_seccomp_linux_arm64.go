package codemode

import "golang.org/x/sys/unix"

const workerAuditArch = unix.AUDIT_ARCH_AARCH64

// arm64 has no fork or vfork system calls; both go through clone.
var workerDeniedSyscalls = []uint32{
	unix.SYS_EXECVE,
	unix.SYS_EXECVEAT,
	unix.SYS_PTRACE,
	unix.SYS_PROCESS_VM_READV,
	unix.SYS_PROCESS_VM_WRITEV,
}
