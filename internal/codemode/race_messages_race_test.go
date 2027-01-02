//go:build race

package codemode

// raceOutOfAddressSpace lists how the race runtime dies when the worker cap
// runs out first; neither message carries the heap figure the budget check reads.
var raceOutOfAddressSpace = []string{
	"too many address space collisions for -race mode",
	"ThreadSanitizer failed to allocate",
}
