// Package services - TaskManager: 분할청산 작업 등록/상태/제어.
//
// Wave G2 산출물. 기존 emitEvent("gradual:progress"/"gradual:log") 와 병행:
//   - 작업 등록 시 TaskInfo 생성 + taskControl 반환 (pause/resume/cancel 시그널)
//   - 상태/진행 업데이트 시 Wails "task:status" 이벤트 emit
//   - 로그 추가 시 Wails "task:log" 이벤트 emit + 각 작업 TaskLog 에 append
//   - 종료 상태 진입 시 1분 지연 후 자동 Remove (UI 가 결과 볼 시간)
//
// 카파시 스타일: Factory/Builder/Strategy 없음. 필드는 TaskInfo 12개 / taskControl 3개 채널만.
package services

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// TaskState 작업 상태 enum.
type TaskState string

const (
	TaskStateIdle      TaskState = "idle"
	TaskStateRunning   TaskState = "running"
	TaskStatePaused    TaskState = "paused"
	TaskStateCompleted TaskState = "completed"
	TaskStateCancelled TaskState = "cancelled"
	TaskStateFailed    TaskState = "failed"
)

// TaskInfo UI 에 노출되는 작업 메타데이터.
type TaskInfo struct {
	ID           string    `json:"id"`
	Type         string    `json:"type"` // "gradual_hedge" / "gradual_unmatched" / "gradual_futures_pair"
	Coin         string    `json:"coin"`
	SpotExchange string    `json:"spotExchange"`
	FutExchange  string    `json:"futExchange"`
	Direction    string    `json:"direction"`
	TargetQty    float64   `json:"targetQty"`
	FilledQty    float64   `json:"filledQty"`
	Threshold    float64   `json:"threshold"`  // 사용자 설정 임계값% (0 이면 게이트 없음)
	CurrentGap   float64   `json:"currentGap"` // 최근 감지된 갭%
	State        TaskState `json:"state"`
	StartedAt    time.Time `json:"startedAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
	Message      string    `json:"message"`
	ChunkCount   int       `json:"chunkCount"`
}

// taskControl 실행 goroutine 제어 채널.
//
// pauseCh/resumeCh 는 버퍼드 1 로 만들어 Pause/Resume 호출이 block 되지 않게 한다.
// cancelCh 는 close() 로 broadcast.
type taskControl struct {
	pauseCh  chan struct{}
	resumeCh chan struct{}
	cancelCh chan struct{}
	paused   atomic.Bool
}

// Paused pause 플래그 조회 (runtime 에서 읽기 전용).
func (tc *taskControl) Paused() bool { return tc.paused.Load() }

// PauseCh pause 시그널 채널 (버퍼드 1).
func (tc *taskControl) PauseCh() <-chan struct{} { return tc.pauseCh }

// ResumeCh resume 시그널 채널 (버퍼드 1).
func (tc *taskControl) ResumeCh() <-chan struct{} { return tc.resumeCh }

// CancelCh cancel 채널 (close 로 broadcast).
func (tc *taskControl) CancelCh() <-chan struct{} { return tc.cancelCh }

// TaskManager 분할청산 작업 매니저.
type TaskManager struct {
	tasks    map[string]*TaskInfo
	logs     map[string]*TaskLog
	controls map[string]*taskControl
	mu       sync.RWMutex
	logger   zerolog.Logger

	eventsCtx context.Context // Wails runtime.EventsEmit 용 (nil 이면 emit skip)
}

// NewTaskManager 새 TaskManager 생성.
func NewTaskManager(logger zerolog.Logger) *TaskManager {
	return &TaskManager{
		tasks:    make(map[string]*TaskInfo),
		logs:     make(map[string]*TaskLog),
		controls: make(map[string]*taskControl),
		logger:   logger.With().Str("component", "task_manager").Logger(),
	}
}

// SetEventsContext Wails runtime context 주입 (startup 에서 1회).
func (tm *TaskManager) SetEventsContext(ctx context.Context) {
	tm.mu.Lock()
	tm.eventsCtx = ctx
	tm.mu.Unlock()
}

// Register 새 작업 등록. 반환된 taskControl 을 실행 goroutine 에서 select.
func (tm *TaskManager) Register(taskID string, info *TaskInfo) *taskControl {
	ctrl := &taskControl{
		pauseCh:  make(chan struct{}, 1),
		resumeCh: make(chan struct{}, 1),
		cancelCh: make(chan struct{}),
	}
	now := time.Now()
	if info.StartedAt.IsZero() {
		info.StartedAt = now
	}
	info.UpdatedAt = now
	if info.State == "" {
		info.State = TaskStateRunning
	}

	tm.mu.Lock()
	tm.tasks[taskID] = info
	tm.controls[taskID] = ctrl
	tm.logs[taskID] = NewTaskLog(taskID)
	tm.mu.Unlock()

	tm.emitStatus(info)
	return ctrl
}

// UpdateProgress 진행 상황 갱신 + status emit.
func (tm *TaskManager) UpdateProgress(taskID string, filled, currentGap float64, chunkCount int, message string) {
	tm.mu.Lock()
	info, ok := tm.tasks[taskID]
	if !ok {
		tm.mu.Unlock()
		return
	}
	info.FilledQty = filled
	info.CurrentGap = currentGap
	info.ChunkCount = chunkCount
	info.Message = message
	info.UpdatedAt = time.Now()
	snapshot := *info
	tm.mu.Unlock()

	tm.emitStatus(&snapshot)
}

// UpdateState 상태 전환 + status emit. 종료 상태 시 1분 후 Remove 예약.
func (tm *TaskManager) UpdateState(taskID string, state TaskState, message string) {
	tm.mu.Lock()
	info, ok := tm.tasks[taskID]
	if !ok {
		tm.mu.Unlock()
		return
	}
	info.State = state
	info.Message = message
	info.UpdatedAt = time.Now()
	snapshot := *info
	tm.mu.Unlock()

	tm.emitStatus(&snapshot)

	if state == TaskStateCompleted || state == TaskStateCancelled || state == TaskStateFailed {
		time.AfterFunc(time.Minute, func() { tm.actualRemove(taskID) })
	}
}

// AppendLog 로그 한 줄 추가 + "task:log" emit.
func (tm *TaskManager) AppendLog(taskID, line string) {
	tm.mu.RLock()
	log, ok := tm.logs[taskID]
	ctx := tm.eventsCtx
	tm.mu.RUnlock()
	if !ok {
		return
	}
	entry := log.Append(line)
	if ctx != nil {
		wailsRuntime.EventsEmit(ctx, "task:log", entry)
	}
}

// Pause 일시정지 시그널. 이미 paused 면 no-op.
func (tm *TaskManager) Pause(taskID string) error {
	tm.mu.RLock()
	ctrl, ok := tm.controls[taskID]
	info, infoOk := tm.tasks[taskID]
	tm.mu.RUnlock()
	if !ok || !infoOk {
		return fmt.Errorf("task not found: %s", taskID)
	}
	if info.State != TaskStateRunning {
		return fmt.Errorf("task not running (state=%s)", info.State)
	}
	if ctrl.paused.Swap(true) {
		return nil // 이미 paused
	}
	select {
	case ctrl.pauseCh <- struct{}{}:
	default:
	}
	tm.UpdateState(taskID, TaskStatePaused, "일시정지")
	return nil
}

// Resume 재개 시그널. paused 가 아니면 에러.
func (tm *TaskManager) Resume(taskID string) error {
	tm.mu.RLock()
	ctrl, ok := tm.controls[taskID]
	info, infoOk := tm.tasks[taskID]
	tm.mu.RUnlock()
	if !ok || !infoOk {
		return fmt.Errorf("task not found: %s", taskID)
	}
	if info.State != TaskStatePaused {
		return fmt.Errorf("task not paused (state=%s)", info.State)
	}
	if !ctrl.paused.Swap(false) {
		return nil // 이미 resumed
	}
	select {
	case ctrl.resumeCh <- struct{}{}:
	default:
	}
	tm.UpdateState(taskID, TaskStateRunning, "재개")
	return nil
}

// Cancel 취소 시그널 (close cancelCh). 이미 취소됐으면 no-op.
func (tm *TaskManager) Cancel(taskID string) error {
	tm.mu.RLock()
	ctrl, ok := tm.controls[taskID]
	info, infoOk := tm.tasks[taskID]
	tm.mu.RUnlock()
	if !ok || !infoOk {
		return fmt.Errorf("task not found: %s", taskID)
	}
	if info.State == TaskStateCancelled || info.State == TaskStateCompleted || info.State == TaskStateFailed {
		return nil
	}
	// paused 상태에서 cancel 시 resume 깨워서 cancelCh 을 읽게 함
	if ctrl.paused.Swap(false) {
		select {
		case ctrl.resumeCh <- struct{}{}:
		default:
		}
	}
	select {
	case <-ctrl.cancelCh:
		// 이미 close 됨
	default:
		close(ctrl.cancelCh)
	}
	// state 전환은 실행 goroutine 이 cancelCh 감지 후 UpdateState(Cancelled) 로 마무리한다.
	return nil
}

// GetAll 모든 작업 스냅샷. UI 진입 시 초기 조회용.
func (tm *TaskManager) GetAll() []*TaskInfo {
	tm.mu.RLock()
	defer tm.mu.RUnlock()
	out := make([]*TaskInfo, 0, len(tm.tasks))
	for _, info := range tm.tasks {
		cp := *info
		out = append(out, &cp)
	}
	return out
}

// Get 개별 작업 조회.
func (tm *TaskManager) Get(taskID string) (*TaskInfo, bool) {
	tm.mu.RLock()
	defer tm.mu.RUnlock()
	info, ok := tm.tasks[taskID]
	if !ok {
		return nil, false
	}
	cp := *info
	return &cp, true
}

// actualRemove 맵에서 실제 제거 (time.AfterFunc 로 호출).
func (tm *TaskManager) actualRemove(taskID string) {
	tm.mu.Lock()
	delete(tm.tasks, taskID)
	delete(tm.logs, taskID)
	delete(tm.controls, taskID)
	tm.mu.Unlock()
}

// emitStatus "task:status" Wails 이벤트 발행 (ctx nil 이면 skip).
func (tm *TaskManager) emitStatus(info *TaskInfo) {
	tm.mu.RLock()
	ctx := tm.eventsCtx
	tm.mu.RUnlock()
	if ctx != nil {
		wailsRuntime.EventsEmit(ctx, "task:status", info)
	}
}
