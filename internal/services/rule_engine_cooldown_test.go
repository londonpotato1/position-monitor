package services

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/rs/zerolog"
	localdb "github.com/londonpotato1/position-monitor/internal/db"
)

func newTestRuleEngine(t *testing.T) *RuleEngine {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "rules_test.db")
	db, err := localdb.Open(dbPath)
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	if _, err := db.Exec(rulesSchema); err != nil {
		db.Close()
		t.Fatalf("schema init: %v", err)
	}
	re := &RuleEngine{
		db:          db,
		logger:      zerolog.Nop(),
		notifyFn:    func(string) {},
		firstSeen:   make(map[string]time.Time),
		peakPnL:     make(map[string]float64),
		cooldown:    make(map[int64]time.Time),
		cooldownDur: defaultRuleCooldown,
		retryCount:  make(map[int64]int),
	}
	t.Cleanup(func() { db.Close() })
	return re
}

func insertTestRule(t *testing.T, re *RuleEngine, action string) int64 {
	t.Helper()
	res, err := re.db.Exec(
		`INSERT INTO auto_rules (name, coin, condition_type, operator, threshold, action, enabled)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		"test_rule", "*", "pnl_usd", "lte", -100.0, action, boolToInt(true),
	)
	if err != nil {
		t.Fatalf("insert rule: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

func ruleEnabledInDB(t *testing.T, re *RuleEngine, id int64) bool {
	t.Helper()
	var enabledInt int
	if err := re.db.QueryRow(`SELECT enabled FROM auto_rules WHERE id=?`, id).Scan(&enabledInt); err != nil {
		t.Fatalf("query enabled: %v", err)
	}
	return enabledInt != 0
}

// 1. close 성공(closed=true) → rule disable + cooldown 미설정
func TestApplyActionResult_Success_DisablesRule(t *testing.T) {
	re := newTestRuleEngine(t)
	id := insertTestRule(t, re, "close")
	rule := AutoRule{ID: id, Action: "close"}

	re.applyActionResult(rule, true, false, nil)

	if ruleEnabledInDB(t, re, id) {
		t.Error("rule should be disabled after closed=true")
	}
	if re.isCoolingDown(id) {
		t.Error("cooldown should not be set on success")
	}
}

// 2. close 결과 [MANUAL]/[CRITICAL](manual=true) → rule disable
func TestApplyActionResult_Manual_DisablesRule(t *testing.T) {
	re := newTestRuleEngine(t)
	id := insertTestRule(t, re, "close_and_alert")
	rule := AutoRule{ID: id, Action: "close_and_alert"}

	re.applyActionResult(rule, false, true, nil)

	if ruleEnabledInDB(t, re, id) {
		t.Error("rule should be disabled after manual=true")
	}
	re.mu.RLock()
	_, hasRetry := re.retryCount[id]
	re.mu.RUnlock()
	if hasRetry {
		t.Error("retryCount should not be set on manual completion")
	}
}

// 3. close 실패(err≠nil) → cooldown 시작 + retryCount=1, rule은 enabled 유지
func TestApplyActionResult_Failure_StartsCooldown(t *testing.T) {
	re := newTestRuleEngine(t)
	id := insertTestRule(t, re, "close")
	rule := AutoRule{ID: id, Action: "close"}

	re.applyActionResult(rule, false, false, errors.New("close failed: network error"))

	if !ruleEnabledInDB(t, re, id) {
		t.Error("rule should remain enabled on close failure")
	}
	if !re.isCoolingDown(id) {
		t.Error("cooldown should be set on close failure")
	}
	re.mu.RLock()
	cnt := re.retryCount[id]
	until := re.cooldown[id]
	re.mu.RUnlock()
	if cnt != 1 {
		t.Errorf("retryCount=%d, want 1", cnt)
	}
	expectedUntil := time.Now().Add(defaultRuleCooldown)
	delta := until.Sub(expectedUntil)
	if delta < -time.Second || delta > time.Second {
		t.Errorf("cooldown until %v, want ~%v (delta=%v)", until, expectedUntil, delta)
	}
}

// 4. cooldown 만료 전 isCoolingDown=true (재평가 skip 조건)
func TestEvaluate_Cooldown_SkipsExecution(t *testing.T) {
	re := newTestRuleEngine(t)
	re.mu.Lock()
	re.cooldown[42] = time.Now().Add(5 * time.Minute)
	re.mu.Unlock()

	if !re.isCoolingDown(42) {
		t.Error("expected isCoolingDown=true while within cooldown window")
	}
	if re.isCoolingDown(99) {
		t.Error("unrelated ruleID should not be in cooldown")
	}
}

// 5. cooldown 만료 후 isCoolingDown=false (다시 시도 가능)
func TestEvaluate_CooldownExpired_RetriesExecution(t *testing.T) {
	re := newTestRuleEngine(t)
	re.mu.Lock()
	re.cooldown[42] = time.Now().Add(-1 * time.Minute)
	re.mu.Unlock()

	if re.isCoolingDown(42) {
		t.Error("expected isCoolingDown=false after cooldown expiry")
	}
}

// 6. 연속 실패 → retryCount 누적 증가
func TestApplyActionResult_RetryCount_Increments(t *testing.T) {
	re := newTestRuleEngine(t)
	id := insertTestRule(t, re, "close")
	rule := AutoRule{ID: id, Action: "close"}

	re.applyActionResult(rule, false, false, errors.New("fail 1"))
	re.applyActionResult(rule, false, false, errors.New("fail 2"))
	re.applyActionResult(rule, false, false, errors.New("fail 3"))

	re.mu.RLock()
	cnt := re.retryCount[id]
	re.mu.RUnlock()
	if cnt != 3 {
		t.Errorf("retryCount=%d, want 3 after 3 consecutive failures", cnt)
	}
	if !re.isCoolingDown(id) {
		t.Error("cooldown should still be active after consecutive failures")
	}
}

// 7. 실패 후 성공 → cooldown/retryCount 정리
func TestApplyActionResult_SuccessAfterFailure_ClearsCooldown(t *testing.T) {
	re := newTestRuleEngine(t)
	id := insertTestRule(t, re, "close")
	rule := AutoRule{ID: id, Action: "close"}

	re.applyActionResult(rule, false, false, errors.New("transient fail"))
	if !re.isCoolingDown(id) {
		t.Fatal("expected cooldown after first failure")
	}
	re.applyActionResult(rule, true, false, nil)

	if re.isCoolingDown(id) {
		t.Error("cooldown should be cleared after successful close")
	}
	re.mu.RLock()
	_, hasRetry := re.retryCount[id]
	re.mu.RUnlock()
	if hasRetry {
		t.Error("retryCount should be cleared after successful close")
	}
	if ruleEnabledInDB(t, re, id) {
		t.Error("rule should be disabled after successful close")
	}
}

// 8. SetCooldownDuration 적용 확인
func TestSetCooldownDuration_OverridesDefault(t *testing.T) {
	re := newTestRuleEngine(t)
	re.SetCooldownDuration(2 * time.Second)

	id := insertTestRule(t, re, "close")
	rule := AutoRule{ID: id, Action: "close"}
	re.applyActionResult(rule, false, false, errors.New("fail"))

	re.mu.RLock()
	until := re.cooldown[id]
	re.mu.RUnlock()
	expected := time.Now().Add(2 * time.Second)
	delta := until.Sub(expected)
	if delta < -500*time.Millisecond || delta > 500*time.Millisecond {
		t.Errorf("cooldown until %v, want ~%v (custom 2s duration)", until, expected)
	}
}

// 9. alert action은 cooldown/disable 모두 영향 없음
func TestApplyActionResult_AlertAction_NoSideEffects(t *testing.T) {
	re := newTestRuleEngine(t)
	id := insertTestRule(t, re, "alert")
	rule := AutoRule{ID: id, Action: "alert"}

	re.applyActionResult(rule, false, false, errors.New("ignored"))

	if !ruleEnabledInDB(t, re, id) {
		t.Error("alert rule must remain enabled regardless of result")
	}
	if re.isCoolingDown(id) {
		t.Error("alert action should not trigger cooldown")
	}
}

// 10. OD-2: 자동청산 결과 확인 불가 (unknown) / 주문 전 거부 (OD-6) / 국내 확인 체결 0 → manual 분류 (규칙 비활성),
// cooldown 자동 재시도 없음. 일반 실패는 기존 cooldown 유지.
func TestRunAutoClose_UnknownOutcome_ManualNoRetry(t *testing.T) {
	cases := []struct {
		name          string
		futExName     string
		unknown       bool
		domZeroFill   bool // 국내 종료 cancel + 체결 0
		wantFutOrders int
		wantEnabled   bool
		wantCooldown  bool
	}{
		{"unknown → manual", "binance", true, false, 1, false, false},
		{"plain error → cooldown", "binance", false, false, 1, true, true},
		{"OD-6 refusal → manual", "okx", false, false, 0, false, false},
		{"domestic terminal 0 → manual", "binance", false, true, 0, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			re := newTestRuleEngine(t)
			id := insertTestRule(t, re, "close")
			rule := AutoRule{ID: id, Name: "test_rule", Action: "close"}
			kr, fr := freshOrderbooks()
			cs, dom, ovs := newGradualTestService(nil, false, kr, fr)
			ovs.unknownFutures = tc.unknown
			ovs.failFutures = !tc.unknown
			cs.exchangeMgr.overseasExchanges[tc.futExName] = ovs
			if tc.domZeroFill {
				withDomesticHedgeTiming(t)
				cs.exchangeMgr.domesticExchanges["upbit"] = &restDomestic{DomesticExchange: dom, fake: dom, status: domStatus("cancel", 0)}
			}
			re.closeSvc = cs

			closed, manual, err := re.runAutoClose(context.Background(), rule, HedgedPositionPair{PairID: "upbit_" + tc.futExName + "_BTC"})
			re.applyActionResult(rule, closed, manual, err)

			if len(ovs.futOrders) != tc.wantFutOrders {
				t.Fatalf("futures orders=%d, want %d", len(ovs.futOrders), tc.wantFutOrders)
			}
			if got := ruleEnabledInDB(t, re, id); got != tc.wantEnabled {
				t.Fatalf("rule enabled=%t, want %t (closed=%t manual=%t err=%v)", got, tc.wantEnabled, closed, manual, err)
			}
			if got := re.isCoolingDown(id); got != tc.wantCooldown {
				t.Fatalf("cooldown=%t, want %t (err=%v)", got, tc.wantCooldown, err)
			}
		})
	}
}
