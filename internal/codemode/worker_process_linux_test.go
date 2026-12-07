//go:build linux

package codemode

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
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
