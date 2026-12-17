package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	taskStatusWorking       = "working"
	taskStatusInputRequired = "input_required"
	taskStatusCompleted     = "completed"
	taskStatusFailed        = "failed"
	taskStatusCancelled     = "cancelled"

	defaultTaskTTL          = 5 * time.Minute
	defaultTaskPollInterval = 1 * time.Second
	maxStoredTasks          = 1024
)

var (
	errTaskNotFound        = errors.New("task not found")
	errTaskStoreFull       = errors.New("task store capacity reached")
	errTaskNotInputPending = errors.New("task is not waiting for input")
)

type taskResumeFunc func(context.Context, mcp.InputResponseMap)

// TaskRecord captures the lifecycle state and outcome of an async MCP task.
type TaskRecord struct {
	ID            string
	OwnerKey      string
	ToolName      string
	Status        string
	StatusMessage string
	CreatedAt     time.Time
	LastUpdatedAt time.Time
	TTL           time.Duration
	PollInterval  time.Duration
	Result        *mcp.CallToolResult
	Err           *jsonrpc.Error
	InputRequests mcp.InputRequestMap
	RequestState  string
	Cancel        context.CancelFunc
	Resume        taskResumeFunc
}

// TaskStore stores and transitions async MCP tasks with owner isolation.
type TaskStore interface {
	Now() time.Time
	Create(record TaskRecord) error
	Get(id, ownerKey string) (TaskRecord, bool)
	Complete(id string, result *mcp.CallToolResult) bool
	Fail(id string, rpcErr *jsonrpc.Error) bool
	RequireInput(id string, result *mcp.CallToolResult, resume taskResumeFunc) bool
	ResumeInput(id, ownerKey string) (taskResumeFunc, bool, error)
	SetCancel(id string, cancel context.CancelFunc) bool
	Cancel(id, ownerKey string) (context.CancelFunc, bool, error)
}

type memoryTaskStore struct {
	mu       sync.Mutex
	tasks    map[string]*TaskRecord
	order    []string
	maxTasks int
	now      func() time.Time
}

// processTaskStore is shared across per-toolset and code-mode servers in this
// process so a task created on one surface can be polled on another.
var processTaskStore = newMemoryTaskStore(maxStoredTasks, utils.Now)

func newMemoryTaskStore(maxTasks int, now func() time.Time) *memoryTaskStore {
	if maxTasks <= 0 {
		maxTasks = maxStoredTasks
	}
	if now == nil {
		now = utils.Now
	}
	return &memoryTaskStore{
		tasks:    make(map[string]*TaskRecord),
		maxTasks: maxTasks,
		now:      now,
	}
}

func (s *memoryTaskStore) Now() time.Time {
	return s.now()
}

func (s *memoryTaskStore) Create(record TaskRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.pruneLocked(now)
	if len(s.tasks) >= s.maxTasks && !s.evictTerminalLocked() {
		return errTaskStoreFull
	}
	copyRec := record
	if copyRec.CreatedAt.IsZero() {
		copyRec.CreatedAt = now
	}
	if copyRec.LastUpdatedAt.IsZero() {
		copyRec.LastUpdatedAt = copyRec.CreatedAt
	}
	s.tasks[copyRec.ID] = &copyRec
	s.order = append(s.order, copyRec.ID)
	return nil
}

func (s *memoryTaskStore) Get(id, ownerKey string) (TaskRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.pruneLocked(now)
	rec, ok := s.tasks[id]
	if !ok || rec.OwnerKey != ownerKey {
		return TaskRecord{}, false
	}
	return cloneTaskRecord(rec), true
}

func (s *memoryTaskStore) Complete(id string, result *mcp.CallToolResult) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.tasks[id]
	if !ok || isTerminalTaskStatus(rec.Status) {
		return false
	}
	rec.Status = taskStatusCompleted
	rec.StatusMessage = ""
	rec.Result = result
	rec.Err = nil
	rec.InputRequests = nil
	rec.RequestState = ""
	rec.Cancel = nil
	rec.Resume = nil
	rec.LastUpdatedAt = s.now()
	return true
}

func (s *memoryTaskStore) Fail(id string, rpcErr *jsonrpc.Error) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.tasks[id]
	if !ok || isTerminalTaskStatus(rec.Status) {
		return false
	}
	rec.Status = taskStatusFailed
	rec.StatusMessage = ""
	rec.Result = nil
	rec.Err = rpcErr
	rec.InputRequests = nil
	rec.RequestState = ""
	rec.Cancel = nil
	rec.Resume = nil
	rec.LastUpdatedAt = s.now()
	return true
}

func (s *memoryTaskStore) RequireInput(id string, result *mcp.CallToolResult, resume taskResumeFunc) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.tasks[id]
	if !ok || isTerminalTaskStatus(rec.Status) || result == nil {
		return false
	}
	rec.Status = taskStatusInputRequired
	rec.StatusMessage = "Waiting for client input"
	rec.InputRequests = result.InputRequests
	rec.RequestState = result.RequestState
	rec.Cancel = nil
	rec.Resume = resume
	rec.LastUpdatedAt = s.now()
	return true
}

func (s *memoryTaskStore) ResumeInput(id, ownerKey string) (taskResumeFunc, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.pruneLocked(now)
	rec, ok := s.tasks[id]
	if !ok || rec.OwnerKey != ownerKey {
		return nil, false, errTaskNotFound
	}
	if rec.Status != taskStatusInputRequired || rec.Resume == nil {
		return nil, false, errTaskNotInputPending
	}
	resume := rec.Resume
	rec.Status = taskStatusWorking
	rec.StatusMessage = "Resuming with client input"
	rec.InputRequests = nil
	rec.Resume = nil
	rec.LastUpdatedAt = now
	return resume, true, nil
}

func (s *memoryTaskStore) SetCancel(id string, cancel context.CancelFunc) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.tasks[id]
	if !ok || isTerminalTaskStatus(rec.Status) {
		return false
	}
	rec.Cancel = cancel
	return true
}

func (s *memoryTaskStore) Cancel(id, ownerKey string) (context.CancelFunc, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.pruneLocked(now)
	rec, ok := s.tasks[id]
	if !ok || rec.OwnerKey != ownerKey {
		return nil, false, errTaskNotFound
	}
	if isTerminalTaskStatus(rec.Status) {
		return nil, false, nil
	}
	cancel := rec.Cancel
	rec.Status = taskStatusCancelled
	rec.StatusMessage = "Task cancelled"
	rec.InputRequests = nil
	rec.Cancel = nil
	rec.Resume = nil
	rec.LastUpdatedAt = now
	return cancel, true, nil
}

func (s *memoryTaskStore) pruneLocked(now time.Time) {
	kept := s.order[:0]
	for _, id := range s.order {
		rec, ok := s.tasks[id]
		if !ok {
			continue
		}
		if rec.TTL > 0 && now.Sub(rec.CreatedAt) >= rec.TTL {
			if rec.Cancel != nil {
				rec.Cancel()
			}
			delete(s.tasks, id)
			continue
		}
		kept = append(kept, id)
	}
	s.order = kept
}

func (s *memoryTaskStore) evictTerminalLocked() bool {
	for idx, id := range s.order {
		rec, ok := s.tasks[id]
		if !ok {
			continue
		}
		if isTerminalTaskStatus(rec.Status) {
			delete(s.tasks, id)
			s.order = append(s.order[:idx], s.order[idx+1:]...)
			return true
		}
	}
	return false
}

func cloneTaskRecord(rec *TaskRecord) TaskRecord {
	copyRec := *rec
	copyRec.Cancel = nil
	copyRec.Resume = nil
	return copyRec
}

func isTerminalTaskStatus(status string) bool {
	return status == taskStatusCompleted || status == taskStatusFailed || status == taskStatusCancelled
}

func newTaskID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return hex.EncodeToString([]byte(utils.Now().Format(time.RFC3339Nano)))
	}
	return hex.EncodeToString(raw[:])
}
