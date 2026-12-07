package codemode

import "golang.org/x/sys/unix"

const workerAuditArch = unix.AUDIT_ARCH_X86_64

var workerDeniedSyscalls = []uint32{
	unix.SYS_EXECVE,
	unix.SYS_EXECVEAT,
	unix.SYS_FORK,
	unix.SYS_VFORK,
	unix.SYS_PTRACE,
	unix.SYS_PROCESS_VM_READV,
	unix.SYS_PROCESS_VM_WRITEV,
}
