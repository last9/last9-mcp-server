package codemode

import "golang.org/x/sys/unix"

func nativeProcessCreationCases(eperm uint32) []filterCase {
	return []filterCase{
		{"fork", workerAuditArch, unix.SYS_FORK, 0, eperm},
		{"vfork", workerAuditArch, unix.SYS_VFORK, 0, eperm},
	}
}
