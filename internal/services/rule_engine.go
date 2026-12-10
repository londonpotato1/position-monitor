// Package services - RuleEngine: 자동 청산 규칙 엔진
//
// PnL 임계값 등 조건을 설정하면 자동 청산/알림을 실행합니다.
// 10초 간격 평가 루프, SQLite 저장, 이중 트리거 방지 포함.
package services

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	localdb "github.com/londonpotato1/position-monitor/internal/db"
	"github.com/londonpotato1/position-monitor/internal/exchange"
)

// defaultRuleCooldown 자동청산 실패 후 재시도까지 기본 대기시간.
// 5분: 거래소 일시 장애·네트워크·rate limit 회복에 충분하면서,
// 위험 포지션을 너무 오래 방치하지 않는 균형점.
const defaultRuleCooldown = 5 * time.Minute

// AutoRule 자동 청산 규칙
type AutoRule struct {
	ID            int64   `json:"id"`
	Name          string  `json:"name"`
	Coin          string  `json:"coin"`          // 특정 코인 or "*" (전체)
	ConditionType string  `json:"conditionType"` // "pnl_percent", "pnl_usd", "funding_rate", "hold_time", "trailing_stop"
	Operator      string  `json:"operator"`      // "gte", "lte"
	Threshold     float64 `json:"threshold"`
	Action        string  `json:"action"` // "close", "alert", "close_and_alert"
	Enabled       bool    `json:"enabled"`
	CreatedAt     string  `json:"createdAt"`
	LastTriggered string  `json:"lastTriggered"`
	TriggerCount  int     `json:"triggerCount"`
}

// RuleEngine 자동 청산 규칙 엔진.
//
// stopCh/doneCh 세대 관리 (#R4 fix): 매 Start 시 로컬 channel 생성하여 goroutine 인자로 전달.
// Stop은 doneCh 대기로 이전 세대 종료 보장 → 동시 Stop→Start 시 중복 평가 루프 방지.
//
// cooldown/retryCount (#O9 fix): close 액션 실패 시 즉시 disable 대신 cooldown 후 retry.
// 위험 포지션이 자동청산 1회 실패로 무한정 방치되는 위험을 해소.
type RuleEngine struct {
	db          *sql.DB
	posCache    *PositionCache
	closeSvc    *CloseService
	exchangeMgr *ExchangeManager // 펀딩비 조회용
	notifyFn    func(message string)
	logger      zerolog.Logger
	mu          sync.RWMutex
	running     bool
	stopCh      chan struct{}        // 현재 세대 stop 신호
	doneCh      chan struct{}        // 현재 세대 종료 알림 (Stop이 대기)
	firstSeen   map[string]time.Time // pairID → 첫 감지 시각 (hold_time용)
	peakPnL     map[string]float64   // pairID → 최고 PnL (trailing_stop용)
	cooldown    map[int64]time.Time  // ruleID → cooldown 만료 시각 (close 실패 시 설정)
	cooldownDur time.Duration        // 자동청산 실패 시 재시도 대기시간
	retryCount  map[int64]int        // ruleID → 누적 retry 횟수
}

const rulesSchema = `
CREATE TABLE IF NOT EXISTS auto_rules (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    name           TEXT    NOT NULL,
    coin           TEXT    NOT NULL DEFAULT '*',
    condition_type TEXT    NOT NULL,
    operator       TEXT    NOT NULL DEFAULT 'gte',
    threshold      REAL    NOT NULL,
    action         TEXT    NOT NULL DEFAULT 'alert',
    enabled        INTEGER NOT NULL DEFAULT 1,
    created_at     TEXT    DEFAULT (datetime('now')),
    last_triggered TEXT,
    trigger_count  INTEGER DEFAULT 0
);`

// NewRuleEngine 새 RuleEngine 생성
func NewRuleEngine(dbPath string, posCache *PositionCache, closeSvc *CloseService, exchangeMgr *ExchangeManager, logger zerolog.Logger) (*RuleEngine, error) {
	db, err := localdb.Open(dbPath)
	if err != nil {
		return nil, fmt.Errorf("rule engine db open: %w", err)
	}
	if _, err := db.Exec(rulesSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("rule engine schema init: %w", err)
	}
	re := &RuleEngine{
		db:          db,
		posCache:    posCache,
		closeSvc:    closeSvc,
		exchangeMgr: exchangeMgr,
		notifyFn:    func(msg string) { logger.Info().Str("notify", msg).Msg("rule alert") },
		logger:      logger.With().Str("component", "rule_engine").Logger(),
		firstSeen:   make(map[string]time.Time),
		peakPnL:     make(map[string]float64),
		cooldown:    make(map[int64]time.Time),
		cooldownDur: defaultRuleCooldown,
		retryCount:  make(map[int64]int),
	}
	return re, nil
}

// SetNotifyFn 알림 콜백 설정 (텔레그램 등 외부 연결용)
func (re *RuleEngine) SetNotifyFn(fn func(message string)) {
	re.mu.Lock()
	defer re.mu.Unlock()
	re.notifyFn = fn
}

// Start 10초 간격 평가 루프 시작
func (re *RuleEngine) Start(ctx context.Context) {
	re.mu.Lock()
	if re.running {
		re.mu.Unlock()
		return
	}
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	re.stopCh = stopCh
	re.doneCh = doneCh
	re.running = true
	re.mu.Unlock()

	// 세대별 channel을 인자로 전달 — 새 Start의 stopCh 교체로 인한 race 방지 (#R4)
	go func(stopCh, doneCh chan struct{}) {
		defer close(doneCh)
		defer func() {
			// ctx.Done로 자연 종료 시에도 running 플래그 정리
			re.mu.Lock()
			if re.running {
				re.running = false
			}
			re.mu.Unlock()
		}()
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stopCh:
				return
			case <-ticker.C:
				re.Evaluate(ctx)
			}
		}
	}(stopCh, doneCh)
	re.logger.Info().Msg("rule engine started")
}

// Stop 평가 루프 중지. 이전 goroutine이 종료될 때까지 wait (5초 timeout).
func (re *RuleEngine) Stop() {
	re.mu.Lock()
	if !re.running {
		re.mu.Unlock()
		return
	}
	stopCh := re.stopCh
	doneCh := re.doneCh
	re.running = false
	re.mu.Unlock()

	close(stopCh)
	select {
	case <-doneCh:
		re.logger.Info().Msg("rule engine stopped")
	case <-time.After(5 * time.Second):
		re.logger.Warn().Msg("rule engine stop timeout — goroutine may not have exited cleanly")
	}
}

// Evaluate 모든 활성 규칙 평가
func (re *RuleEngine) Evaluate(ctx context.Context) {
	rules, err := re.GetRules()
	if err != nil {
		re.logger.Error().Err(err).Msg("evaluate: get rules failed")
		return
	}

	// 활성 규칙이 없으면 포지션 조회 생략
	hasEnabled := false
	for _, r := range rules {
		if r.Enabled {
			hasEnabled = true
			break
		}
	}
	if !hasEnabled {
		return
	}

	resp := re.posCache.Get(ctx)

	// firstSeen / peakPnL 갱신 (단일 lock으로 전체 보호)
	re.mu.Lock()
	currentPairIDs := make(map[string]struct{}, len(resp.Pairs))
	for _, pair := range resp.Pairs {
		currentPairIDs[pair.PairID] = struct{}{}
		if _, exists := re.firstSeen[pair.PairID]; !exists {
			re.firstSeen[pair.PairID] = time.Now()
		}
		if pair.FuturesPnL > re.peakPnL[pair.PairID] {
			re.peakPnL[pair.PairID] = pair.FuturesPnL
		}
	}
	// 사라진 포지션 cleanup
	for id := range re.firstSeen {
		if _, exists := currentPairIDs[id]; !exists {
			delete(re.firstSeen, id)
			delete(re.peakPnL, id)
		}
	}
	re.mu.Unlock()

	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}
		re.evaluateRule(ctx, rule, resp)
	}
}

// evaluateRule 단일 규칙 평가 및 액션 실행.
//
// close 액션 결과:
//   - closed=true: 청산 성공 → rule disable
//   - manual=true: [MANUAL]/[CRITICAL] 결과, 또는 주문 결과 확인 불가 / 자동 재시도 금지 에러 → 사용자 인지용 disable
//   - err≠nil: 그 외 실패 → cooldown 후 retry (disable 안 함)
func (re *RuleEngine) evaluateRule(ctx context.Context, rule AutoRule, resp HedgedPositionsResponse) {
	for _, pair := range resp.Pairs {
		if rule.Coin != "*" && rule.Coin != pair.Coin {
			continue
		}

		value, ok := re.computeValue(rule.ConditionType, pair)
		if !ok {
			continue
		}

		if !re.matchesOperator(rule.Operator, value, rule.Threshold) {
			continue
		}

		// 자동청산 실패 후 cooldown 중이면 skip (#O9)
		if re.isCoolingDown(rule.ID) {
			re.logger.Debug().
				Int64("ruleID", rule.ID).
				Str("coin", pair.Coin).
				Msg("rule in cooldown — skip (close 실패 retry 대기)")
			return
		}

		re.logger.Info().
			Str("rule", rule.Name).
			Str("coin", pair.Coin).
			Str("conditionType", rule.ConditionType).
			Float64("value", value).
			Float64("threshold", rule.Threshold).
			Str("action", rule.Action).
			Msg("rule triggered")

		closed, manual, actionErr := re.executeAction(ctx, rule, pair, value)
		re.recordTrigger(rule.ID)
		re.applyActionResult(rule, closed, manual, actionErr)
		return
	}
}

// applyActionResult executeAction 결과를 cooldown/disable 정책에 반영.
//   - close/close_and_alert만 처리.
//   - actionErr ≠ nil → cooldown 시작 + retryCount 증가 (disable 안 함, 다음 사이클에 retry)
//   - closed || manual → cooldown 정리 + ToggleRule(false)
//   - 그 외 (예: alert, partial close 모두 false) → no-op
func (re *RuleEngine) applyActionResult(rule AutoRule, closed, manual bool, actionErr error) {
	if rule.Action != "close" && rule.Action != "close_and_alert" {
		return
	}

	if actionErr != nil {
		re.mu.Lock()
		nextRetry := time.Now().Add(re.cooldownDur)
		re.cooldown[rule.ID] = nextRetry
		re.retryCount[rule.ID]++
		retry := re.retryCount[rule.ID]
		re.mu.Unlock()
		re.logger.Warn().
			Int64("ruleID", rule.ID).
			Int("retryCount", retry).
			Time("nextRetry", nextRetry).
			Err(actionErr).
			Msg("rule cooldown started — close 실패 후 retry 예약")
		return
	}

	if closed || manual {
		re.mu.Lock()
		delete(re.cooldown, rule.ID)
		delete(re.retryCount, rule.ID)
		re.mu.Unlock()
		if err := re.ToggleRule(rule.ID, false); err != nil {
			re.logger.Error().Err(err).Int64("ruleID", rule.ID).Msg("disable rule after close failed")
		}
	}
}

// isCoolingDown 자동청산 실패 후 cooldown 중인지 (만료 전이면 true).
func (re *RuleEngine) isCoolingDown(ruleID int64) bool {
	re.mu.RLock()
	defer re.mu.RUnlock()
	until, ok := re.cooldown[ruleID]
	return ok && time.Now().Before(until)
}

// SetCooldownDuration 자동청산 실패 후 재시도 대기시간 변경 (테스트/운영용).
func (re *RuleEngine) SetCooldownDuration(d time.Duration) {
	re.mu.Lock()
	defer re.mu.Unlock()
	re.cooldownDur = d
}

// computeValue 조건 타입에 따른 현재 값 계산
func (re *RuleEngine) computeValue(conditionType string, pair HedgedPositionPair) (float64, bool) {
	switch conditionType {
	case "pnl_usd":
		return pair.FuturesPnL, true

	case "pnl_percent":
		entryValue := re.calcEntryValue(pair)
		if entryValue == 0 {
			return 0, false
		}
		return (pair.FuturesPnL / entryValue) * 100, true

	case "funding_rate":
		// pair의 futuresLeg에서 거래소, 코인 추출
		leg := pair.FuturesLeg
		if leg == nil {
			leg = pair.ShortLeg
		}
		if leg == nil || re.exchangeMgr == nil {
			return 0, false
		}
		ex, ok := re.exchangeMgr.GetOverseasExchange(leg.Exchange)
		if !ok {
			return 0, false
		}
		frProvider, ok := ex.(exchange.FundingRateProvider)
		if !ok {
			return 0, false
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		coin := pair.Coin
		if pair.PairType == "spot_futures" && pair.SpotLeg != nil { // 선선 짝의 SpotLeg 는 롱 선물 다리, Coin 은 이미 공통 코드
			coin = exchange.ResolveCommonCoin(pair.SpotLeg.Exchange, pair.Coin) // 업비트 MEME2 짝 → MEME
		}
		rate, err := frProvider.GetFundingRate(ctx, coin)
		if err != nil {
			re.logger.Warn().Err(err).Str("pairID", pair.PairID).Msg("funding rate 조회 실패")
			return 0, false
		}
		return rate, true

	case "hold_time":
		// threshold는 시간 단위 (예: 24 = 24시간)
		re.mu.RLock()
		firstSeen, exists := re.firstSeen[pair.PairID]
		re.mu.RUnlock()
		if !exists {
			return 0, false
		}
		hours := time.Since(firstSeen).Hours()
		return hours, true

	case "trailing_stop":
		// threshold는 % 단위 (예: 10 = 최고점에서 10% 하락)
		re.mu.RLock()
		peak, exists := re.peakPnL[pair.PairID]
		re.mu.RUnlock()
		if !exists {
			return 0, false
		}
		if peak <= 0 {
			// 이익이 없었으면 트레일링 의미 없음
			return 0, false
		}
		dropPct := (peak - pair.FuturesPnL) / peak * 100
		return dropPct, true

	default:
		return 0, false
	}
}

// calcEntryValue 진입 가치 계산 (PnL% 기준)
func (re *RuleEngine) calcEntryValue(pair HedgedPositionPair) float64 {
	if pair.FuturesLeg != nil && pair.FuturesLeg.EntryPrice > 0 {
		return pair.FuturesLeg.EntryPrice * pair.MatchedSize
	}
	if pair.ShortLeg != nil && pair.ShortLeg.EntryPrice > 0 {
		return pair.ShortLeg.EntryPrice * pair.MatchedSize
	}
	return 0
}

// matchesOperator 연산자 비교
func (re *RuleEngine) matchesOperator(operator string, value, threshold float64) bool {
	switch operator {
	case "gte":
		return value >= threshold
	case "lte":
		return value <= threshold
	default:
		return false
	}
}

// executeAction 액션 실행. close/close_and_alert인 경우 결과 반환:
//   - closed=true: 청산 정상 완료 → 호출자가 rule disable
//   - manual=true: [MANUAL]/[CRITICAL] 결과 (한쪽만 청산 등) 또는 주문 결과 확인 불가 / 자동 재시도 금지 에러 → 사용자 인지 후 재활성용 disable
//   - err≠nil: 실패 → 호출자가 cooldown 적용 (disable 안 함)
//   - alert는 모두 false/false/nil
func (re *RuleEngine) executeAction(ctx context.Context, rule AutoRule, pair HedgedPositionPair, value float64) (closed bool, manual bool, err error) {
	msg := fmt.Sprintf("[규칙:%s] %s %s=%.4f (임계값%s%.4f) → %s",
		rule.Name, pair.Coin, rule.ConditionType,
		value,
		rule.Operator, rule.Threshold, rule.Action)

	switch rule.Action {
	case "alert":
		re.notifyFn(msg)
		return false, false, nil

	case "close":
		re.logger.Warn().Str("pairID", pair.PairID).Msg("auto close triggered")
		return re.runAutoClose(ctx, rule, pair)

	case "close_and_alert":
		re.notifyFn(msg)
		re.logger.Warn().Str("pairID", pair.PairID).Msg("auto close_and_alert triggered")
		return re.runAutoClose(ctx, rule, pair)
	}
	return false, false, nil
}

// runAutoClose CloseHedgedPair 호출 + 결과 분류. close/close_and_alert 공통 로직.
func (re *RuleEngine) runAutoClose(ctx context.Context, rule AutoRule, pair HedgedPositionPair) (closed bool, manual bool, err error) {
	result, callErr := re.closeSvc.CloseHedgedPair(ctx, pair.PairID, 0, true)
	if callErr != nil {
		re.logger.Error().Err(callErr).Str("pairID", pair.PairID).Msg("auto close failed")
		re.notifyFn(fmt.Sprintf("[규칙:%s] 자동청산 실패: %s - %v", rule.Name, pair.PairID, callErr))
		// OD-2: 결과 확인 불가 주문 (AC-4) / 주문 전 거부·국내 확인 체결 0 은 자동 재시도 금지 → manual 분류 (규칙 비활성), cooldown 재시도 없음.
		if errors.Is(callErr, exchange.ErrOrderOutcomeUnknown) || errors.Is(callErr, errManualClose) {
			return false, true, nil
		}
		return false, false, callErr
	}
	re.notifyFn(fmt.Sprintf("[규칙:%s] 자동청산 완료: %s\n%s", rule.Name, pair.PairID, result))
	if strings.Contains(result, "[MANUAL]") || strings.Contains(result, "[CRITICAL]") {
		return false, true, nil
	}
	return true, false, nil
}

// recordTrigger last_triggered 및 trigger_count 갱신
func (re *RuleEngine) recordTrigger(id int64) {
	_, err := re.db.Exec(
		`UPDATE auto_rules SET last_triggered = datetime('now'), trigger_count = trigger_count + 1 WHERE id = ?`,
		id,
	)
	if err != nil {
		re.logger.Error().Err(err).Int64("id", id).Msg("recordTrigger failed")
	}
}

// ========== CRUD ==========

// CreateRule 규칙 생성
func (re *RuleEngine) CreateRule(rule *AutoRule) (int64, error) {
	res, err := re.db.Exec(
		`INSERT INTO auto_rules (name, coin, condition_type, operator, threshold, action, enabled)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		rule.Name, rule.Coin, rule.ConditionType, rule.Operator, rule.Threshold, rule.Action,
		boolToInt(rule.Enabled),
	)
	if err != nil {
		return 0, fmt.Errorf("create rule: %w", err)
	}
	return res.LastInsertId()
}

// UpdateRule 규칙 수정
func (re *RuleEngine) UpdateRule(rule *AutoRule) error {
	_, err := re.db.Exec(
		`UPDATE auto_rules SET name=?, coin=?, condition_type=?, operator=?, threshold=?, action=?, enabled=?
		 WHERE id=?`,
		rule.Name, rule.Coin, rule.ConditionType, rule.Operator, rule.Threshold, rule.Action,
		boolToInt(rule.Enabled), rule.ID,
	)
	if err != nil {
		return fmt.Errorf("update rule: %w", err)
	}
	return nil
}

// DeleteRule 규칙 삭제
func (re *RuleEngine) DeleteRule(id int64) error {
	_, err := re.db.Exec(`DELETE FROM auto_rules WHERE id=?`, id)
	if err != nil {
		return fmt.Errorf("delete rule: %w", err)
	}
	return nil
}

// GetRules 전체 규칙 조회
func (re *RuleEngine) GetRules() ([]AutoRule, error) {
	rows, err := re.db.Query(
		`SELECT id, name, coin, condition_type, operator, threshold, action, enabled,
		        COALESCE(created_at,''), COALESCE(last_triggered,''), COALESCE(trigger_count,0)
		 FROM auto_rules ORDER BY id`,
	)
	if err != nil {
		return nil, fmt.Errorf("get rules: %w", err)
	}
	defer rows.Close()

	var rules []AutoRule
	for rows.Next() {
		var r AutoRule
		var enabledInt int
		if err := rows.Scan(
			&r.ID, &r.Name, &r.Coin, &r.ConditionType, &r.Operator,
			&r.Threshold, &r.Action, &enabledInt,
			&r.CreatedAt, &r.LastTriggered, &r.TriggerCount,
		); err != nil {
			return nil, fmt.Errorf("get rules scan: %w", err)
		}
		r.Enabled = enabledInt != 0
		rules = append(rules, r)
	}
	if rules == nil {
		rules = []AutoRule{}
	}
	return rules, nil
}

// GetRule 단일 규칙 조회
func (re *RuleEngine) GetRule(id int64) (*AutoRule, error) {
	row := re.db.QueryRow(
		`SELECT id, name, coin, condition_type, operator, threshold, action, enabled,
		        COALESCE(created_at,''), COALESCE(last_triggered,''), COALESCE(trigger_count,0)
		 FROM auto_rules WHERE id=?`, id,
	)
	var r AutoRule
	var enabledInt int
	if err := row.Scan(
		&r.ID, &r.Name, &r.Coin, &r.ConditionType, &r.Operator,
		&r.Threshold, &r.Action, &enabledInt,
		&r.CreatedAt, &r.LastTriggered, &r.TriggerCount,
	); err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("rule not found: %d", id)
		}
		return nil, fmt.Errorf("get rule: %w", err)
	}
	r.Enabled = enabledInt != 0
	return &r, nil
}

// ToggleRule 규칙 활성/비활성 전환
func (re *RuleEngine) ToggleRule(id int64, enabled bool) error {
	_, err := re.db.Exec(`UPDATE auto_rules SET enabled=? WHERE id=?`, boolToInt(enabled), id)
	if err != nil {
		return fmt.Errorf("toggle rule: %w", err)
	}
	return nil
}

// boolToInt SQLite boolean 저장용
func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
