// Package services - TaskLog: 작업별 로그 ring buffer (최근 N줄 유지).
//
// 각 TaskManager 작업마다 인스턴스를 두고 writeLog 호출 시 append.
// UI 가 작업 재조회 시 최근 로그를 한꺼번에 받을 수 있게 한다.
package services

import (
	"sync"
	"time"
)

// LogEntry 개별 로그 한 줄.
type LogEntry struct {
	TaskID    string    `json:"taskId"`
	Line      string    `json:"line"`
	Timestamp time.Time `json:"timestamp"`
}

// TaskLog 작업별 로그 ring buffer.
type TaskLog struct {
	taskID  string
	buffer  []LogEntry
	maxSize int
	mu      sync.RWMutex
}

// NewTaskLog 새 ring buffer (기본 200줄).
func NewTaskLog(taskID string) *TaskLog {
	return &TaskLog{
		taskID:  taskID,
		buffer:  make([]LogEntry, 0, 200),
		maxSize: 200,
	}
}

// Append 한 줄 추가. 최대 크기 초과 시 앞에서 하나 떨어뜨린다.
func (tl *TaskLog) Append(line string) LogEntry {
	entry := LogEntry{
		TaskID:    tl.taskID,
		Line:      line,
		Timestamp: time.Now(),
	}
	tl.mu.Lock()
	tl.buffer = append(tl.buffer, entry)
	if len(tl.buffer) > tl.maxSize {
		tl.buffer = tl.buffer[len(tl.buffer)-tl.maxSize:]
	}
	tl.mu.Unlock()
	return entry
}

// GetAll 현재 버퍼 스냅샷 반환.
func (tl *TaskLog) GetAll() []LogEntry {
	tl.mu.RLock()
	defer tl.mu.RUnlock()
	out := make([]LogEntry, len(tl.buffer))
	copy(out, tl.buffer)
	return out
}
