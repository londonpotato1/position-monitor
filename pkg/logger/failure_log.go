package logger

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
)

// 실패 로그 — WARN 이상 zerolog 이벤트(API 호출 실패 등)를 메모리에 모아 UI "실패 로그" 탭에 보여준다.
// 같은 실패가 5초마다 반복되므로 (레벨·컴포넌트·거래소·메시지·에러·세부) 가 같으면 한 줄로 묶고 횟수만 올린다.

const maxFailureEntries = 300

// FailureEntry 실패 로그 한 줄 (같은 실패는 Count 로 묶임)
type FailureEntry struct {
	Level     string    `json:"level"`
	Component string    `json:"component"`
	Exchange  string    `json:"exchange"`
	Message   string    `json:"message"`
	Error     string    `json:"error"`
	Details   string    `json:"details"` // 그 밖의 필드 (coin=BTC symbol=... 등)
	Count     int       `json:"count"`
	FirstAt   time.Time `json:"firstAt"`
	LastAt    time.Time `json:"lastAt"`
}

type failureStore struct {
	mu      sync.Mutex
	entries []*FailureEntry
	index   map[string]*FailureEntry
}

var failures = &failureStore{index: make(map[string]*FailureEntry)}

// GetFailures 실패 로그를 최근 발생 순으로 반환 (복사본)
func GetFailures() []FailureEntry {
	failures.mu.Lock()
	defer failures.mu.Unlock()
	out := make([]FailureEntry, 0, len(failures.entries))
	for _, e := range failures.entries {
		out = append(out, *e)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].LastAt.After(out[j].LastAt) })
	return out
}

// ClearFailures 실패 로그 비우기
func ClearFailures() {
	failures.mu.Lock()
	defer failures.mu.Unlock()
	failures.entries = nil
	failures.index = make(map[string]*FailureEntry)
}

func (s *failureStore) add(e FailureEntry) {
	key := strings.Join([]string{e.Level, e.Component, e.Exchange, e.Message, e.Error, e.Details}, "\x00")
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if ex, ok := s.index[key]; ok {
		ex.Count++
		ex.LastAt = now
		return
	}
	e.Count, e.FirstAt, e.LastAt = 1, now, now
	cp := e
	s.entries = append(s.entries, &cp)
	s.index[key] = &cp
	if len(s.entries) > maxFailureEntries {
		// 가장 오래전에 마지막으로 발생한 항목부터 버린다
		oldest := 0
		for i, x := range s.entries {
			if x.LastAt.Before(s.entries[oldest].LastAt) {
				oldest = i
			}
		}
		old := s.entries[oldest]
		s.entries = append(s.entries[:oldest], s.entries[oldest+1:]...)
		for k, v := range s.index {
			if v == old {
				delete(s.index, k)
				break
			}
		}
	}
}

// failureWriter WARN 이상 zerolog JSON 이벤트를 failures 에 모으는 LevelWriter.
type failureWriter struct{}

func (failureWriter) Write(p []byte) (int, error) { return len(p), nil }

func (failureWriter) WriteLevel(level zerolog.Level, p []byte) (int, error) {
	if level < zerolog.WarnLevel || level > zerolog.PanicLevel {
		return len(p), nil
	}
	var m map[string]interface{}
	if err := json.Unmarshal(p, &m); err != nil {
		return len(p), nil // 로깅은 절대 실패하면 안 된다
	}
	str := func(k string) string {
		v, ok := m[k]
		if !ok {
			return ""
		}
		delete(m, k)
		if s, ok := v.(string); ok {
			return s
		}
		return fmt.Sprint(v)
	}
	e := FailureEntry{
		Level:     strings.ToUpper(level.String()),
		Message:   str("message"),
		Error:     str("error"),
		Exchange:  str("exchange"),
		Component: str("component"),
	}
	if e.Component == "" {
		e.Component = str("module")
	} else {
		delete(m, "module")
	}
	delete(m, "time")
	delete(m, "level")

	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%v", k, m[k]))
	}
	e.Details = strings.Join(parts, " ")
	failures.add(e)
	return len(p), nil
}
