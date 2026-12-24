//go:build linux

package codemode

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sys/unix"
)

const workerCanary = "LAST9_WORKER_ENV_CANARY=must-not-leak"

func TestWorkerDoesNotInheritEnvironment(t *testing.T) {
	cmd, workerPID := startWorkerParent(t)
	defer stopProcess(cmd.Process)
	defer stopProcess(workerPID)

	environ, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", workerPID))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(environ), workerCanary) {
		t.Fatal("worker inherited server environment canary")
	}
}

func TestWorkerCannotGainPrivileges(t *testing.T) {
	skipIfInheritedNoNewPrivs(t)
	cmd, workerPID := startWorkerParent(t)
	defer stopProcess(cmd.Process)
	defer stopProcess(workerPID)

	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", workerPID))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(status), "NoNewPrivs:\t1\n") {
		t.Fatal("worker runs without no_new_privs")
	}
}

func TestWorkerOpenFilesAreLimited(t *testing.T) {
	cmd, workerPID := startWorkerParent(t)
	defer stopProcess(cmd.Process)
	defer stopProcess(workerPID)

	limits, err := os.ReadFile(fmt.Sprintf("/proc/%d/limits", workerPID))
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("Max open files %d %d files", workerMaxOpenFiles, workerMaxOpenFiles)
	for _, line := range strings.Split(string(limits), "\n") {
		if strings.HasPrefix(line, "Max open files") {
			if got := strings.Join(strings.Fields(line), " "); got != want {
				t.Fatalf("worker open-file limit = %q, want %q", got, want)
			}
			return
		}
	}
	t.Fatal("worker limits lack an open-file limit")
}

func TestWorkerRunsUnderSyscallFilter(t *testing.T) {
	cmd, workerPID := startWorkerParent(t)
	defer stopProcess(cmd.Process)
	defer stopProcess(workerPID)

	if got, inherited := seccompFilters(t, workerPID), seccompFilters(t, os.Getpid()); got <= inherited {
		t.Fatalf("worker has %d seccomp filters, want more than the %d it inherits", got, inherited)
	}
}

func seccompFilters(t *testing.T, pid int) int {
	t.Helper()
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(status), "\n") {
		if value, ok := strings.CutPrefix(line, "Seccomp_filters:"); ok {
			count, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil {
				t.Fatal(err)
			}
			return count
		}
	}
	// Seccomp_filters appeared in Linux 5.9; older kernels still apply the filter.
	t.Skip("kernel does not report seccomp filters")
	return 0
}

const syscallFilterHeld = "worker syscall filter held"

func TestWorkerSyscallFilterBlocksProcessCreation(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestWorkerSyscallFilterHelper$", "-test.v")
	cmd.Env = append(os.Environ(), "LAST9_WORKER_SYSCALL_FILTER_HELPER=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("filtered helper failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), syscallFilterHeld) {
		t.Fatalf("filtered helper did not finish its checks:\n%s", out)
	}
}

// TestWorkerSyscallFilterHelper installs the filter in its own process, since a
// seccomp filter can never be removed.
func TestWorkerSyscallFilterHelper(t *testing.T) {
	if os.Getenv("LAST9_WORKER_SYSCALL_FILTER_HELPER") == "" {
		return
	}
	if err := filterWorkerSyscalls(); err != nil {
		t.Fatal(err)
	}

	// Goroutines locked to threads force the runtime to clone new threads,
	// which the filter must still allow.
	var locked sync.WaitGroup
	release := make(chan struct{})
	for range 8 {
		locked.Add(1)
		go func() {
			runtime.LockOSThread()
			locked.Done()
			<-release
		}()
	}
	locked.Wait()
	close(release)

	if err := exec.Command(os.Args[0], "-test.run=^$").Run(); !errors.Is(err, syscall.EPERM) {
		t.Fatalf("starting a process under the filter: %v, want EPERM", err)
	}
	// On success this replaces the helper, which then never prints its marker.
	if err := syscall.Exec(os.Args[0], []string{os.Args[0], "-test.run=^$"}, nil); !errors.Is(err, syscall.EPERM) {
		t.Fatalf("exec under the filter: %v, want EPERM", err)
	}
	// Unfiltered, peeking at an untraced process fails with ESRCH instead.
	if _, err := unix.PtracePeekData(os.Getpid(), 0, make([]byte, 8)); !errors.Is(err, syscall.EPERM) {
		t.Fatalf("ptrace under the filter: %v, want EPERM", err)
	}
	if _, err := unix.ProcessVMReadv(os.Getpid(), nil, nil, 0); !errors.Is(err, syscall.EPERM) {
		t.Fatalf("process_vm_readv under the filter: %v, want EPERM", err)
	}
	if _, err := unix.ProcessVMWritev(os.Getpid(), nil, nil, 0); !errors.Is(err, syscall.EPERM) {
		t.Fatalf("process_vm_writev under the filter: %v, want EPERM", err)
	}
	// Unfiltered, an empty path without AT_EMPTY_PATH fails with ENOENT.
	cwd := unix.AT_FDCWD
	if _, _, errno := unix.Syscall6(unix.SYS_EXECVEAT, uintptr(cwd), uintptr(unsafe.Pointer(&[]byte{0}[0])), 0, 0, 0, 0); errno != unix.EPERM {
		t.Fatalf("execveat under the filter: %v, want EPERM", errno)
	}
	// A clone without CLONE_THREAD is a fork. Should the filter let it through,
	// the child exits before running any Go code.
	if pid, _, errno := unix.RawSyscall6(unix.SYS_CLONE, uintptr(unix.SIGCHLD), 0, 0, 0, 0, 0); errno != unix.EPERM {
		if pid == 0 {
			unix.RawSyscall(unix.SYS_EXIT_GROUP, 0, 0, 0)
		}
		t.Fatalf("clone without CLONE_THREAD under the filter: pid %d, %v, want EPERM", pid, errno)
	}
	// Unfiltered, a zero-sized clone_args fails with EINVAL.
	if _, _, errno := unix.RawSyscall(unix.SYS_CLONE3, 0, 0, 0); errno != unix.ENOSYS {
		t.Fatalf("clone3 under the filter: %v, want ENOSYS", errno)
	}
	fmt.Println(syscallFilterHeld)
}

const workerLimitsHeld = "worker limits left room for runtime reservations"

// heapArenaBytes is how much address space the Go runtime reserves at once when
// the heap outgrows its arenas on 64-bit Linux.
const heapArenaBytes = 64 << 20

// maxWorkerRuntimeReserve bounds workerRuntimeReserve independently of its
// value, so the cap stays a backstop however the reserve is tuned.
const maxWorkerRuntimeReserve = 512 << 20

// A script far under its budget once crashed because growing the heap reserves
// a whole arena, which a cap of baseline plus budget could not fit (#895).
func TestWorkerLimitsLeaveRoomForRuntimeReservations(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestWorkerLimitsHelper$", "-test.v")
	cmd.Env = append(os.Environ(), "LAST9_WORKER_LIMITS_HELPER=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("limits helper failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), workerLimitsHeld) {
		t.Fatalf("limits helper did not finish its checks:\n%s", out)
	}
}

// TestWorkerLimitsHelper applies the worker limits in its own process, since
// RLIMIT_AS can never be raised again once lowered.
func TestWorkerLimitsHelper(t *testing.T) {
	if os.Getenv("LAST9_WORKER_LIMITS_HELPER") == "" {
		return
	}
	if err := applyWorkerLimits(DefaultMaxMemoryBytes); err != nil {
		t.Fatal(err)
	}
	reserve := func(size int64) error {
		region, err := unix.Mmap(-1, 0, int(size), unix.PROT_NONE, unix.MAP_PRIVATE|unix.MAP_ANONYMOUS)
		if err == nil {
			err = unix.Munmap(region)
		}
		return err
	}
	if err := reserve(DefaultMaxMemoryBytes + heapArenaBytes); err != nil {
		t.Fatalf("reserve the budget plus one heap arena: %v", err)
	}
	if err := reserve(DefaultMaxMemoryBytes + maxWorkerRuntimeReserve); !errors.Is(err, unix.ENOMEM) {
		t.Fatalf("reserve far past the cap: %v, want ENOMEM", err)
	}
	fmt.Println(workerLimitsHeld)
}

const unfilteredWorkerRefused = "unfiltered worker refused to run script"

func TestWorkerRefusesScriptWhenSyscallFilterFails(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestWorkerFilterFailureHelper$", "-test.v")
	cmd.Env = append(os.Environ(), "LAST9_WORKER_FILTER_FAILURE_HELPER=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("filter-failure helper failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), unfilteredWorkerRefused) {
		t.Fatalf("filter-failure helper did not finish its checks:\n%s", out)
	}
}

// TestWorkerFilterFailureHelper makes the seccomp syscall fail in its own
// process, then serves a script the worker must refuse to run.
func TestWorkerFilterFailureHelper(t *testing.T) {
	if os.Getenv("LAST9_WORKER_FILTER_FAILURE_HELPER") == "" {
		return
	}
	denySeccomp := []unix.SockFilter{
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: seccompDataNr},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jt: 0, Jf: 1, K: unix.SYS_SECCOMP},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW},
	}
	prog := unix.SockFprog{Len: uint16(len(denySeccomp)), Filter: &denySeccomp[0]}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC, uintptr(unsafe.Pointer(&prog))); errno != 0 {
		t.Fatal(errno)
	}

	var out strings.Builder
	err := RunWorker(strings.NewReader(`{"type":"run","code":"return 1;","args":null}`), &out)
	if err == nil || !strings.Contains(err.Error(), "install worker syscall filter") {
		t.Fatalf("worker error = %v, want the filter install failure", err)
	}
	// A script that ran would have reported its result in a done message.
	if out.Len() != 0 {
		t.Fatalf("worker ran the script without its filter, sent %q", out.String())
	}
	fmt.Println(unfilteredWorkerRefused)
}

func TestWorkerStartLeavesServerThreadsUnrestricted(t *testing.T) {
	skipIfInheritedNoNewPrivs(t)
	executor := NewExecutor(NewRegistry(nil), Limits{})
	if _, err := executor.Run(context.Background(), `return 1;`); err != nil {
		t.Fatal(err)
	}

	// The forking thread exits asynchronously once the worker is reaped.
	deadline := time.Now().Add(2 * time.Second)
	for {
		restricted := restrictedThread()
		if restricted == "" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("server thread %s kept no_new_privs after starting a worker", restricted)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The runtime never ends its main thread, so forking from it would leave the
// server's main thread restricted for good. Unlike the no_new_privs checks,
// this holds even when the test process inherited no_new_privs.
func TestWorkerIsNeverForkedFromServerMainThread(t *testing.T) {
	for range 20 {
		cmd := exec.Command("sleep", "60")
		release, err := startWorkerProcess(cmd)
		if err != nil {
			t.Fatal(err)
		}
		parent := parentPID(t, cmd.Process.Pid)
		forkedByMain := threadHasChild(t, os.Getpid(), cmd.Process.Pid)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		release()
		if parent != os.Getpid() {
			t.Fatalf("worker parent is %d, want the server %d", parent, os.Getpid())
		}
		if forkedByMain {
			t.Fatal("worker was forked from the server's main thread")
		}
	}
}

func parentPID(t *testing.T, pid int) int {
	t.Helper()
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(status), "\n") {
		if value, ok := strings.CutPrefix(line, "PPid:"); ok {
			parent, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil {
				t.Fatal(err)
			}
			return parent
		}
	}
	t.Fatalf("process %d status lacks PPid", pid)
	return 0
}

// threadHasChild reads one thread's children by tid. Listing /proc/self/task
// to find the forking thread is unreliable: a thread exiting mid-listing can
// hide live threads, such as the forking one.
func threadHasChild(t *testing.T, tid, childPID int) bool {
	t.Helper()
	children, err := os.ReadFile(fmt.Sprintf("/proc/self/task/%d/children", tid))
	if err != nil {
		t.Fatal(err)
	}
	return slices.Contains(strings.Fields(string(children)), strconv.Itoa(childPID))
}

func restrictedThread() string {
	tasks, err := os.ReadDir("/proc/self/task")
	if err != nil {
		return ""
	}
	for _, task := range tasks {
		status, err := os.ReadFile(fmt.Sprintf("/proc/self/task/%s/status", task.Name()))
		if err == nil && strings.Contains(string(status), "NoNewPrivs:\t1\n") {
			return task.Name()
		}
	}
	return ""
}

// skipIfInheritedNoNewPrivs skips when a sandbox already set no_new_privs on
// the test process: every worker inherits it, so the worker's own setting
// cannot be observed.
func skipIfInheritedNoNewPrivs(t *testing.T) {
	t.Helper()
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(status), "NoNewPrivs:\t1\n") {
		t.Skip("test process already runs with no_new_privs")
	}
}

func TestWorkerDiesWithParent(t *testing.T) {
	cmd, workerPID := startWorkerParent(t)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !processRunning(workerPID) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	stopProcess(workerPID)
	t.Fatalf("worker %d outlived parent", workerPID)
}

func TestWorkerParentHelper(t *testing.T) {
	if os.Getenv("LAST9_WORKER_PARENT_HELPER") == "" {
		return
	}

	entered := make(chan struct{})
	executor := NewExecutor(NewRegistry([]ToolEntry{{
		Name: "block",
		Call: func(context.Context, map[string]any) (*mcp.CallToolResult, error) {
			close(entered)
			select {}
		},
	}}), Limits{Timeout: 30 * time.Second})
	go func() {
		_, _ = executor.Run(context.Background(), `return last9.block({});`)
	}()
	<-entered

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		workerPID := firstChildPID(os.Getpid())
		if workerPID != "" {
			fmt.Println(workerPID)
			select {}
		}
		time.Sleep(10 * time.Millisecond)
	}
	os.Exit(2)
}

func firstChildPID(pid int) string {
	tasks, err := os.ReadDir(fmt.Sprintf("/proc/%d/task", pid))
	if err != nil {
		return ""
	}
	for _, task := range tasks {
		children, err := os.ReadFile(fmt.Sprintf("/proc/%d/task/%s/children", pid, task.Name()))
		if err == nil && strings.TrimSpace(string(children)) != "" {
			return strings.Fields(string(children))[0]
		}
	}
	return ""
}

func startWorkerParent(t *testing.T) (*exec.Cmd, int) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestWorkerParentHelper$")
	cmd.Env = append(os.Environ(), "LAST9_WORKER_PARENT_HELPER=1", workerCanary)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		stopProcess(cmd.Process)
		t.Fatal(err)
	}
	workerPID, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		stopProcess(cmd.Process)
		t.Fatalf("worker pid %q: %v", line, err)
	}
	return cmd, workerPID
}

func processRunning(pid int) bool {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if os.IsNotExist(err) {
		return false
	}
	if err != nil {
		return true
	}
	fields := strings.Fields(string(stat))
	return len(fields) < 3 || fields[2] != "Z"
}

func stopProcess(process any) {
	switch value := process.(type) {
	case *os.Process:
		_ = value.Kill()
	case int:
		_ = syscall.Kill(value, syscall.SIGKILL)
	}
}
