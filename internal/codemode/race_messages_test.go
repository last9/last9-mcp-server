//go:build !race

package codemode

// raceOutOfAddressSpace is empty outside race builds: the Go runtime's own
// out-of-memory line is the only way a capped worker dies.
var raceOutOfAddressSpace []string
