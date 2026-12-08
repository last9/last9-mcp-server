package codemode

// arm64 has no fork or vfork system calls; the clone cases cover them.
func nativeProcessCreationCases(uint32) []filterCase { return nil }
