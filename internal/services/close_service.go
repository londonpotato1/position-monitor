// Package services - CloseService: 청산/분할 로직
//
// 다른 봇 app.go의 CloseHedgedPair, CloseUnmatchedPosition,
// GradualCloseHedgedPair, GradualCloseUnmatched 로직을 서비스로 추출.
//
// 핵심 보존 로직:
// - 국내 거래소 매도 시 Bid * 0.98 가격
// - 해외 선물 ReduceOnly 시장가
// - 국내-해외는 순차 (국내 먼저), 해외-해외는 병렬
// - [MANUAL] 경고: 한쪽만 성공 시
package services

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/londonpotato1/position-monitor/internal/config"
	"github.com/londonpotato1/position-monitor/internal/exchange"
	"github.com/londonpotato1/position-monitor/internal/gap"
	"github.com/londonpotato1/position-monitor/internal/notify"
	"github.com/londonpotato1/position-monitor/internal/price"
	"github.com/londonpotato1/position-monitor/internal/services/close_walk"

	"github.com/rs/zerolog"
)

// 분할청산 공통 파라미터 상수
const (
	gradualAbsorptionRate = 0.40
	gradualOrderInterval  = 100 * time.Millisecond // rate limit 안전 간격
	gradualMaxSlippagePct = 0.5                    // 슬리피지 0.5% 초과 시 중단
	gradualMaxSpreadPct   = 1.0                    // 스프레드 1% 초과 시 중단
)

type asyncNotifier interface {
	SendAsync(message string)
}

// CloseWalkConfig walk 적용 설정. config.yaml의 close_walk 블록과 1:1.
type CloseWalkConfig struct {
	Enabled                 bool    // 기본 false (안전 배포)
	AbsorptionRate          float64 // Mode A 기본 40.0 (KimchiAbsorptionRate)
	ImmediateSlippageCapPct float64 // Mode B 기본 0.5 (%)
	StaleThresholdMs        int     // 기본 2000 (호가 staleness)
}

// DefaultCloseWalkConfig walk 비활성 안전 기본값.
func DefaultCloseWalkConfig() CloseWalkConfig {
	return CloseWalkConfig{
		Enabled:                 false,
		AbsorptionRate:          close_walk.KimchiAbsorptionRate, // 40.0
		ImmediateSlippageCapPct: 0.5,
		StaleThresholdMs:        2000,
	}
}

// GradualProgressEvent 분할청산 진행 이벤트
type GradualProgressEvent struct {
	Key       string  `json:"key"`
	Remaining float64 `json:"remaining"`
	Total     float64 `json:"total"`
	Progress  float64 `json:"progress"`
}

// GradualLogEvent 분할청산 로그 이벤트
type GradualLogEvent struct {
	Key     string `json:"key"`
	Message string `json:"message"`
}

// GradualEventCallback 분할청산 이벤트 콜백 (Wails EventsEmit 대체)
type GradualEventCallback func(eventType string, data interface{})

// CloseService 청산/분할 서비스
type CloseService struct {
	exchangeMgr        *ExchangeManager
	logger             zerolog.Logger
	eventCallback      GradualEventCallback
	historySvc         *HistoryService
	notifier           asyncNotifier
	cfg                *config.Config
	gapCalc            *gap.GapCalculator // Wave G1 주입 (nil 이면 threshold gate skip)
	taskManager        *TaskManager       // Wave G2 주입 (nil 이면 UI 상태/제어 없이 동작)
	calcCloseWalk      func(close_walk.CloseWalkParams) (*close_walk.CloseWalkResult, error)
	applyAbsorption    func(walkQty, rate float64) float64
	closeWalkConfig    CloseWalkConfig
	partialFillBlocked atomic.Bool
	inFlightMu         sync.Mutex
	inFlightOps        map[string]*operationState
	inFlightEnded      map[string]time.Time // 끝난 청산 pairID → 끝난 시각 (60초만, ClosingFutures)
}

// operationState in-flight 청산 작업의 메타.
type operationState struct {
	operationID string
	pairID      string
	startedAt   time.Time
	mode        string
}

// NewCloseService 새 CloseService 생성
func NewCloseService(exchangeMgr *ExchangeManager, logger zerolog.Logger) *CloseService {
	return &CloseService{
		exchangeMgr:     exchangeMgr,
		logger:          logger.With().Str("component", "close_service").Logger(),
		inFlightOps:     make(map[string]*operationState),
		calcCloseWalk:   close_walk.CalcCloseDepth,
		applyAbsorption: close_walk.ApplyAbsorptionRate,
	}
}

// SetEventCallback 분할청산 이벤트 콜백 설정 (Wails EventsEmit 연결)
func (cs *CloseService) SetEventCallback(cb GradualEventCallback) {
	cs.eventCallback = cb
}

// SetHistoryService 청산 히스토리 서비스 연결
func (cs *CloseService) SetHistoryService(svc *HistoryService) {
	cs.historySvc = svc
}

// SetNotifier Telegram 알림 주입 (CRITICAL rollback 알림 용).
func (cs *CloseService) SetNotifier(n *notify.TelegramNotifier) {
	cs.notifier = n
}

// SetConfig 병렬/롤백 동작 제어 파라미터 주입.
func (cs *CloseService) SetConfig(cfg *config.Config) {
	cs.cfg = cfg
}

// SetGapCalculator Wave G1 갭 계산기 주입. threshold gate 에서 사용.
func (cs *CloseService) SetGapCalculator(g *gap.GapCalculator) {
	cs.gapCalc = g
}

// SetTaskManager Wave G2 작업 매니저 주입. 분할청산 작업 등록/상태/제어 용.
func (cs *CloseService) SetTaskManager(tm *TaskManager) {
	cs.taskManager = tm
}

// SetCloseWalkProvider walk 함수 주입 + config 설정 (DI). cfg.Enabled=false면 walk 비활성.
// calc, apply가 nil이면 패키지 기본 함수 사용 (테스트에서 non-nil 주입으로 교체).
func (cs *CloseService) SetCloseWalkProvider(
	calc func(close_walk.CloseWalkParams) (*close_walk.CloseWalkResult, error),
	apply func(walkQty, rate float64) float64,
	cfg CloseWalkConfig,
) {
	if calc != nil {
		cs.calcCloseWalk = calc
	}
	if apply != nil {
		cs.applyAbsorption = apply
	}
	cs.closeWalkConfig = cfg
}

// IsCloseWalkEnabled walk 활성 여부.
func (cs *CloseService) IsCloseWalkEnabled() bool {
	return cs.closeWalkConfig.Enabled
}

// ResetPartialFillBlock 운영자 수동 호출용 — partialFillBlocked 해제.
// gradual chunk 부분 실패 또는 parallel drain timeout 후 운영자가 잔고/포지션 정리 후 호출.
func (cs *CloseService) ResetPartialFillBlock() {
	cs.partialFillBlocked.Store(false)
	cs.logger.Warn().Msg("[Manual] partialFillBlocked 해제 — 청산 재개 가능")
}

// IsPartialFillBlocked 현재 차단 상태.
func (cs *CloseService) IsPartialFillBlocked() bool {
	return cs.partialFillBlocked.Load()
}

// acquireInFlight pairID 청산 진입 시 호출. 이미 진행 중이면 fail-closed.
// 반환된 release는 동기 함수면 defer, 비동기 함수면 goroutine 종료 시 defer로 호출한다.
func (cs *CloseService) acquireInFlight(pairID, mode string) (func(), error) {
	cs.inFlightMu.Lock()
	defer cs.inFlightMu.Unlock()

	if cs.inFlightOps == nil {
		cs.inFlightOps = make(map[string]*operationState)
	}
	if existing, ok := cs.inFlightOps[pairID]; ok {
		return nil, fmt.Errorf("[BLOCKED] pairID %s 청산 진행 중 (operationID=%s, mode=%s, startedAt=%s)",
			pairID, existing.operationID, existing.mode, existing.startedAt.Format(time.RFC3339))
	}

	now := time.Now()
	op := &operationState{
		operationID: fmt.Sprintf("op_%d_%d", now.UnixNano(), rand.Int63()),
		pairID:      pairID,
		startedAt:   now,
		mode:        mode,
	}
	cs.inFlightOps[pairID] = op

	cs.logger.Info().Str("pairID", pairID).Str("operationID", op.operationID).Str("mode", mode).
		Msg("[InFlight] 청산 진입 acquired")

	return func() {
		cs.inFlightMu.Lock()
		defer cs.inFlightMu.Unlock()
		delete(cs.inFlightOps, pairID)
		end := time.Now()
		for id, at := range cs.inFlightEnded { // 60초 넘은 기록은 새 기록을 남길 때 지운다
			if end.Sub(at) >= time.Minute {
				delete(cs.inFlightEnded, id)
			}
		}
		if cs.inFlightEnded == nil {
			cs.inFlightEnded = make(map[string]time.Time)
		}
		cs.inFlightEnded[pairID] = end
		cs.logger.Info().Str("pairID", pairID).Str("operationID", op.operationID).
			Dur("elapsed", time.Since(op.startedAt)).
			Msg("[InFlight] 청산 release")
	}, nil
}

// IsInFlight pairID 진행 중 여부 (UI/디버깅 조회용).
func (cs *CloseService) IsInFlight(pairID string) bool {
	cs.inFlightMu.Lock()
	defer cs.inFlightMu.Unlock()
	_, ok := cs.inFlightOps[pairID]
	return ok
}

// ClosingFutures 이 앱의 청산이 그 선물 키 (거래소 + 원시 선물 심볼) 를 건드리는 중이거나 끝난 지 60초 안이면 true
// (청산 알림 안전망이 제 청산에 울리지 않게). 미매칭은 키를 그대로 찾고 (Gate 심볼에 "_" — 쪼개지 않는다),
// sf "현물거래소_선물거래소_코인" 은 선물 거래소, ff "롱거래소_숏거래소_코인_ff" 는 두 거래소 중 하나 + 코인으로 맞춘다.
func (cs *CloseService) ClosingFutures(exName, symbol string) bool {
	cs.inFlightMu.Lock()
	defer cs.inFlightMu.Unlock()
	now := time.Now()
	for _, side := range []string{"long", "short"} {
		id := unmatchedInFlightKey(exName, "futures", symbol, side)
		if _, ok := cs.inFlightOps[id]; ok || now.Sub(cs.inFlightEnded[id]) < time.Minute {
			return true
		}
	}
	var ids []string
	for id := range cs.inFlightOps {
		ids = append(ids, id)
	}
	for id, end := range cs.inFlightEnded {
		if now.Sub(end) < time.Minute {
			ids = append(ids, id)
		}
	}
	base := extractCoin(symbol)
	if exchange.ResolveFuturesSymbol(exName, base) != base {
		return false // 이 거래소 레지스트리가 다른 계약으로 바꾸는 코인 = 이름만 같은 다른 토큰 (Gate AI_USDT) — 짝 청산과 무관
	}
	coin, _ := normalize1000x(base)
	for _, id := range ids {
		ff := strings.HasSuffix(id, "_ff")
		p := strings.SplitN(strings.TrimSuffix(id, "_ff"), "_", 3)
		if len(p) != 3 {
			continue
		}
		// sf 코인은 현물 거래소 코드 (업비트 MEME2) → 공통 코드로 비교. ff 코인은 이미 공통 코드 (p[0] 은 롱 선물 거래소)
		c := p[2]
		if !ff {
			c = exchange.ResolveCommonCoin(p[0], p[2])
		}
		if !strings.HasPrefix(id, "unmatched_") && c == coin && (p[1] == exName || ff && p[0] == exName) {
			return true
		}
	}
	return false
}

func unmatchedInFlightKey(exchangeName, marketType, symbol, side string) string {
	return fmt.Sprintf("unmatched_%s_%s_%s_%s", exchangeName, marketType, symbol, side)
}

// recordClose 청산 결과를 히스토리에 기록 (실패해도 무시)
func (cs *CloseService) recordClose(record *CloseRecord) {
	if cs.historySvc == nil {
		return
	}
	if err := cs.historySvc.RecordClose(record); err != nil {
		cs.logger.Warn().Err(err).Str("coin", record.Coin).Msg("히스토리 기록 실패")
	}
}

// emitEvent 이벤트 발행 (콜백이 설정된 경우)
func (cs *CloseService) emitEvent(eventType string, data interface{}) {
	if cs.eventCallback != nil {
		cs.eventCallback(eventType, data)
	}
}

// CloseHedgedPair 헷지 포지션 쌍 청산
// pairID 형식: "upbit_bybit_ICP"
// quantity: 청산할 현물 수량. fullClose=true 면 quantity 는 무시되고 전량 청산.
func (cs *CloseService) CloseHedgedPair(ctx context.Context, pairID string, quantity float64, fullClose bool) (string, error) {
	release, err := cs.acquireInFlight(pairID, "manual_close")
	if err != nil {
		return "", err
	}
	defer release()

	if cs.partialFillBlocked.Load() {
		return "", fmt.Errorf("[BLOCKED] partialFillBlocked 활성 — 운영자 수동 reset 필요")
	}
	if !cs.IsCloseWalkEnabled() {
		return cs.closeHedgedPairLegacy(ctx, pairID, quantity, fullClose)
	}
	return cs.closeHedgedPairWithMode(ctx, pairID, quantity, fullClose,
		close_walk.ModeImmediate, cs.closeWalkConfig.ImmediateSlippageCapPct, 0, close_walk.Above)
}

// CloseHedgedPairWithMode walk 모드/캡을 지정해 헷지 포지션 쌍을 청산한다.
// 기존 Wails binding 호환을 위해 CloseHedgedPair 시그니처는 유지하고, UI Phase에서 이 helper를 연결한다.
func (cs *CloseService) CloseHedgedPairWithMode(
	ctx context.Context,
	pairID string,
	quantity float64,
	fullClose bool,
	mode close_walk.WalkMode,
	capPct float64,
	requiredPremium float64,
	condition close_walk.ThresholdCondition,
) (string, error) {
	release, err := cs.acquireInFlight(pairID, "manual_close")
	if err != nil {
		return "", err
	}
	defer release()

	return cs.closeHedgedPairWithMode(ctx, pairID, quantity, fullClose, mode, capPct, requiredPremium, condition)
}

func (cs *CloseService) closeHedgedPairWithMode(
	ctx context.Context,
	pairID string,
	quantity float64,
	fullClose bool,
	mode close_walk.WalkMode,
	capPct float64,
	requiredPremium float64,
	condition close_walk.ThresholdCondition,
) (string, error) {
	if cs.partialFillBlocked.Load() {
		return "", fmt.Errorf("[BLOCKED] partialFillBlocked 활성 — 운영자 수동 reset 필요")
	}
	if !cs.IsCloseWalkEnabled() {
		return cs.closeHedgedPairLegacy(ctx, pairID, quantity, fullClose)
	}
	return cs.closeHedgedPairWalk(ctx, pairID, quantity, fullClose, mode, capPct, requiredPremium, condition)
}

// closeHedgedPairLegacy 기존 전량 청산 경로. walk disabled 회귀 0 보장을 위해 원본 로직을 그대로 보존한다.
func (cs *CloseService) closeHedgedPairLegacy(ctx context.Context, pairID string, quantity float64, fullClose bool) (string, error) {
	parts := strings.SplitN(pairID, "_", 3)
	if len(parts) != 3 {
		return "", fmt.Errorf("잘못된 pairID 형식: %s", pairID)
	}
	spotExName := parts[0]
	futuresExName := parts[1]
	coin := parts[2]

	isDomesticSpot := cs.exchangeMgr.IsDomestic(spotExName)

	cs.logger.Info().Str("pairID", pairID).Str("coin", coin).Float64("quantity", quantity).
		Bool("fullClose", fullClose).Bool("isDomesticSpot", isDomesticSpot).Msg("헷지 쌍 청산 시작")

	// 해외 거래소 인스턴스 (선물)
	ovsEx, ok := cs.exchangeMgr.GetOverseasExchange(futuresExName)
	if !ok {
		return "", fmt.Errorf("해외 거래소 %s 연결 안됨", futuresExName)
	}

	closeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	// 선물 심볼 변환 (중앙 레지스트리)
	futuresCoin, factor := exchange.ResolveFuturesMapping(futuresExName, exchange.ResolveCommonCoin(spotExName, coin)) // 현물 coin 은 업비트 MEME2 그대로

	// 해외 선물 포지션 확인
	ovsPos, err := ovsEx.GetPosition(closeCtx, futuresCoin)
	if err != nil {
		return "", fmt.Errorf("해외 포지션 조회 실패: %w", err)
	}
	if ovsPos == nil || ovsPos.Size <= 0 {
		return "", fmt.Errorf("해외 %s 포지션 없음", futuresCoin)
	}

	if isDomesticSpot {
		return cs.closeDomesticHedge(closeCtx, spotExName, futuresExName, coin, futuresCoin, factor, quantity, fullClose, ovsPos, ovsEx, nil, "")
	}

	// 해외-해외 시나리오
	return cs.closeOverseasHedge(closeCtx, spotExName, futuresExName, coin, futuresCoin, factor, quantity, fullClose, ovsPos, ovsEx, nil, nil, "")
}

// closeHedgedPairWalk walk 기반 청산. enabled=true일 때만 호출된다.
func (cs *CloseService) closeHedgedPairWalk(
	ctx context.Context,
	pairID string,
	requestedQty float64,
	fullClose bool,
	mode close_walk.WalkMode,
	capPct float64,
	requiredPremium float64,
	condition close_walk.ThresholdCondition,
) (string, error) {
	parts := strings.SplitN(pairID, "_", 3)
	if len(parts) != 3 {
		return "", fmt.Errorf("잘못된 pairID 형식: %s", pairID)
	}
	spotExName, futuresExName, coin := parts[0], parts[1], parts[2]
	isDomesticSpot := cs.exchangeMgr.IsDomestic(spotExName)

	closeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	ovsEx, ok := cs.exchangeMgr.GetOverseasExchange(futuresExName)
	if !ok {
		return "", fmt.Errorf("해외 거래소 %s 연결 안됨", futuresExName)
	}
	futuresCoin, factor := exchange.ResolveFuturesMapping(futuresExName, exchange.ResolveCommonCoin(spotExName, coin)) // 현물 coin 은 업비트 MEME2 그대로
	ovsPos, err := ovsEx.GetPosition(closeCtx, futuresCoin)
	if err != nil {
		return "", fmt.Errorf("해외 포지션 조회 실패: %w", err)
	}
	if ovsPos == nil || ovsPos.Size <= 0 {
		return "", fmt.Errorf("해외 %s 포지션 없음", futuresCoin)
	}

	var maxSpot float64
	var krBook *exchange.Orderbook
	var fx float64
	var spotOvsEx exchange.OverseasExchange
	if isDomesticSpot {
		domEx, ok := cs.exchangeMgr.GetDomesticExchange(spotExName)
		if !ok {
			return "", fmt.Errorf("국내 거래소 %s 연결 안됨", spotExName)
		}
		bal, err := domEx.GetBalance(closeCtx, coin)
		if err != nil {
			return "", fmt.Errorf("국내 잔고 조회 실패: %w", err)
		}
		if bal == nil || bal.Free <= 0 {
			return "", fmt.Errorf("국내 %s 보유량 없음", coin)
		}
		maxSpot = bal.Free
		krBook, err = domEx.GetOrderbook(closeCtx, coin)
		if err != nil {
			return "", fmt.Errorf("국내 오더북 조회 실패: %w", err)
		}
		fx = cs.closeWalkFX(closeCtx, domEx)
	} else {
		var ok bool
		spotOvsEx, ok = cs.exchangeMgr.GetOverseasExchange(spotExName)
		if !ok {
			return "", fmt.Errorf("해외 거래소 %s 연결 안됨", spotExName)
		}
		bals, err := spotOvsEx.GetAllBalances(closeCtx)
		if err != nil {
			return "", fmt.Errorf("해외 현물 잔고 조회 실패: %w", err)
		}
		bal, exists := bals[coin]
		if !exists || bal == nil || bal.Total <= 0 {
			return "", fmt.Errorf("해외 %s 현물 보유량 없음", coin)
		}
		maxSpot = bal.Total
		krBook, err = spotOvsEx.GetSpotOrderbook(closeCtx, coin)
		if err != nil {
			return "", fmt.Errorf("해외 현물 오더북 조회 실패: %w", err)
		}
		fx = 1.0
	}

	frBook, err := ovsEx.GetFuturesOrderbook(closeCtx, futuresCoin)
	if err != nil {
		return "", fmt.Errorf("해외 선물 오더북 조회 실패: %w", err)
	}
	if cs.closeWalkOrderbookStale(krBook) || cs.closeWalkOrderbookStale(frBook) {
		cs.logger.Warn().Str("pairID", pairID).Msg("[Walk] 호가창 stale → legacy fallback")
		return cs.closeHedgedPairLegacy(ctx, pairID, requestedQty, fullClose)
	}

	maxCloseSpot := ovsPos.Size * factor
	if maxSpot < maxCloseSpot {
		maxCloseSpot = maxSpot
	}
	closeQty := requestedQty
	if fullClose {
		closeQty = maxCloseSpot
	} else {
		if requestedQty <= 0 {
			return "", fmt.Errorf("청산 수량이 0 이하입니다: %.4f", requestedQty)
		}
		if requestedQty > maxCloseSpot+1e-9 {
			return "", fmt.Errorf("청산 수량 %.4f 가 최대 %.4f 를 초과합니다", requestedQty, maxCloseSpot)
		}
	}
	if closeQty > maxCloseSpot {
		closeQty = maxCloseSpot
	}

	closeSide := "sell"
	if ovsPos.Side == "long" {
		closeSide = "buy"
	}
	walk, err := cs.calcCloseWalk(close_walk.CloseWalkParams{
		KrBook:          krBook,
		FrBook:          frBook,
		Remaining:       closeQty,
		Fx:              fx,
		CloseSide:       closeSide,
		Mode:            mode,
		SlippageCapPct:  capPct,
		RequiredPremium: requiredPremium,
		Condition:       condition,
	})
	if err != nil {
		return "", fmt.Errorf("walk error: %w", err)
	}
	if walk == nil || !validPositive(walk.Qty) {
		reason := "nil-or-invalid"
		if walk != nil && walk.RejectReason != "" {
			reason = walk.RejectReason
		}
		cs.logger.Info().Str("pairID", pairID).Str("reason", reason).Msg("[Walk] qty=0 — 청산 조건 미달")
		return fmt.Sprintf("[Walk] 청산 조건 미달: %s", reason), nil
	}

	finalQty := walk.Qty
	if mode == close_walk.ModePremium {
		finalQty = cs.applyAbsorption(walk.Qty, cs.closeWalkConfig.AbsorptionRate)
	}
	if !validPositive(finalQty) {
		return fmt.Sprintf("[Walk] 청산 조건 미달: finalQty=%.6f", finalQty), nil
	}
	if mode == close_walk.ModeImmediate && walk.Qty < closeQty-1e-9 {
		msg := fmt.Sprintf("⚠️ [Walk-Immediate] %s 부분 청산: 요청 %.4f, walk %.4f (cap %.2f%% / 슬리피지 %.4f%%)",
			pairID, closeQty, walk.Qty, capPct, walk.AvgSlippagePct)
		cs.logger.Warn().Str("pairID", pairID).Msg(msg)
		cs.emitEvent("close_walk:partial", msg)
		if cs.notifier != nil {
			cs.notifier.SendAsync(msg)
		}
	}

	modeName := "immediate"
	if mode == close_walk.ModePremium {
		modeName = "premium"
	}
	cs.logger.Info().Str("pairID", pairID).Str("mode", modeName).
		Float64("walkQty", walk.Qty).Float64("finalQty", finalQty).Int("levels", walk.Levels).
		Float64("worstKr", walk.WorstKrPrice).Float64("worstFr", walk.WorstFrPrice).
		Float64("avgSlipPct", walk.AvgSlippagePct).Float64("avgPremium", walk.AvgPremium).Msg("[Walk] 결정")

	if cs.closeWalkBelowMinNotional(isDomesticSpot, finalQty, walk) {
		return fmt.Sprintf("[Walk] 최소 주문금액 미달: qty %.6f", finalQty), nil
	}
	if isDomesticSpot {
		return cs.closeDomesticHedge(closeCtx, spotExName, futuresExName, coin, futuresCoin, factor, finalQty, false, ovsPos, ovsEx, walk, closeSide)
	}
	return cs.closeOverseasHedge(closeCtx, spotExName, futuresExName, coin, futuresCoin, factor, finalQty, false, ovsPos, ovsEx, spotOvsEx, walk, closeSide)
}

func (cs *CloseService) closeWalkOrderbookStale(ob *exchange.Orderbook) bool {
	if ob == nil || ob.UpdatedAt.IsZero() {
		return true
	}
	thresholdMs := cs.closeWalkConfig.StaleThresholdMs
	if thresholdMs <= 0 {
		thresholdMs = DefaultCloseWalkConfig().StaleThresholdMs
	}
	return time.Since(ob.UpdatedAt) > time.Duration(thresholdMs)*time.Millisecond
}

func (cs *CloseService) closeWalkFX(ctx context.Context, domEx exchange.DomesticExchange) float64 {
	if ticker, err := domEx.GetTicker(ctx, "USDT"); err == nil && ticker != nil {
		if ticker.Price > 0 {
			return ticker.Price
		}
		if ticker.Bid > 0 {
			return ticker.Bid
		}
	}
	return 1400.0
}

func (cs *CloseService) closeWalkBelowMinNotional(isDomesticSpot bool, qty float64, walk *close_walk.CloseWalkResult) bool {
	if walk == nil || qty <= 0 {
		return true
	}
	if isDomesticSpot && walk.AvgKrPrice > 0 && qty*walk.AvgKrPrice < 5000 {
		return true
	}
	if walk.AvgFrPrice > 0 && qty*walk.AvgFrPrice < 5.0 {
		return true
	}
	return false
}

func (cs *CloseService) gradualWalkChunk(
	krBook, frBook *exchange.Orderbook,
	remaining, fx float64,
	futuresOppSide string,
	writeLog func(string),
	label string,
) (float64, bool) {
	if !cs.IsCloseWalkEnabled() {
		return 0, false
	}
	// QA-3 A5: stale orderbook 가드 — WS-1호가/depth=20 버그로 walk_qty=0 spin 방지.
	// stale 이면 (0, false) 반환해 caller 가 absorption chunk fallback 사용.
	if cs.closeWalkOrderbookStale(krBook) || cs.closeWalkOrderbookStale(frBook) {
		writeLog(fmt.Sprintf("[%s] walk skip -- orderbook stale, absorption fallback", label))
		return 0, false
	}
	closeSide := "sell"
	if futuresOppSide == "sell" {
		closeSide = "buy"
	}
	walk, err := cs.calcCloseWalk(close_walk.CloseWalkParams{
		KrBook:         krBook,
		FrBook:         frBook,
		Remaining:      remaining,
		Fx:             fx,
		CloseSide:      closeSide,
		Mode:           close_walk.ModeImmediate,
		SlippageCapPct: cs.closeWalkConfig.ImmediateSlippageCapPct,
	})
	if err != nil {
		writeLog(fmt.Sprintf("[%s] walk 계산 실패 -- 기존 chunk 경로 사용: %v", label, err))
		return 0, false
	}
	if walk == nil || !validPositive(walk.Qty) {
		reason := "nil-or-invalid"
		if walk != nil && walk.RejectReason != "" {
			reason = walk.RejectReason
		}
		writeLog(fmt.Sprintf("[%s] walk qty=0 -- chunk 스킵: %s", label, reason))
		return 0, true
	}
	qty := walk.Qty
	if qty > remaining {
		qty = remaining
	}
	writeLog(fmt.Sprintf("[%s] walk chunk %.6f (remaining %.6f, slip %.4f%%)", label, qty, remaining, walk.AvgSlippagePct))
	return qty, true
}

func cloneOrderbookForSingleLegWalk(ob *exchange.Orderbook, side string) *exchange.Orderbook {
	if ob == nil {
		return nil
	}
	book := &exchange.Orderbook{Symbol: ob.Symbol, Timestamp: ob.Timestamp, UpdatedAt: ob.UpdatedAt}
	if side == "buy" {
		levels := append([]exchange.OrderbookEntry(nil), ob.Asks...)
		book.Asks = append([]exchange.OrderbookEntry(nil), levels...)
		book.Bids = append([]exchange.OrderbookEntry(nil), levels...)
		return book
	}
	levels := append([]exchange.OrderbookEntry(nil), ob.Bids...)
	book.Bids = append([]exchange.OrderbookEntry(nil), levels...)
	book.Asks = append([]exchange.OrderbookEntry(nil), levels...)
	return book
}

func (cs *CloseService) blockGradualPartialFill(label, coin string, orderNum int, failedLeg, filledLeg string, filledQty float64, writeLog func(string)) {
	msg := fmt.Sprintf("[%s] #%d [CRITICAL][MANUAL] %s 실패, %s %.4f 체결 — 단방향 노출 위험", label, orderNum, failedLeg, filledLeg, filledQty)
	writeLog(msg)
	cs.partialFillBlocked.Store(true)
	if cs.notifier != nil {
		cs.notifier.SendAsync(fmt.Sprintf(
			"🚨🚨 [%s] gradual chunk #%d 부분 체결 — 단방향 노출\n"+
				"%s: 실패\n%s 체결: %.4f\n수동 확인 필요\n"+
				"후속 chunk 차단됨 (partialFillBlocked=true)",
			coin, orderNum, failedLeg, filledLeg, filledQty))
	}
}

func validPositive(v float64) bool {
	return v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0)
}

// closeDomesticHedge 체결 확인 타이밍 / 선물 부분체결 허용오차 (package var = 테스트 조정용).
var (
	domesticFillWait        = 2 * time.Second        // REST 경로: 국내 매도 후 첫 상태 조회까지 대기
	domesticRequeryBound    = 2 * time.Second        // 비종료 → 잔량 취소 후 종료 상태 재조회 상한 (CloseHedgedPair 30 s 예산 안)
	domesticRequeryInterval = 250 * time.Millisecond // 재조회 간격
	futuresPartialFillTol   = 0.01                   // 선물 Filled < 요청×(1−tol) 이면 부분체결 (step truncation 차이는 무시)
)

// errManualClose 자동 재시도하면 안 되는 [MANUAL] 청산 중단 (주문 전 거부 / 국내 확인 체결 0).
// 규칙엔진이 errors.Is 로 manual 분류한다 (규칙 비활성, cooldown 재시도 없음).
var errManualClose = errors.New("자동 재시도 금지")

// closeDomesticHedge 국내-해외 헷지 청산 (순차: 국내 먼저)
func (cs *CloseService) closeDomesticHedge(
	ctx context.Context,
	spotExName, futuresExName, coin, futuresCoin string,
	factor, quantity float64,
	fullClose bool,
	ovsPos *exchange.Position,
	ovsEx exchange.OverseasExchange,
	walkResult *close_walk.CloseWalkResult,
	closeSide string,
) (string, error) {
	// OD-6(c): 이 거래소들의 선물 어댑터는 Filled 를 보고하지 않아, 실제 체결돼도 아래 AC-5 게이트가 국내 rollback → 단방향 노출.
	// hyperliquid: 지정가는 IOC 무시하고 GTC 발주, resting 주문을 Success+Filled 0 으로 반환 (hyperliquid/client.go PlaceFuturesOrder).
	switch futuresExName {
	case "okx", "kucoin", "htx", "gate", "mexc", "lighter", "hyperliquid":
		return "", fmt.Errorf("[MANUAL] %s 선물은 체결 수량 미보고 — 국내 헷지 자동 청산 불가 (주문 없음), 거래소에서 수동 청산 필요 (%w)", futuresExName, errManualClose)
	}
	domEx, ok := cs.exchangeMgr.GetDomesticExchange(spotExName)
	if !ok {
		return "", fmt.Errorf("국내 거래소 %s 연결 안됨", spotExName)
	}
	domBal, err := domEx.GetBalance(ctx, coin)
	if err != nil {
		return "", fmt.Errorf("국내 잔고 조회 실패: %w", err)
	}
	if domBal == nil || domBal.Free <= 0 {
		return "", fmt.Errorf("국내 %s 보유량 없음", coin)
	}

	maxSpot := domBal.Free
	maxFutures := ovsPos.Size
	maxCloseSpot := maxFutures * factor
	if maxSpot < maxCloseSpot {
		maxCloseSpot = maxSpot
	}

	var spotCloseSize float64
	if fullClose {
		spotCloseSize = maxCloseSpot
	} else {
		if quantity <= 0 {
			return "", fmt.Errorf("청산 수량이 0 이하입니다: %.4f", quantity)
		}
		if quantity > maxCloseSpot+1e-9 {
			return "", fmt.Errorf("청산 수량 %.4f 가 최대 %.4f 를 초과합니다", quantity, maxCloseSpot)
		}
		spotCloseSize = quantity
	}
	futuresCloseSize := spotCloseSize / factor

	cs.logger.Info().Float64("domesticFree", domBal.Free).Float64("futuresSize", ovsPos.Size).
		Float64("spotCloseSize", spotCloseSize).Float64("futuresCloseSize", futuresCloseSize).
		Msg("청산 수량 계산 (국내 현물)")

	// 국내 매도: legacy는 지정가 (Bid * 0.98), walk는 WorstKr 기반 IOC 성격 limit.
	ticker, err := domEx.GetTicker(ctx, coin)
	if err != nil || ticker == nil {
		return "", fmt.Errorf("국내 시세 조회 실패: %w", err)
	}
	limitPrice := ticker.Bid * 0.98
	if limitPrice <= 0 {
		limitPrice = ticker.Price * 0.98
	}
	if walkResult != nil {
		if p := close_walk.CalcCloseDomesticFloor(walkResult.WorstKrPrice, closeSide); p > 0 {
			limitPrice = p
		}
	}
	limitPrice = price.AdjustTickSize(limitPrice, spotExName, "sell")

	// walk path: WorstKr floor 기반 limit 은 즉시 체결 못하면 stale 이므로 IOC.
	// legacy path: Bid*0.98 limit 은 호가창에 남겨 체결 대기하는 GTC.
	domTIF := ""
	if walkResult != nil {
		domTIF = exchange.TimeInForceIOC
	}
	domOrder, err := domEx.PlaceOrder(ctx, &exchange.OrderRequest{
		Symbol:      coin,
		Side:        "sell",
		OrderType:   exchange.OrderTypeLimit,
		Amount:      spotCloseSize,
		Price:       limitPrice,
		TimeInForce: domTIF,
	})
	if err != nil {
		return "", fmt.Errorf("국내 매도 주문 실패: %w", err)
	}
	if domOrder == nil || !domOrder.Success {
		msg := "알 수 없는 오류"
		if domOrder != nil {
			msg = domOrder.Message
		}
		return "", fmt.Errorf("국내 매도 주문 실패: %s", msg)
	}

	cs.logger.Info().Str("orderID", domOrder.OrderID).Float64("price", limitPrice).
		Float64("amount", spotCloseSize).Msg("국내 매도 주문 생성")

	// 체결 확인 (AC-6): 확인 체결량은 요청량이 아니라 종료 상태 주문의 체결량만 채택.
	// 종료 판정은 Success 가 아닌 Status — Upbit done/cancel, Bithumb 어댑터 매핑 filled/cancelled (Bithumb Success 는 상태 무관 true).
	filledQty := 0.0
	terminal := false
	var lastStatus string
	var observedQty float64 // 마지막 조회 체결량 — unknown 알림 문구 전용, 체결 보고/선물 수량에 절대 사용 안 함 (OD-5)
	var queryErr, cancelErr error
	if sub, ok := domEx.(exchange.FillSubscriber); ok {
		fillCh := sub.SubscribeFill(domOrder.OrderID)
		defer sub.UnsubscribeFill(domOrder.OrderID)

		timer := time.NewTimer(10 * time.Second)
		defer timer.Stop()

		select {
		case event := <-fillCh:
			// trade 등 비종료 이벤트는 아래 REST 확인으로 넘긴다.
			if event.State == "done" || event.State == "cancel" {
				filledQty, terminal, lastStatus = event.ExecutedVolume, true, event.State
			}
		case <-timer.C:
		}
	} else {
		time.Sleep(domesticFillWait)
	}

	if !terminal {
		// 비종료 → 잔량 취소 → bounded 재조회 (OD-4). 취소는 비동기 접수라 취소 응답/에러가 아닌 재조회 상태로 판단 (G2).
		var deadline time.Time
		for {
			res, err := domEx.GetOrderStatus(ctx, domOrder.OrderID, coin)
			queryErr = err
			if err == nil && res != nil {
				lastStatus, observedQty = res.Status, res.Filled
				if s := res.Status; s == "done" || s == "cancel" || s == "filled" || s == "cancelled" {
					filledQty, terminal = res.Filled, true
					break
				}
			}
			if deadline.IsZero() {
				cancelErr = domEx.CancelOrder(ctx, domOrder.OrderID, coin)
				deadline = time.Now().Add(domesticRequeryBound)
			} else if !time.Now().Before(deadline) {
				break
			}
			time.Sleep(domesticRequeryInterval)
		}
	}
	// AC-4: 종료 미확인, 또는 done/filled 인데 체결 0 (자기모순) → 이미 체결됐을 수 있음 → 선물 청산 없음, 알림, lock 없음.
	if !terminal || (filledQty <= 0 && (lastStatus == "done" || lastStatus == "filled")) {
		unkErr := fmt.Errorf("국내 주문 %s 체결 결과 미확인 (status=%q, observed filled=%g, 조회 에러=%v, 취소 에러=%v): %w",
			domOrder.OrderID, lastStatus, observedQty, queryErr, cancelErr, exchange.ErrOrderOutcomeUnknown)
		return "", fmt.Errorf("[MANUAL] 국내 매도 결과 확인 불가 — 선물 청산 안 함, 거래소에서 orderId 체결 여부 확인 후 수동 처리 (%s): %w",
			cs.alertOrderUnknown(spotExName, coin, domOrder, unkErr), unkErr)
	}
	if filledQty <= 0 {
		return "", fmt.Errorf("[MANUAL] 국내 %s 매도 체결 0 (orderId=%s) — 선물 청산 안 함 (%w)", coin, domOrder.OrderID, errManualClose)
	}
	cs.logger.Info().Float64("filled", filledQty).Msg("국내 체결 확인 (종료 상태)")

	futuresCloseSize = filledQty / factor
	spotCloseSize = filledQty

	// 국내 체결 후 해외 선물 청산
	oppositeSide := "buy"
	if ovsPos.Side == "long" {
		oppositeSide = "sell"
	}

	cs.logger.Info().Str("side", oppositeSide).Float64("size", futuresCloseSize).
		Str("symbol", futuresCoin).Msg("해외 선물 청산 시작")

	futOrderType := exchange.OrderTypeMarket
	futLimitPrice := 0.0
	futTIF := ""
	if walkResult != nil {
		if p := close_walk.CalcCloseOverseasPriceCap(walkResult.WorstFrPrice, closeSide); p > 0 {
			futOrderType = exchange.OrderTypeLimit
			futLimitPrice = p
			futTIF = exchange.TimeInForceIOC
		}
	}
	futResult, err := ovsEx.PlaceFuturesOrder(ctx, &exchange.OrderRequest{
		Symbol:      futuresCoin,
		Side:        oppositeSide,
		OrderType:   futOrderType,
		Amount:      futuresCloseSize,
		Price:       futLimitPrice,
		ReduceOnly:  true,
		TimeInForce: futTIF,
	})
	// AC-4: 선물 결과 확인 불가 — 이미 체결됐을 수 있어 국내 rollback 금지. [MANUAL] 알림, lock 없음.
	if errors.Is(err, exchange.ErrOrderOutcomeUnknown) {
		errMsg := fmt.Sprintf("[MANUAL] 해외 선물 청산 결과 확인 불가 — 국내 rollback 안 함 (국내 %s 현물 %.4f 매도 체결), 거래소에서 orderId 체결 여부 확인 필요 (%s)",
			coin, spotCloseSize, cs.alertOrderUnknown(futuresExName, futuresCoin, futResult, err))
		return errMsg, fmt.Errorf("%s: %w", errMsg, err)
	}
	// AC-5: 선물 leg 는 Success && Filled>0 일 때만 체결. 확인 0 / 실패 → 국내 매도는 이미 체결됨 → 국내 매수 rollback 시도.
	if err != nil || futResult == nil || !futResult.Success || futResult.Filled <= 0 {
		// rollback 은 매수이므로 referencePrice 필요. 국내 매도 지정가(limitPrice)를 사용.
		var reason string
		switch {
		case err != nil:
			reason = err.Error()
		case futResult == nil:
			reason = "nil result"
		case !futResult.Success:
			reason = futResult.Message
		default:
			reason = fmt.Sprintf("체결 0 (orderId=%s)", futResult.OrderID)
		}
		cs.logger.Error().Str("reason", reason).Float64("spotFilled", spotCloseSize).
			Msg("[MANUAL] 해외 선물 청산 실패 → 국내 현물 rollback 시도")

		rb := cs.rollbackDomestic(ctx, spotExName, domEx, coin, "sell", spotCloseSize, limitPrice)
		var errMsg string
		if rb.Success {
			errMsg = fmt.Sprintf("[MANUAL] 해외 선물 청산 실패 (%s). 국내 %s 현물 %.4f rollback 매수 완료 — 포지션 확인 필요",
				reason, coin, spotCloseSize)
		} else {
			errMsg = fmt.Sprintf("[MANUAL] 해외 선물 청산 실패 (%s) + 국내 rollback 실패 (%v). 국내 %s %.4f 단방향 노출. 수동 청산 필요",
				reason, rb.FinalErr, coin, spotCloseSize)
		}
		return errMsg, fmt.Errorf("%s", errMsg)
	}

	// 문구/기록은 양 leg 실제 체결량.
	status, errMsg := "success", ""
	msg := fmt.Sprintf("청산 완료: %s 현물 %.4f 매도 + 선물 %.4f %s 청산", coin, spotCloseSize, futResult.Filled, oppositeSide)
	// OD-8: 선물 부분체결 — rollback/재시도 없이 [MANUAL] 알림 1회. tol 이내 차이 (step truncation) 는 알림 없음.
	if futResult.Filled < futuresCloseSize*(1-futuresPartialFillTol) {
		status = "partial"
		msg = fmt.Sprintf("[MANUAL] 선물 부분 체결: %s 현물 %.4f 매도 + 선물 %.4f/%.4f %s 청산 — %s %s orderId=%s 잔여 %.4f 수동 확인 필요",
			coin, spotCloseSize, futResult.Filled, futuresCloseSize, oppositeSide, futuresExName, futuresCoin, futResult.OrderID,
			futuresCloseSize-futResult.Filled)
		errMsg = msg
		cs.logger.Error().Msg(msg)
		if cs.notifier != nil {
			cs.notifier.SendAsync("🚨 " + msg)
		}
	} else {
		cs.logger.Info().Msg(msg)
	}
	cs.recordClose(&CloseRecord{
		Coin:            coin,
		SpotExchange:    spotExName,
		FuturesExchange: futuresExName,
		MarketType:      "spot-futures",
		Side:            ovsPos.Side,
		Size:            spotCloseSize,
		CloseType:       "full",
		Status:          status,
		ErrorMessage:    errMsg,
	})
	return msg, nil
}

// closeOverseasHedge 해외-해외 헷지 청산 (병렬)
func (cs *CloseService) closeOverseasHedge(
	ctx context.Context,
	spotExName, futuresExName, coin, futuresCoin string,
	factor, quantity float64,
	fullClose bool,
	ovsPos *exchange.Position,
	ovsEx exchange.OverseasExchange,
	spotOvsExOverride exchange.OverseasExchange,
	walkResult *close_walk.CloseWalkResult,
	closeSide string,
) (string, error) {
	spotOvsEx := spotOvsExOverride
	if spotOvsEx == nil {
		var ok bool
		spotOvsEx, ok = cs.exchangeMgr.GetOverseasExchange(spotExName)
		if !ok {
			return "", fmt.Errorf("해외 거래소 %s 연결 안됨", spotExName)
		}
	}
	spotBal, err := spotOvsEx.GetAllBalances(ctx)
	if err != nil {
		return "", fmt.Errorf("해외 현물 잔고 조회 실패: %w", err)
	}
	bal, exists := spotBal[coin]
	if !exists || bal == nil || bal.Total <= 0 {
		return "", fmt.Errorf("해외 %s 현물 보유량 없음", coin)
	}

	maxSpot := bal.Total
	maxFutures := ovsPos.Size
	maxCloseSpot := maxFutures * factor
	if maxSpot < maxCloseSpot {
		maxCloseSpot = maxSpot
	}

	var spotCloseSize float64
	if fullClose {
		spotCloseSize = maxCloseSpot
	} else {
		if quantity <= 0 {
			return "", fmt.Errorf("청산 수량이 0 이하입니다: %.4f", quantity)
		}
		if quantity > maxCloseSpot+1e-9 {
			return "", fmt.Errorf("청산 수량 %.4f 가 최대 %.4f 를 초과합니다", quantity, maxCloseSpot)
		}
		spotCloseSize = quantity
	}
	futuresCloseSize := spotCloseSize / factor

	cs.logger.Info().Float64("spotTotal", maxSpot).Float64("futuresSize", ovsPos.Size).
		Float64("spotCloseSize", spotCloseSize).Float64("futuresCloseSize", futuresCloseSize).
		Msg("청산 수량 계산 (해외 현물)")

	// 해외-해외: 병렬 주문 (현물 매도 + 선물 청산 동시 실행)
	oppositeSide := "buy"
	if ovsPos.Side == "long" {
		oppositeSide = "sell"
	}

	cs.logger.Info().Str("futuresSide", oppositeSide).Float64("spotSize", spotCloseSize).
		Float64("futuresSize", futuresCloseSize).Str("futuresCoin", futuresCoin).
		Msg("해외-해외 병렬 청산 시작")

	res := cs.executeParallelClose(ctx, parallelCloseParams{
		spotExName: spotExName,
		spotEx:     spotOvsEx,
		spotCoin:   coin,
		spotQty:    spotCloseSize,
		futExName:  futuresExName,
		futEx:      ovsEx,
		futSymbol:  futuresCoin,
		futQty:     futuresCloseSize,
		futSide:    oppositeSide,
		walkResult: walkResult,
		closeSide:  closeSide,
	})

	if !res.SpotOk || !res.FutOk {
		cs.logger.Error().Str("msg", res.Message).Msg("[MANUAL] 해외-해외 병렬 청산 실패")
		if res.UnknownErr != nil {
			// errors.Is(…, ErrOrderOutcomeUnknown) 가 CloseHedgedPair 호출자 (규칙엔진 OD-2) 까지 전달되도록 wrap.
			return res.Message, fmt.Errorf("%s: %w", res.Message, res.UnknownErr)
		}
		return res.Message, fmt.Errorf("%s", res.Message)
	}

	msg := fmt.Sprintf("청산 완료: %s 현물 %.4f 매도 + 선물 %.4f %s 청산 (병렬)", coin, spotCloseSize, futuresCloseSize, oppositeSide)
	cs.logger.Info().Msg(msg)
	cs.recordClose(&CloseRecord{
		Coin:            coin,
		SpotExchange:    spotExName,
		FuturesExchange: futuresExName,
		MarketType:      "spot-futures",
		Side:            ovsPos.Side,
		Size:            spotCloseSize,
		CloseType:       "full",
		Status:          "success",
	})
	return msg, nil
}

// CloseUnmatchedPosition 미매칭 포지션 개별 청산
// exchange: "upbit", "bybit" 등
// marketType: "spot"|"futures"
// symbol: "ICP"|"ICPUSDT"
// side: "holding"|"long"|"short"
func (cs *CloseService) CloseUnmatchedPosition(ctx context.Context, exchangeName, marketType, symbol, side string) (string, error) {
	pairID := unmatchedInFlightKey(exchangeName, marketType, symbol, side)
	release, err := cs.acquireInFlight(pairID, "unmatched_close")
	if err != nil {
		return "", err
	}
	defer release()

	cs.logger.Info().
		Str("exchange", exchangeName).Str("marketType", marketType).
		Str("symbol", symbol).Str("side", side).
		Msg("미매칭 포지션 청산 시작")

	closeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	if marketType == "spot" {
		return cs.closeUnmatchedSpot(closeCtx, exchangeName, symbol)
	}

	return cs.closeUnmatchedFutures(closeCtx, exchangeName, symbol, side)
}

// closeUnmatchedSpot 현물 미매칭 청산
func (cs *CloseService) closeUnmatchedSpot(ctx context.Context, exchangeName, symbol string) (string, error) {
	domEx, ok := cs.exchangeMgr.GetDomesticExchange(exchangeName)
	if !ok {
		return "", fmt.Errorf("거래소 %s 연결 안됨", exchangeName)
	}
	bal, err := domEx.GetBalance(ctx, symbol)
	if err != nil {
		return "", fmt.Errorf("잔고 조회 실패: %w", err)
	}
	if bal == nil || bal.Free <= 0 {
		return "", fmt.Errorf("%s 보유량 없음", symbol)
	}

	// 슬리피지 사전 체크
	if err := cs.checkSlippage(ctx, exchangeName, symbol, "sell", bal.Free, false); err != nil {
		return "", fmt.Errorf("슬리피지 체크 실패: %w", err)
	}

	ticker, err := domEx.GetTicker(ctx, symbol)
	if err != nil || ticker == nil {
		return "", fmt.Errorf("시세 조회 실패: %w", err)
	}
	limitPrice := ticker.Bid * 0.98
	if limitPrice <= 0 {
		limitPrice = ticker.Price * 0.98
	}
	limitPrice = price.AdjustTickSize(limitPrice, exchangeName, "sell")

	result, err := domEx.PlaceOrder(ctx, &exchange.OrderRequest{
		Symbol:    symbol,
		Side:      "sell",
		OrderType: exchange.OrderTypeLimit,
		Amount:    bal.Free,
		Price:     limitPrice,
	})
	if err != nil {
		return "", fmt.Errorf("매도 주문 실패: %w", err)
	}
	if result == nil || !result.Success {
		msg := "알 수 없는 오류"
		if result != nil {
			msg = result.Message
		}
		return "", fmt.Errorf("매도 주문 실패: %s", msg)
	}

	msg := fmt.Sprintf("%s %s %.4f 매도 주문 완료 (Bid*0.98)", exchangeName, symbol, bal.Free)
	cs.recordClose(&CloseRecord{
		Coin:         symbol,
		SpotExchange: exchangeName,
		MarketType:   "spot",
		Side:         "holding",
		Size:         bal.Free,
		CloseType:    "unmatched",
		Status:       "success",
	})
	return msg, nil
}

// refuseRegistryRemap 청산 주문은 코인명을 레지스트리로 다시 선물 계약으로 바꾼다 —
// 보유 계약과 다른 계약(예: 바이낸스 CATUSDT 주식 → 1000CAT)이 되면 주문 전에 거부한다.
func refuseRegistryRemap(exchangeName, symbol, coin string) error {
	if resolved := exchange.ResolveFuturesSymbol(exchangeName, coin); resolved != coin {
		return fmt.Errorf("[MANUAL] %s %s: 앱에서 청산하면 %s 계약으로 주문이 바뀌어 주문하지 않았습니다 — 거래소에서 직접 청산하세요", exchangeName, symbol, resolved)
	}
	return nil
}

// closeUnmatchedFutures 선물 미매칭 청산 (ReduceOnly 시장가)
func (cs *CloseService) closeUnmatchedFutures(ctx context.Context, exchangeName, symbol, side string) (string, error) {
	ovsEx, ok := cs.exchangeMgr.GetOverseasExchange(exchangeName)
	if !ok {
		return "", fmt.Errorf("거래소 %s 연결 안됨", exchangeName)
	}

	// symbol에서 코인명 추출 (ICPUSDT -> ICP)
	coin := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(symbol, "USDT"), "-USDT"), "_USDT")
	if err := refuseRegistryRemap(exchangeName, symbol, coin); err != nil {
		return "", err
	}

	// side 파라미터 기반으로 청산 방향 결정 (헷지모드 대응)
	oppositeSide := "buy"
	if side == "long" {
		oppositeSide = "sell"
	}

	// 포지션 수량 조회 -- 헷지모드에서 올바른 side의 포지션만 사용
	positions, err := ovsEx.GetAllPositions(ctx)
	if err != nil {
		return "", fmt.Errorf("포지션 조회 실패: %w", err)
	}
	var closeSize float64
	for _, pos := range positions {
		posSymbol := strings.TrimSuffix(strings.TrimSuffix(pos.Symbol, "USDT"), "-USDT")
		if !strings.EqualFold(posSymbol, coin) {
			continue
		}
		if pos.Side == side && pos.Size > 0 {
			closeSize = pos.Size
			break
		}
	}
	if closeSize <= 0 {
		return "", fmt.Errorf("%s %s 포지션 없음", symbol, side)
	}

	// 슬리피지 사전 체크
	if err := cs.checkSlippage(ctx, exchangeName, coin, oppositeSide, closeSize, true); err != nil {
		return "", fmt.Errorf("슬리피지 체크 실패: %w", err)
	}

	result, err := ovsEx.PlaceFuturesOrder(ctx, &exchange.OrderRequest{
		Symbol:     coin,
		Side:       oppositeSide,
		OrderType:  exchange.OrderTypeMarket,
		Amount:     closeSize,
		ReduceOnly: true,
	})
	if err != nil {
		// AC-4: 결과 확인 불가 — 이미 체결됐을 수 있어 재발주 금지. [MANUAL] 알림, 에러에 orderId 보존 + errors.Is 판정 가능.
		if errors.Is(err, exchange.ErrOrderOutcomeUnknown) {
			return "", fmt.Errorf("[MANUAL] 선물 청산 주문 결과 확인 불가 — 재발주 전 거래소에서 orderId 체결 여부 확인 필요 (%s): %w",
				cs.alertOrderUnknown(exchangeName, symbol, result, err), err)
		}
		return "", fmt.Errorf("선물 청산 실패: %w", err)
	}
	if result == nil || !result.Success {
		msg := "알 수 없는 오류"
		if result != nil {
			msg = result.Message
		}
		return "", fmt.Errorf("선물 청산 실패: %s", msg)
	}

	msg := fmt.Sprintf("%s %s %.4f %s 청산 완료", exchangeName, symbol, closeSize, oppositeSide)
	cs.recordClose(&CloseRecord{
		Coin:            coin,
		FuturesExchange: exchangeName,
		MarketType:      "futures",
		Side:            side,
		Size:            closeSize,
		CloseType:       "unmatched",
		Status:          "success",
	})
	return msg, nil
}

// GradualCloseHedgedPair 헷지 쌍 오더북 소화율 기반 분할 청산 (비동기)
// pairID 형식: "upbit_bybit_ICP" (현물-선물) 또는 "bybit_bybit_HOOK_ff" (선물-선물)
// closeQty: 현물 기준 청산 수량. fullClose=true 면 closeQty 는 무시되고 전량 청산.
// thresholdPct: 갭 임계값%. 이 값 이상일 때만 chunk 실행. 0 이면 즉시 시작 (게이트 없음).
//
//	선선 헷지 경로는 threshold 미지원 (Wave G2 범위 외) — 0 만 허용.
func (cs *CloseService) GradualCloseHedgedPair(ctx context.Context, pairID string, closeQty float64, fullClose bool, thresholdPct float64) (string, error) {
	if cs.partialFillBlocked.Load() {
		return "", fmt.Errorf("[BLOCKED] partialFillBlocked 활성 — 운영자 수동 reset 필요")
	}
	release, err := cs.acquireInFlight(pairID, "gradual_close")
	if err != nil {
		return "", err
	}
	releaseInGoroutine := false
	defer func() {
		if !releaseInGoroutine {
			release()
		}
	}()

	// 선물-선물 헷지 감지
	if strings.HasSuffix(pairID, "_ff") {
		msg, err := cs.gradualCloseFuturesPair(ctx, strings.TrimSuffix(pairID, "_ff"), closeQty, fullClose, release)
		if err == nil {
			releaseInGoroutine = true
		}
		return msg, err
	}

	parts := strings.SplitN(pairID, "_", 3)
	if len(parts) != 3 {
		return "", fmt.Errorf("잘못된 pairID 형식: %s", pairID)
	}
	spotExName := parts[0]
	futuresExName := parts[1]
	coin := parts[2]

	isDomesticSpot := cs.exchangeMgr.IsDomestic(spotExName)
	logKey := fmt.Sprintf("gradual_%s", pairID)

	// 선물 심볼 변환 (중앙 레지스트리)
	futuresCoin, factor := exchange.ResolveFuturesMapping(futuresExName, exchange.ResolveCommonCoin(spotExName, coin)) // 현물 coin 은 업비트 MEME2 그대로

	// 포지션 확인
	preCtx, preCancel := context.WithTimeout(ctx, 10*time.Second)
	defer preCancel()

	ovsEx, ok := cs.exchangeMgr.GetOverseasExchange(futuresExName)
	if !ok {
		return "", fmt.Errorf("해외 거래소 %s 연결 안됨", futuresExName)
	}

	ovsPos, err := ovsEx.GetPosition(preCtx, futuresCoin)
	if err != nil {
		return "", fmt.Errorf("해외 포지션 조회 실패: %w", err)
	}
	if ovsPos == nil || ovsPos.Size <= 0 {
		return "", fmt.Errorf("해외 %s 포지션 없음", futuresCoin)
	}

	futuresOppSide := "buy"
	if ovsPos.Side == "long" {
		futuresOppSide = "sell"
	}

	// 현물 수량 확인 + 청산 수량 계산
	var maxSpotQty float64
	if isDomesticSpot {
		domEx, ok := cs.exchangeMgr.GetDomesticExchange(spotExName)
		if !ok {
			return "", fmt.Errorf("국내 거래소 %s 연결 안됨", spotExName)
		}
		bal, err := domEx.GetBalance(preCtx, coin)
		if err != nil || bal == nil {
			return "", fmt.Errorf("국내 잔고 조회 실패: %v", err)
		}
		maxSpotQty = bal.Free
	} else {
		spotOvsEx, ok := cs.exchangeMgr.GetOverseasExchange(spotExName)
		if !ok {
			return "", fmt.Errorf("해외 거래소 %s 연결 안됨", spotExName)
		}
		bals, err := spotOvsEx.GetAllBalances(preCtx)
		if err != nil {
			return "", fmt.Errorf("해외 현물 잔고 조회 실패: %v", err)
		}
		if bal, ok := bals[coin]; ok && bal != nil {
			// UTA 계정은 담보로 잡혀 Free=0일 수 있으므로 Total 사용
			maxSpotQty = bal.Total
		}
	}

	maxCloseSpot := ovsPos.Size * factor
	if maxSpotQty < maxCloseSpot {
		maxCloseSpot = maxSpotQty
	}

	var targetSpotQty float64
	if fullClose {
		targetSpotQty = maxCloseSpot
	} else {
		if closeQty <= 0 {
			return "", fmt.Errorf("청산 수량이 0 이하입니다: %.4f", closeQty)
		}
		if closeQty > maxCloseSpot+1e-9 {
			return "", fmt.Errorf("청산 수량 %.4f 가 최대 %.4f 를 초과합니다", closeQty, maxCloseSpot)
		}
		targetSpotQty = closeQty
	}
	isFullClose := fullClose

	cs.logger.Info().Str("pairID", pairID).Float64("targetSpotQty", targetSpotQty).
		Float64("factor", factor).Bool("fullClose", isFullClose).Msg("헷지분할 시작")

	// 비동기 분할 청산
	go func() {
		defer release()
		cs.runGradualHedgeClose(ctx, gradualHedgeParams{
			spotExName:     spotExName,
			futuresExName:  futuresExName,
			coin:           coin,
			futuresCoin:    futuresCoin,
			factor:         factor,
			isDomesticSpot: isDomesticSpot,
			targetSpotQty:  targetSpotQty,
			futuresOppSide: futuresOppSide,
			absorptionRate: gradualAbsorptionRate,
			orderInterval:  gradualOrderInterval,
			maxSlippagePct: gradualMaxSlippagePct,
			maxSpreadPct:   gradualMaxSpreadPct,
			logKey:         logKey,
			ovsPos:         ovsPos,
			isFullClose:    isFullClose,
			thresholdPct:   thresholdPct,
		})
	}()
	releaseInGoroutine = true

	if thresholdPct > 0 {
		return fmt.Sprintf("헷지분할 시작: %s %s-%s 현물 %.0f (임계값 %.3f%% 이상 도달 시 30%% 소화)",
			coin, spotExName, futuresExName, targetSpotQty, thresholdPct), nil
	}
	return fmt.Sprintf("헷지분할 시작: %s %s-%s 현물 %.0f (오더북 30%% 소화)", coin, spotExName, futuresExName, targetSpotQty), nil
}

// gradualHedgeParams 분할 헷지 청산 파라미터
type gradualHedgeParams struct {
	spotExName     string
	futuresExName  string
	coin           string
	futuresCoin    string
	factor         float64
	isDomesticSpot bool
	targetSpotQty  float64
	futuresOppSide string
	absorptionRate float64
	orderInterval  time.Duration
	maxSlippagePct float64
	maxSpreadPct   float64
	logKey         string
	ovsPos         *exchange.Position
	isFullClose    bool    // 전량 청산 여부 (Binance minNotional 우회용)
	thresholdPct   float64 // 갭 임계값% (0 이면 gate 없음)
}

// runGradualHedgeClose 분할 헷지 청산 실행 (goroutine)
func (cs *CloseService) runGradualHedgeClose(ctx context.Context, p gradualHedgeParams) {
	var taskID string
	defer func() {
		if r := recover(); r != nil {
			msg := fmt.Sprintf("[CRITICAL][헷지분할] PANIC: %v", r)
			cs.logger.Error().Interface("panic", r).Str("key", p.logKey).Str("coin", p.coin).Msg(msg)
			cs.emitEvent("gradual:log", GradualLogEvent{Key: p.logKey, Message: msg})
			if taskID != "" && cs.taskManager != nil {
				cs.taskManager.UpdateState(taskID, TaskStateFailed, msg)
			}
			if cs.notifier != nil {
				cs.notifier.SendAsync(fmt.Sprintf("🚨 [%s] gradual_hedge PANIC — 수동 확인 필요: %v", p.coin, r))
			}
		}
	}()

	ovsEx, ovsOk := cs.exchangeMgr.GetOverseasExchange(p.futuresExName)
	if !ovsOk || ovsEx == nil {
		msg := fmt.Sprintf("[CRITICAL][헷지분할] 해외 거래소 %s disconnected — 청산 중단", p.futuresExName)
		cs.logger.Error().Str("exchange", p.futuresExName).Msg(msg)
		cs.emitEvent("gradual:log", GradualLogEvent{Key: p.logKey, Message: msg})
		if cs.notifier != nil {
			cs.notifier.SendAsync(fmt.Sprintf("🚨 [%s] gradual_hedge 시작 실패: %s 거래소 연결 안 됨", p.coin, p.futuresExName))
		}
		return
	}

	// TaskManager 등록 (주입 안됐으면 nil 로 동작)
	taskID = fmt.Sprintf("gradual-hedge-%s-%d", p.coin, time.Now().UnixMilli())
	// CalculateGap 는 현재 "close_spot_long" (현물 bid vs 선물 ask) 만 지원.
	// ovsPos.Side=="short" 인 페어가 이 케이스 (spot long + futures short 헷지 → 현물 매도로 청산).
	direction := "close_spot_long"
	if p.ovsPos != nil && p.ovsPos.Side == "long" {
		direction = "close_spot_short" // 미지원 — gate skip 하고 즉시 walk
	}
	var ctrl *taskControl
	if cs.taskManager != nil {
		ctrl = cs.taskManager.Register(taskID, &TaskInfo{
			ID:           taskID,
			Type:         "gradual_hedge",
			Coin:         p.coin,
			SpotExchange: p.spotExName,
			FutExchange:  p.futuresExName,
			Direction:    direction,
			TargetQty:    p.targetSpotQty,
			Threshold:    p.thresholdPct,
			State:        TaskStateRunning,
		})
	}

	writeLog := func(msg string) {
		cs.logger.Info().Str("key", p.logKey).Msg(msg)
		cs.emitEvent("gradual:log", GradualLogEvent{Key: p.logKey, Message: msg})
		if cs.taskManager != nil {
			cs.taskManager.AppendLog(taskID, msg)
		}
	}

	writeLog(fmt.Sprintf("[헷지분할] %s %s-%s 시작 -- 현물 %.4f (소화율 %.0f%%, 임계값 %.3f%%)",
		p.coin, p.spotExName, p.futuresExName, p.targetSpotQty, p.absorptionRate*100, p.thresholdPct))

	// threshold gate 대상 direction 이 CalculateGap 가 지원하는 close_spot_long 인지 사전 확인.
	// short→long close 외에는 gate skip 하고 즉시 실행 (기존 동작 유지).
	useGate := p.thresholdPct > 0 && cs.gapCalc != nil && direction == "close_spot_long"
	if p.thresholdPct > 0 && !useGate {
		writeLog(fmt.Sprintf("[헷지분할] 임계값 gate skip (direction=%s, gapCalc=%v) -- 즉시 walk 시작",
			direction, cs.gapCalc != nil))
	}

	remaining := p.targetSpotQty
	orderNum := 0
	var totalSpotFilled, totalFutFilled float64
	var refSpotPrice, refFutPrice float64 // 기준가 (첫 주문 시 오더북 best price)
	consecutiveFails := 0
	zeroQtyRetries := 0
	var lastGapLogTime time.Time // 1초 throttled 갭 모니터링 로그용

	// cancel 체크 헬퍼 (true 면 중단 처리 후 return 해야 함)
	isCancelled := func() bool {
		if ctrl == nil {
			return false
		}
		select {
		case <-ctrl.CancelCh():
			return true
		default:
			return false
		}
	}

	for remaining > 0 {
		if cs.partialFillBlocked.Load() {
			writeLog("[헷지분할] partialFillBlocked=true -- 후속 chunk 차단")
			break
		}
		// cancel 체크
		if isCancelled() {
			writeLog("[헷지분할] 사용자 취소됨")
			if cs.taskManager != nil {
				cs.taskManager.UpdateState(taskID, TaskStateCancelled, "사용자 취소")
			}
			return
		}

		// pause 체크 — pause 중이면 resume 또는 cancel 까지 block
		if ctrl != nil && ctrl.Paused() {
			writeLog("[헷지분할] 일시정지 — resume 대기")
			select {
			case <-ctrl.ResumeCh():
				writeLog("[헷지분할] 재개")
			case <-ctrl.CancelCh():
				writeLog("[헷지분할] 일시정지 중 취소됨")
				if cs.taskManager != nil {
					cs.taskManager.UpdateState(taskID, TaskStateCancelled, "사용자 취소")
				}
				return
			case <-ctx.Done():
				return
			}
		}

		// threshold gate — cumulative VWAP 기준 갭 충족 물량 계산.
		// EligibleQty=0 이면 갭 조건 미달 → 500ms 대기 후 재체크 (무한 루프, 사용자 취소까지).
		// EligibleQty>0 이면 해당 값을 chunk 상한으로 사용 (아래 오더북 walk 단계에서 cap).
		var eligibleCap float64 // 0 = gate 미사용 (close_spot_short 등) 또는 미적용
		if useGate {
			// 선물 키는 WS 구독(position_cache)과 같다: 이름만 바뀐 계약(factor 1)은 실제 base, 1000x 는 공통 코드 그대로
			futKey := exchange.ResolveCommonCoin(p.spotExName, p.coin)
			if p.factor == 1 {
				futKey = p.futuresCoin
			}
			gapCtx, gapCancel := context.WithTimeout(ctx, 5*time.Second)
			td, gErr := cs.gapCalc.CalculateGapEligibleVolume(
				gapCtx, p.spotExName, p.coin, p.futuresExName, futKey, p.thresholdPct, direction)
			gapCancel()
			if gErr != nil {
				writeLog(fmt.Sprintf("[헷지분할] 갭 충족 물량 계산 실패: %v -- 500ms 후 재시도", gErr))
				if cs.taskManager != nil {
					cs.taskManager.UpdateProgress(taskID, totalSpotFilled, 0, orderNum,
						fmt.Sprintf("갭 계산 실패: %v", gErr))
				}
				time.Sleep(500 * time.Millisecond)
				continue
			}
			// 1초 throttled 실시간 갭 로그
			if time.Since(lastGapLogTime) > time.Second {
				lastGapLogTime = time.Now()
				status := "미충족"
				if td.EligibleQty > 0 {
					status = "✅ 충족"
				}
				writeLog(fmt.Sprintf("%s(WS) 현물: $%g | %s(WS) 선물: $%g | 프리미엄 차이: %+.4f%% | 임계값(%+.3f%% 이상): %s",
					p.spotExName, td.L1SpotPrice,
					p.futuresExName, td.L1FutPrice,
					td.L1Premium,
					p.thresholdPct, status))
			}

			if td.EligibleQty <= 0 {
				// 임계값 미달 — td.L1Premium (orderbook.50 기반, 안전) 을 실제갭 컬럼에 표시.
				if cs.taskManager != nil {
					cs.taskManager.UpdateProgress(taskID, totalSpotFilled, td.L1Premium, orderNum,
						fmt.Sprintf("대기 중: 현재 %+.4f%% < 임계 %+.3f%%", td.L1Premium, p.thresholdPct))
				}
				time.Sleep(500 * time.Millisecond)
				continue
			}
			eligibleCap = td.EligibleQty
			if cs.taskManager != nil {
				cs.taskManager.UpdateProgress(taskID, totalSpotFilled, td.AvgGap, orderNum,
					fmt.Sprintf("갭 충족: eligible %.6f (평균 %.3f%%)", td.EligibleQty, td.AvgGap))
			}
		}

		orderCtx, orderCancel := context.WithTimeout(ctx, 15*time.Second)

		// 양쪽 오더북 병렬 조회
		type obResult struct {
			available float64
			bestPrice float64 // best bid (매도) or best ask (매수)
			depth     []exchange.OrderbookEntry
			book      *exchange.Orderbook
			fx        float64
			err       error
		}
		spotObCh := make(chan obResult, 1)
		futObCh := make(chan obResult, 1)

		// 현물 오더북 (매도 -> bid 물량)
		go func() {
			var ob *exchange.Orderbook
			var err error
			fx := 1.0
			if p.isDomesticSpot {
				domEx, ok := cs.exchangeMgr.GetDomesticExchange(p.spotExName)
				if !ok {
					spotObCh <- obResult{err: fmt.Errorf("거래소 연결 안됨")}
					return
				}
				ob, err = domEx.GetOrderbook(orderCtx, p.coin)
				fx = cs.closeWalkFX(orderCtx, domEx)
			} else {
				spotOvsEx, ok := cs.exchangeMgr.GetOverseasExchange(p.spotExName)
				if !ok {
					spotObCh <- obResult{err: fmt.Errorf("거래소 연결 안됨")}
					return
				}
				ob, err = spotOvsEx.GetSpotOrderbook(orderCtx, p.coin)
			}
			if err != nil || ob == nil || len(ob.Bids) == 0 {
				spotObCh <- obResult{err: err}
				return
			}
			var avail float64
			for _, b := range ob.Bids {
				avail += b.Quantity
			}
			spotObCh <- obResult{available: avail, bestPrice: ob.Bids[0].Price, depth: ob.Bids, book: ob, fx: fx}
		}()

		// 선물 오더북
		go func() {
			ob, err := ovsEx.GetFuturesOrderbook(orderCtx, p.futuresCoin)
			if err != nil || ob == nil {
				futObCh <- obResult{err: err}
				return
			}
			var avail float64
			var entries []exchange.OrderbookEntry
			if p.futuresOppSide == "buy" {
				entries = ob.Asks
			} else {
				entries = ob.Bids
			}
			if len(entries) == 0 {
				futObCh <- obResult{err: fmt.Errorf("호가 없음")}
				return
			}
			for _, e := range entries {
				avail += e.Quantity
			}
			futObCh <- obResult{available: avail * p.factor, bestPrice: entries[0].Price, depth: entries, book: ob}
		}()

		spotOb := <-spotObCh
		futOb := <-futObCh

		if spotOb.err != nil || futOb.err != nil {
			writeLog(fmt.Sprintf("[헷지분할] #%d 오더북 조회 실패 (현물:%v, 선물:%v) -- 1초 후 재시도", orderNum+1, spotOb.err, futOb.err))
			orderCancel()
			consecutiveFails++
			if consecutiveFails >= 5 {
				writeLog("[헷지분할] 오더북 조회 5회 연속 실패 -- 중단")
				break
			}
			time.Sleep(time.Second)
			continue
		}
		consecutiveFails = 0

		// 기준가 기록 (첫 주문 시)
		if orderNum == 0 {
			refSpotPrice = spotOb.bestPrice
			refFutPrice = futOb.bestPrice
		}

		// 슬리피지 체크: 현재 best price vs 기준가
		if refSpotPrice > 0 {
			slippage := math.Abs(spotOb.bestPrice-refSpotPrice) / refSpotPrice * 100
			if slippage > p.maxSlippagePct {
				writeLog(fmt.Sprintf("[헷지분할] 현물 슬리피지 %.2f%% > %.1f%% 초과 -- 중단 (기준 %.4f → 현재 %.4f)",
					slippage, p.maxSlippagePct, refSpotPrice, spotOb.bestPrice))
				orderCancel()
				break
			}
		}
		if refFutPrice > 0 {
			slippage := math.Abs(futOb.bestPrice-refFutPrice) / refFutPrice * 100
			if slippage > p.maxSlippagePct {
				writeLog(fmt.Sprintf("[헷지분할] 선물 슬리피지 %.2f%% > %.1f%% 초과 -- 중단 (기준 %.4f → 현재 %.4f)",
					slippage, p.maxSlippagePct, refFutPrice, futOb.bestPrice))
				orderCancel()
				break
			}
		}

		// TODO(spread-fix): single-side depth (asks-only 또는 bids-only) 로 잘못 계산하는 버그.
		// best vs deepest level 의 가격차는 spread 가 아니라 *book depth* 임. 진짜 bid-ask spread 는
		// 양쪽 best price 가 필요. Phase 4 에서 정확한 (askBest - bidBest) / midPrice 로 재구현.
		// 현재는 false-positive abort 방지 위해 가드 비활성화. QA-2 MK1.

		// chunk 계산 (현물 단위).
		// useGate 경로: 갭 충족 누적 물량(eligibleCap)의 absorptionRate 만큼만 체결 → slippage 한도 내 청산.
		// 비게이트 경로 (thresholdPct=0 또는 close_spot_short): 기존 호가창 전체 absorptionRate (양쪽 중 작은 쪽).
		var chunk float64
		if eligibleCap > 0 {
			chunk = eligibleCap * p.absorptionRate
		} else {
			chunk = spotOb.available * p.absorptionRate
			if fc := futOb.available * p.absorptionRate; fc < chunk {
				chunk = fc
			}
		}
		if chunk <= 0 {
			zeroQtyRetries++
			if zeroQtyRetries >= 10 {
				writeLog("[헷지분할] 호가 물량 0이 10회 연속 -- 중단")
				orderCancel()
				break
			}
			writeLog(fmt.Sprintf("[헷지분할] 호가 물량 0 -- 1초 후 재시도 (%d/10)", zeroQtyRetries))
			orderCancel()
			time.Sleep(time.Second)
			continue
		}
		zeroQtyRetries = 0
		if chunk > remaining {
			chunk = remaining
		}
		if walkQty, ok := cs.gradualWalkChunk(spotOb.book, futOb.book, remaining, spotOb.fx, p.futuresOppSide, writeLog, "헷지분할"); ok {
			chunk = walkQty
		}
		if chunk <= 0 {
			// QA-3 A5: walk chunk=0 spin 방지. 1회 retry 후 break (10회 spin → 1회).
			zeroQtyRetries++
			if zeroQtyRetries >= 2 {
				writeLog("[헷지분할] walk chunk 0이 2회 연속 -- 중단")
				orderCancel()
				break
			}
			orderCancel()
			time.Sleep(time.Second)
			continue
		}
		// MIN_NOTIONAL 보호
		if remaining <= chunk*1.5 {
			chunk = remaining
		}

		orderNum++
		futChunkQty := chunk / p.factor

		// minNotional 보호: 마지막 chunk 가 거래소 최소 주문 명목가 미만이면 hedge 가 깨진다.
		// chunk 는 현물 기준 수량, refFutPrice 는 현물 기준 가격 (GetFuturesOrderbook 에서 /factor 보정됨).
		// USD notional = chunk(현물수량) * refFutPrice(현물기준가) = 실제 futures notional 과 동일.
		if refFutPrice > 0 {
			if mp, ok := ovsEx.(exchange.MinNotionalProvider); ok {
				minNot, _ := mp.GetFuturesMinNotional(orderCtx, p.futuresCoin)
				if minNot > 0 {
					const safetyMul = 1.05
					chunkNotional := chunk * refFutPrice
					if chunkNotional < minNot*safetyMul {
						// 잔여 전체로도 minNotional 못 채우면 → 수동 청산 (hedge 깨짐 방지)
						remainingNotional := remaining * refFutPrice
						if remainingNotional < minNot*safetyMul {
							writeLog(fmt.Sprintf("[헷지분할] [MANUAL] 잔여 %.6f (≈$%.2f) < Binance minNotional $%.2f -- 자동 청산 불가, 수동 처리 필요. 중단",
								remaining, remainingNotional, minNot))
							// TODO: telegram alert (CloseService 는 현재 notifier 미보유)
							orderCancel()
							break
						}
						// 병합: 다음 iteration 분량 끌어와 chunk 를 minNotional 위로 끌어올림
						requiredChunk := (minNot * safetyMul) / refFutPrice
						// stepSize 정렬: 어댑터의 truncateQty(floor) 가 bump 를 다시 minNotional 이하로
						// 떨어뜨리지 못하게 ceil 한다. (coarse-step 심볼 대응, 예: BTCUSDT stepSize=0.001)
						if step, _ := mp.GetFuturesQtyStep(orderCtx, p.futuresCoin); step > 0 {
							requiredChunk = math.Ceil(requiredChunk/step) * step
						}
						newChunk := requiredChunk
						if newChunk > remaining {
							newChunk = remaining // remaining 캡 — step 정렬 후에도 잔여는 못 넘는다
						}
						// 최종 검증: step align + remaining cap 후에도 여전히 minNotional 미만이면 abort
						// (safetyMul 없이 raw minNotional 비교 — 거래소가 실제로 거부할 임계점)
						finalNotional := newChunk * refFutPrice
						if finalNotional < minNot {
							writeLog(fmt.Sprintf("[헷지분할] [MANUAL] step 정렬 후에도 chunk %.8f notional $%.2f < minNotional $%.2f -- 자동 처리 불가, 중단",
								newChunk, finalNotional, minNot))
							orderCancel()
							break
						}
						writeLog(fmt.Sprintf("[헷지분할] minNotional 보호: chunk %.6f → %.6f (notional $%.2f → ≥$%.2f)",
							chunk, newChunk, chunkNotional, minNot*safetyMul))
						chunk = newChunk
						futChunkQty = chunk / p.factor
					}
				}
			}
		}

		var spotFilled, futFilled float64
		var spotOk, futOk bool

		if p.isDomesticSpot {
			// 국내 현물: 순차 실행 (국내 체결 확인 -> 선물 주문)
			sf, fo, ff, brk, unknown := cs.gradualDomesticStep(orderCtx, p, chunk, futChunkQty, orderNum, ovsEx, writeLog)
			spotFilled = sf
			spotOk = sf > 0
			futFilled = ff
			futOk = fo
			if brk {
				totalSpotFilled += spotFilled
				orderCancel()
				// 선물 결과 확인 불가 (unknown) 는 step 이 알림 완료 — block 없음 (AC-4, D1).
				if spotOk && !futOk && !unknown {
					cs.blockGradualPartialFill("헷지분할", p.coin, orderNum, "선물", "현물", spotFilled, writeLog)
				}
				break
			}
		} else {
			// 해외-해외: 병렬 주문
			sf, fo, ff, so, brk, unknown := cs.gradualOverseasStep(orderCtx, p, chunk, futChunkQty, orderNum, ovsEx, writeLog)
			spotFilled = sf
			spotOk = so
			futFilled = ff
			futOk = fo
			if brk {
				if spotOk {
					totalSpotFilled += spotFilled
				}
				if futOk {
					totalFutFilled += futFilled
				}
				orderCancel()
				// AC-4: 결과 확인 불가 leg 는 이미 체결됐을 수 있다 → step 이 알림 완료, rollback/block 없이 중단 (D1, OD-1).
				if unknown {
					break
				}
				// QA-3 A3: 한쪽만 체결 시 rollback 시도 후 blockGradualPartialFill.
				if !spotOk && futOk {
					// 선물만 체결됨 → 선물 rollback (ReduceOnly 반대 side)
					rb := cs.rollbackOverseas(nil, p.futuresExName, ovsEx, p.futuresCoin, p.futuresOppSide, futFilled, true /*isFutures*/)
					if rb.Success {
						writeLog(fmt.Sprintf("[헷지분할] #%d 선물 rollback 완료 (%.6f)", orderNum, rb.FilledQty))
					} else {
						writeLog(fmt.Sprintf("[헷지분할] #%d 선물 rollback 실패: %v", orderNum, rb.FinalErr))
					}
					cs.blockGradualPartialFill("헷지분할", p.coin, orderNum, "현물", "선물", futFilled, writeLog)
				} else if spotOk && !futOk {
					// 현물만 체결됨 → 현물 rollback (재매수)
					if spotEx, ok := cs.exchangeMgr.GetOverseasExchange(p.spotExName); ok {
						rb := cs.rollbackOverseas(nil, p.spotExName, spotEx, p.coin, "sell", spotFilled, false /*isFutures*/)
						if rb.Success {
							writeLog(fmt.Sprintf("[헷지분할] #%d 현물 rollback 완료 (%.6f)", orderNum, rb.FilledQty))
						} else {
							writeLog(fmt.Sprintf("[헷지분할] #%d 현물 rollback 실패: %v", orderNum, rb.FinalErr))
						}
					}
					cs.blockGradualPartialFill("헷지분할", p.coin, orderNum, "선물", "현물", spotFilled, writeLog)
				}
				break
			}
		}
		orderCancel()

		if !spotOk && !futOk {
			writeLog(fmt.Sprintf("[헷지분할] #%d 양쪽 주문 실패 -- 중단", orderNum))
			break
		}
		if !spotOk {
			cs.blockGradualPartialFill("헷지분할", p.coin, orderNum, "현물", "선물", futFilled, writeLog)
			totalFutFilled += futFilled
			break
		}
		if !futOk {
			cs.blockGradualPartialFill("헷지분할", p.coin, orderNum, "선물", "현물", spotFilled, writeLog)
			totalSpotFilled += spotFilled
			break
		}

		totalSpotFilled += spotFilled
		totalFutFilled += futFilled
		remaining -= spotFilled
		if remaining < 0 {
			remaining = 0
		}
		progress := (p.targetSpotQty - remaining) / p.targetSpotQty * 100

		writeLog(fmt.Sprintf("[헷지분할] #%d 현물(%.0f) 선물(%.4f) 체결 -- 잔여 %.0f (%.1f%%)",
			orderNum, spotFilled, futFilled, remaining, progress))

		cs.emitEvent("gradual:progress", GradualProgressEvent{
			Key: p.logKey, Remaining: remaining, Total: p.targetSpotQty, Progress: progress,
		})
		if cs.taskManager != nil {
			cs.taskManager.UpdateProgress(taskID, totalSpotFilled, 0, orderNum,
				fmt.Sprintf("chunk %d 체결: %.4f (잔여 %.4f)", orderNum, spotFilled, remaining))
		}

		if remaining > 0 {
			time.Sleep(p.orderInterval)
		}
	}

	// 검증
	writeLog("===== 거래 검증 =====")
	writeLog(fmt.Sprintf("총 %d회 주문, 현물 체결: %.4f, 선물 체결: %.4f", orderNum, totalSpotFilled, totalFutFilled))

	time.Sleep(2 * time.Second)
	verifyCtx, verifyCancel := context.WithTimeout(ctx, 10*time.Second)
	defer verifyCancel()

	pos, err := ovsEx.GetPosition(verifyCtx, p.futuresCoin)
	if err != nil {
		writeLog(fmt.Sprintf("[검증] 선물 포지션 조회 실패: %v", err))
	} else if pos == nil || pos.Size <= 0 {
		writeLog("[검증] 선물 포지션 없음 -- 전량 청산 확인")
	} else {
		expectedFut := p.ovsPos.Size - totalFutFilled
		diff := pos.Size - expectedFut
		match := "일치"
		if diff > 0.01 || diff < -0.01 {
			match = fmt.Sprintf("불일치 (차이: %.4f)", diff)
		}
		writeLog(fmt.Sprintf("[검증] 선물 현재=%.4f, 예상=%.4f -> %s", pos.Size, expectedFut, match))
	}

	writeLog(fmt.Sprintf("===== 헷지분할 완료: %s %s-%s =====", p.coin, p.spotExName, p.futuresExName))

	// 히스토리 기록
	status := "success"
	if totalSpotFilled == 0 && totalFutFilled == 0 {
		status = "failed"
	} else if remaining > 0 {
		status = "partial"
	}
	// 청산 비율에 따른 PnL 계산
	var closedRatio float64
	if p.ovsPos != nil && p.ovsPos.Size > 0 {
		closedRatio = totalFutFilled / p.ovsPos.Size
	}
	closedPnL := p.ovsPos.UnrealizedPL * closedRatio
	cs.recordClose(&CloseRecord{
		Timestamp:       time.Now().UTC().Format(time.RFC3339),
		PairID:          p.logKey,
		Coin:            p.coin,
		SpotExchange:    p.spotExName,
		FuturesExchange: p.futuresExName,
		Size:            totalSpotFilled,
		PnL:             closedPnL,
		CloseType:       "gradual",
		Status:          status,
	})

	// TaskManager 종료 상태 전환 (이미 Cancelled 경로로 return 된 경우는 여기 안옴)
	if cs.taskManager != nil {
		final := TaskStateCompleted
		msg := fmt.Sprintf("완료: 현물 %.4f / 선물 %.4f", totalSpotFilled, totalFutFilled)
		if status == "failed" {
			final = TaskStateFailed
			msg = "실패: 체결 없음"
		} else if status == "partial" {
			msg = fmt.Sprintf("부분완료: 현물 %.4f / 선물 %.4f (잔여 %.4f)", totalSpotFilled, totalFutFilled, remaining)
		}
		cs.taskManager.UpdateState(taskID, final, msg)
	}
}

// gradualDomesticStep 국내-해외 분할 청산 단일 스텝 (순차)
// returns: (spotFilled, futOk, futFilled, shouldBreak, futUnknown)
// futUnknown=true: 선물 결과 확인 불가 (exchange.ErrOrderOutcomeUnknown) — 알림 완료, rollback 안 함, 호출자도 block 금지.
func (cs *CloseService) gradualDomesticStep(
	ctx context.Context,
	p gradualHedgeParams,
	chunk, futChunkQty float64,
	orderNum int,
	ovsEx exchange.OverseasExchange,
	writeLog func(string),
) (float64, bool, float64, bool, bool) {
	domEx, ok := cs.exchangeMgr.GetDomesticExchange(p.spotExName)
	if !ok {
		writeLog(fmt.Sprintf("[헷지분할] #%d 국내 거래소 연결 끊김 -- 중단", orderNum))
		return 0, false, 0, true, false
	}
	ticker, err := domEx.GetTicker(ctx, p.coin)
	if err != nil || ticker == nil {
		writeLog(fmt.Sprintf("[헷지분할] #%d 국내 시세 조회 실패 -- 중단", orderNum))
		return 0, false, 0, true, false
	}
	limitPrice := ticker.Bid * 0.98
	if limitPrice <= 0 {
		limitPrice = ticker.Price * 0.98
	}
	limitPrice = price.AdjustTickSize(limitPrice, p.spotExName, "sell")

	domResult, domErr := domEx.PlaceOrder(ctx, &exchange.OrderRequest{
		Symbol:    p.coin,
		Side:      "sell",
		OrderType: exchange.OrderTypeLimit,
		Amount:    chunk,
		Price:     limitPrice,
	})
	if domErr != nil || domResult == nil || !domResult.Success {
		errMsg := fmt.Sprintf("%v", domErr)
		if domResult != nil && domResult.Message != "" {
			errMsg = domResult.Message
		}
		writeLog(fmt.Sprintf("[헷지분할] #%d 국내 주문 실패: %s -- 스킵", orderNum, errMsg))
		return 0, false, 0, false, false // not break, just skip
	}

	// 국내 체결 대기 (WS 우선, REST 폴백)
	// QA-3 A2: phantom-fill 방지. 실제 체결 이벤트 또는 GetOrderStatus 결과로만 채운다.
	var spotFilled float64
	if sub, ok := domEx.(exchange.FillSubscriber); ok {
		fillCh := sub.SubscribeFill(domResult.OrderID)
		timer := time.NewTimer(8 * time.Second)
		select {
		case event := <-fillCh:
			if event.ExecutedVolume > 0 {
				spotFilled = event.ExecutedVolume
			}
		case <-timer.C:
			// REST 폴백
			rs, err := domEx.GetOrderStatus(ctx, domResult.OrderID, p.coin)
			if err == nil && rs != nil && rs.Filled > 0 {
				spotFilled = rs.Filled
			}
		}
		timer.Stop()
		sub.UnsubscribeFill(domResult.OrderID)
	} else {
		time.Sleep(2 * time.Second)
		rs, err := domEx.GetOrderStatus(ctx, domResult.OrderID, p.coin)
		if err == nil && rs != nil && rs.Filled > 0 {
			spotFilled = rs.Filled
		}
	}

	if spotFilled <= 0 {
		writeLog(fmt.Sprintf("[헷지분할] #%d 국내 미체결 -- 취소 후 스킵", orderNum))
		_ = domEx.CancelOrder(ctx, domResult.OrderID, p.coin)
		return 0, false, 0, false, false
	}

	// 국내 체결 수량 기준으로 선물 청산
	actualFutQty := spotFilled / p.factor

	futReq := &exchange.OrderRequest{
		Symbol:     p.futuresCoin,
		Side:       p.futuresOppSide,
		OrderType:  exchange.OrderTypeMarket,
		Amount:     actualFutQty,
		ReduceOnly: true,
	}

	futResult, futErr := ovsEx.PlaceFuturesOrder(ctx, futReq)
	if errors.Is(futErr, exchange.ErrOrderOutcomeUnknown) {
		// AC-4: 선물이 이미 체결됐을 수 있어 국내 rollback 매수 금지 (단방향 노출 방지). 알림 후 중단.
		writeLog(fmt.Sprintf("[헷지분할] #%d [MANUAL] 선물 주문 결과 확인 불가, 국내 %.4f 체결 — rollback 안 함, 중단: %s",
			orderNum, spotFilled, cs.alertOrderUnknown(p.futuresExName, p.futuresCoin, futResult, futErr)))
		return spotFilled, false, 0, true, true
	}
	// QA-3 A2: Filled > 0 도 OK 조건. phantom-fill 차단.
	futOk := futErr == nil && futResult != nil && futResult.Success && futResult.Filled > 0
	var futFilled float64
	if futResult != nil {
		futFilled = futResult.Filled
	}
	if !futOk {
		// 국내는 이미 체결됨 (spotFilled > 0). 단방향 노출 → 국내 매수 rollback 시도.
		writeLog(fmt.Sprintf("[헷지분할] #%d [MANUAL] 선물 실패, 국내 %.4f 체결 → 국내 rollback 매수 시도", orderNum, spotFilled))
		rb := cs.rollbackDomestic(nil, p.spotExName, domEx, p.coin, "sell", spotFilled, limitPrice)
		if rb.Success {
			writeLog(fmt.Sprintf("[헷지분할] #%d 국내 rollback 매수 완료 (%.6f) — 단방향 노출 0", orderNum, rb.FilledQty))
		} else {
			writeLog(fmt.Sprintf("[헷지분할] #%d 국내 rollback 실패 (%v) — 단방향 노출 잔존", orderNum, rb.FinalErr))
		}
		return spotFilled, false, 0, true, false
	}

	return spotFilled, true, futFilled, false, false
}

// gradualOverseasStep 해외-해외 분할 청산 단일 스텝 (병렬 실행: spot + futures 동시)
// returns: (spotFilled, futOk, futFilled, spotOk, shouldBreak, anyUnknown)
// anyUnknown=true: 어느 leg 결과 확인 불가 (exchange.ErrOrderOutcomeUnknown) — 알림 완료, 호출자는 rollback/block 금지.
func (cs *CloseService) gradualOverseasStep(
	ctx context.Context,
	p gradualHedgeParams,
	chunk, futChunkQty float64,
	orderNum int,
	ovsEx exchange.OverseasExchange,
	writeLog func(string),
) (float64, bool, float64, bool, bool, bool) {
	type orderRes struct {
		result *exchange.OrderResult
		err    error
	}
	spotResCh := make(chan orderRes, 1)
	futResCh := make(chan orderRes, 1)

	go func() {
		defer func() {
			if r := recover(); r != nil {
				spotResCh <- orderRes{err: fmt.Errorf("panic in spot leg: %v", r)}
			}
		}()
		spotOvsEx, ok := cs.exchangeMgr.GetOverseasExchange(p.spotExName)
		if !ok || spotOvsEx == nil {
			spotResCh <- orderRes{err: fmt.Errorf("spot exchange %s disconnected", p.spotExName)}
			return
		}
		r, e := spotOvsEx.PlaceSpotOrder(ctx, &exchange.OrderRequest{
			Symbol:    p.coin,
			Side:      "sell",
			OrderType: exchange.OrderTypeMarket,
			Amount:    chunk,
		})
		spotResCh <- orderRes{r, e}
	}()

	go func() {
		defer func() {
			if r := recover(); r != nil {
				futResCh <- orderRes{err: fmt.Errorf("panic in futures leg: %v", r)}
			}
		}()
		r, e := ovsEx.PlaceFuturesOrder(ctx, &exchange.OrderRequest{
			Symbol:     p.futuresCoin,
			Side:       p.futuresOppSide,
			OrderType:  exchange.OrderTypeMarket,
			Amount:     futChunkQty,
			ReduceOnly: true,
		})
		futResCh <- orderRes{r, e}
	}()

	spotR := <-spotResCh
	futR := <-futResCh

	// QA-3 A2: Filled > 0 도 OK 조건에 포함. phantom-fill (Success=true, Filled=0) 차단.
	spotOk := spotR.err == nil && spotR.result != nil && spotR.result.Success && spotR.result.Filled > 0
	futOk := futR.err == nil && futR.result != nil && futR.result.Success && futR.result.Filled > 0

	var spotFilled, futFilled float64
	if spotR.result != nil {
		spotFilled = spotR.result.Filled
	}
	if futR.result != nil {
		futFilled = futR.result.Filled
	}

	// AC-4: 결과 확인 불가 leg 는 leg 당 [MANUAL] 알림 (unknown leg 는 ok=false 라 합산되지 않음, OD-5).
	spotUnknown := errors.Is(spotR.err, exchange.ErrOrderOutcomeUnknown)
	futUnknown := errors.Is(futR.err, exchange.ErrOrderOutcomeUnknown)
	if spotUnknown {
		writeLog(fmt.Sprintf("[헷지분할] #%d [MANUAL] 현물 주문 결과 확인 불가 — rollback 안 함, 중단: %s",
			orderNum, cs.alertOrderUnknown(p.spotExName, p.coin, spotR.result, spotR.err)))
	}
	if futUnknown {
		writeLog(fmt.Sprintf("[헷지분할] #%d [MANUAL] 선물 주문 결과 확인 불가 — rollback 안 함, 중단: %s",
			orderNum, cs.alertOrderUnknown(p.futuresExName, p.futuresCoin, futR.result, futR.err)))
	}

	// 한쪽이라도 실패하면 break 필요
	if !spotOk || !futOk {
		return spotFilled, futOk, futFilled, spotOk, true, spotUnknown || futUnknown
	}

	return spotFilled, futOk, futFilled, spotOk, false, false
}

// GradualCloseUnmatched 미매칭 포지션 오더북 소화율 기반 분할 청산 (비동기)
// closeQty: 청산할 수량. fullClose=true 면 closeQty 는 무시되고 전량 청산.
func (cs *CloseService) GradualCloseUnmatched(ctx context.Context, exchangeName, marketType, symbol, side string, closeQty float64, fullClose bool) (string, error) {
	if cs.partialFillBlocked.Load() {
		return "", fmt.Errorf("[BLOCKED] partialFillBlocked 활성 — 운영자 수동 reset 필요")
	}
	pairID := unmatchedInFlightKey(exchangeName, marketType, symbol, side)
	release, err := cs.acquireInFlight(pairID, "unmatched_close")
	if err != nil {
		return "", err
	}
	releaseInGoroutine := false
	defer func() {
		if !releaseInGoroutine {
			release()
		}
	}()

	coin := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(symbol, "USDT"), "-USDT"), "_USDT")
	logKey := fmt.Sprintf("gradual_%s_%s_%s", exchangeName, marketType, coin)

	// 현재 수량 조회
	preCtx, preCancel := context.WithTimeout(ctx, 10*time.Second)
	defer preCancel()

	var positionQty float64
	var positionPnL float64
	var oppositeSide string

	isDomesticSpot := cs.exchangeMgr.IsDomestic(exchangeName)

	if marketType == "spot" {
		oppositeSide = "sell"
		if isDomesticSpot {
			// 국내 현물: 실제 잔고로 positionQty 확인
			domEx, ok := cs.exchangeMgr.GetDomesticExchange(exchangeName)
			if !ok {
				return "", fmt.Errorf("거래소 %s 연결 안됨", exchangeName)
			}
			bal, err := domEx.GetBalance(preCtx, coin)
			if err != nil || bal == nil {
				return "", fmt.Errorf("국내 잔고 조회 실패: %w", err)
			}
			positionQty = bal.Free
		} else {
			// 해외 현물: GetAllBalances 로 실제 잔고 조회
			ovsEx, ok := cs.exchangeMgr.GetOverseasExchange(exchangeName)
			if !ok {
				return "", fmt.Errorf("거래소 %s 연결 안됨", exchangeName)
			}
			bals, err := ovsEx.GetAllBalances(preCtx)
			if err != nil {
				return "", fmt.Errorf("해외 현물 잔고 조회 실패: %w", err)
			}
			if bal, ok := bals[coin]; ok && bal != nil {
				positionQty = bal.Total
			} else {
				return "", fmt.Errorf("해외 현물 잔고 없음: %s/%s", exchangeName, coin)
			}
		}
		if positionQty <= 0 {
			return "", fmt.Errorf("%s/%s 보유량 없음", exchangeName, coin)
		}
	} else {
		// 선물: 실제 포지션 조회 (헷지모드 대응)
		ovsEx, ok := cs.exchangeMgr.GetOverseasExchange(exchangeName)
		if !ok {
			return "", fmt.Errorf("거래소 %s 연결 안됨", exchangeName)
		}
		if err := refuseRegistryRemap(exchangeName, symbol, coin); err != nil {
			return "", err // defer 가 in-flight 를 해제 (goroutine 시작 전)
		}
		if side == "long" {
			oppositeSide = "sell"
		} else {
			oppositeSide = "buy"
		}
		positions, err := ovsEx.GetAllPositions(preCtx)
		if err != nil {
			return "", fmt.Errorf("포지션 조회 실패: %w", err)
		}
		for _, pos := range positions {
			posSymbol := strings.TrimSuffix(strings.TrimSuffix(pos.Symbol, "USDT"), "-USDT")
			if strings.EqualFold(posSymbol, coin) && pos.Side == side && pos.Size > 0 {
				positionQty = pos.Size
				positionPnL = pos.UnrealizedPL
				break
			}
		}
		if positionQty <= 0 {
			return "", fmt.Errorf("%s %s 포지션 없음", coin, side)
		}
	}

	var targetQty float64
	if fullClose {
		targetQty = positionQty
	} else {
		if closeQty <= 0 {
			return "", fmt.Errorf("청산 수량이 0 이하입니다: %.4f", closeQty)
		}
		if closeQty > positionQty+1e-9 {
			return "", fmt.Errorf("청산 수량 %.4f 가 최대 %.4f 를 초과합니다", closeQty, positionQty)
		}
		targetQty = closeQty
	}

	// 슬리피지 사전 체크 (전체 targetQty 기준)
	isFutures := marketType != "spot"
	if err := cs.checkSlippage(preCtx, exchangeName, coin, oppositeSide, targetQty, isFutures); err != nil {
		return "", fmt.Errorf("슬리피지 체크 실패: %w", err)
	}

	cs.logger.Info().Str("exchange", exchangeName).Str("coin", coin).
		Float64("targetQty", targetQty).Bool("fullClose", fullClose).Msg("분할청산 시작")

	isFullClose := fullClose

	// 비동기 분할 청산
	go func() {
		defer release()
		cs.runGradualUnmatchedClose(ctx, gradualUnmatchedParams{
			exchangeName:   exchangeName,
			marketType:     marketType,
			coin:           coin,
			oppositeSide:   oppositeSide,
			targetQty:      targetQty,
			positionQty:    positionQty,
			positionPnL:    positionPnL,
			absorptionRate: gradualAbsorptionRate,
			orderInterval:  gradualOrderInterval,
			maxSlippagePct: gradualMaxSlippagePct,
			maxSpreadPct:   gradualMaxSpreadPct,
			logKey:         logKey,
			isFullClose:    isFullClose,
		})
	}()
	releaseInGoroutine = true

	return fmt.Sprintf("분할청산 시작: %s %s 목표 %.0f (오더북 30%% 소화)", exchangeName, coin, targetQty), nil
}

// gradualUnmatchedParams 분할 미매칭 청산 파라미터
type gradualUnmatchedParams struct {
	exchangeName   string
	marketType     string
	coin           string
	oppositeSide   string
	targetQty      float64
	positionQty    float64
	positionPnL    float64
	absorptionRate float64
	orderInterval  time.Duration
	maxSlippagePct float64
	maxSpreadPct   float64
	logKey         string
	isFullClose    bool // 전량 청산 여부 (Binance minNotional 우회용 closePosition 사용 판단)
}

// runGradualUnmatchedClose 분할 미매칭 청산 실행 (goroutine)
func (cs *CloseService) runGradualUnmatchedClose(ctx context.Context, p gradualUnmatchedParams) {
	var taskID string
	defer func() {
		if r := recover(); r != nil {
			msg := fmt.Sprintf("[CRITICAL][분할청산] PANIC: %v", r)
			cs.logger.Error().Interface("panic", r).Str("key", p.logKey).Str("coin", p.coin).Msg(msg)
			cs.emitEvent("gradual:log", GradualLogEvent{Key: p.logKey, Message: msg})
			if taskID != "" && cs.taskManager != nil {
				cs.taskManager.UpdateState(taskID, TaskStateFailed, msg)
			}
			if cs.notifier != nil {
				cs.notifier.SendAsync(fmt.Sprintf("🚨 [%s] gradual_unmatched PANIC — 수동 확인 필요: %v", p.coin, r))
			}
		}
	}()

	ovsEx, ovsOk := cs.exchangeMgr.GetOverseasExchange(p.exchangeName)
	if !ovsOk || ovsEx == nil {
		msg := fmt.Sprintf("[CRITICAL][분할청산] 해외 거래소 %s disconnected — 청산 중단", p.exchangeName)
		cs.logger.Error().Str("exchange", p.exchangeName).Msg(msg)
		cs.emitEvent("gradual:log", GradualLogEvent{Key: p.logKey, Message: msg})
		if cs.notifier != nil {
			cs.notifier.SendAsync(fmt.Sprintf("🚨 [%s] gradual_unmatched 시작 실패: %s 거래소 연결 안 됨", p.coin, p.exchangeName))
		}
		return
	}

	// TaskManager 등록 (threshold 미적용, 진행 상태 표시 용)
	taskID = fmt.Sprintf("gradual-unmatched-%s-%s-%d", p.exchangeName, p.coin, time.Now().UnixMilli())
	if cs.taskManager != nil {
		cs.taskManager.Register(taskID, &TaskInfo{
			ID:          taskID,
			Type:        "gradual_unmatched",
			Coin:        p.coin,
			FutExchange: p.exchangeName,
			Direction:   p.oppositeSide,
			TargetQty:   p.targetQty,
			State:       TaskStateRunning,
		})
	}

	writeLog := func(msg string) {
		cs.logger.Info().Str("key", p.logKey).Msg(msg)
		cs.emitEvent("gradual:log", GradualLogEvent{Key: p.logKey, Message: msg})
		if cs.taskManager != nil {
			cs.taskManager.AppendLog(taskID, msg)
		}
	}

	writeLog(fmt.Sprintf("[분할청산] %s %s %s 시작 -- 목표 %.4f, 포지션 %.4f (소화율 %.0f%%)",
		p.exchangeName, p.coin, p.oppositeSide, p.targetQty, p.positionQty, p.absorptionRate*100))

	remaining := p.targetQty
	orderNum := 0
	consecutiveFails := 0
	var totalFilled float64
	var refPrice float64 // 기준가 (첫 주문 시 오더북 best price)

	for remaining > 0 {
		if cs.partialFillBlocked.Load() {
			writeLog("[분할청산] partialFillBlocked=true -- 후속 chunk 차단")
			break
		}
		orderCtx, orderCancel := context.WithTimeout(ctx, 10*time.Second)

		// 오더북 조회 (REST)
		var availableQty float64
		var bestPrice float64
		var walkBook *exchange.Orderbook
		if p.marketType == "spot" {
			ob, err := ovsEx.GetSpotOrderbook(orderCtx, p.coin)
			if err != nil || ob == nil {
				writeLog(fmt.Sprintf("[분할청산] #%d 오더북 조회 실패 -- 1초 후 재시도", orderNum+1))
				orderCancel()
				consecutiveFails++
				if consecutiveFails >= 5 {
					writeLog("[분할청산] 오더북 조회 5회 연속 실패 -- 중단")
					break
				}
				time.Sleep(time.Second)
				continue
			}
			for _, entry := range ob.Bids {
				availableQty += entry.Quantity
			}
			if len(ob.Bids) > 0 {
				bestPrice = ob.Bids[0].Price
			}
			walkBook = cloneOrderbookForSingleLegWalk(ob, "sell")
		} else {
			ob, err := ovsEx.GetFuturesOrderbook(orderCtx, p.coin)
			if err != nil || ob == nil {
				writeLog(fmt.Sprintf("[분할청산] #%d 오더북 조회 실패 -- 1초 후 재시도", orderNum+1))
				orderCancel()
				consecutiveFails++
				if consecutiveFails >= 5 {
					writeLog("[분할청산] 오더북 조회 5회 연속 실패 -- 중단")
					break
				}
				time.Sleep(time.Second)
				continue
			}
			if p.oppositeSide == "buy" {
				for _, entry := range ob.Asks {
					availableQty += entry.Quantity
				}
				if len(ob.Asks) > 0 {
					bestPrice = ob.Asks[0].Price
				}
			} else {
				for _, entry := range ob.Bids {
					availableQty += entry.Quantity
				}
				if len(ob.Bids) > 0 {
					bestPrice = ob.Bids[0].Price
				}
			}
			walkBook = cloneOrderbookForSingleLegWalk(ob, p.oppositeSide)
		}

		consecutiveFails = 0

		// 기준가 기록 (첫 주문 시)
		if orderNum == 0 {
			refPrice = bestPrice
		}

		// 슬리피지 체크: 현재 best price vs 기준가
		if refPrice > 0 && bestPrice > 0 {
			slippage := math.Abs(bestPrice-refPrice) / refPrice * 100
			if slippage > p.maxSlippagePct {
				writeLog(fmt.Sprintf("[분할청산] 슬리피지 %.2f%% > %.1f%% 초과 -- 중단 (기준 %.4f → 현재 %.4f)",
					slippage, p.maxSlippagePct, refPrice, bestPrice))
				orderCancel()
				break
			}
		}

		chunk := availableQty * p.absorptionRate
		if chunk <= 0 {
			writeLog("[분할청산] 호가 물량 0 -- 1초 후 재시도")
			orderCancel()
			time.Sleep(time.Second)
			continue
		}
		if chunk > remaining {
			chunk = remaining
		}
		if walkQty, ok := cs.gradualWalkChunk(walkBook, walkBook, remaining, 1.0, p.oppositeSide, writeLog, "분할청산"); ok {
			chunk = walkQty
		}
		if chunk <= 0 {
			// QA-3 A5: walk chunk=0 spin 방지. 즉시 중단 (10초 spin 차단).
			writeLog("[분할청산] walk chunk 0 -- 중단")
			orderCancel()
			break
		}

		// MIN_NOTIONAL 보호: 잔여 수량이 소액이면 전량 청산
		if remaining <= chunk*1.5 {
			chunk = remaining
		}

		orderNum++

		// 주문 실행
		var filled float64
		if p.marketType == "spot" {
			result, oErr := ovsEx.PlaceSpotOrder(orderCtx, &exchange.OrderRequest{
				Symbol:    p.coin,
				Side:      "sell",
				OrderType: exchange.OrderTypeMarket,
				Amount:    chunk,
			})
			if oErr != nil {
				if errors.Is(oErr, exchange.ErrOrderOutcomeUnknown) {
					// AC-4: 결과 확인 불가 — 추가 chunk 없이 중단 + [MANUAL] 알림.
					writeLog(fmt.Sprintf("[분할청산] #%d [MANUAL] 주문 결과 확인 불가 — 중단: %s",
						orderNum, cs.alertOrderUnknown(p.exchangeName, p.coin, result, oErr)))
				} else {
					writeLog(fmt.Sprintf("[분할청산] #%d 주문 실패: %v", orderNum, oErr))
				}
				orderCancel()
				break
			}
			// QA-3 A2: phantom-fill (Success=true, Filled=0) 차단. 0 이면 즉시 break.
			if result != nil && result.Success && result.Filled > 0 {
				filled = result.Filled
			} else {
				msg := ""
				if result != nil {
					msg = result.Message
					if result.Success && result.Filled <= 0 {
						msg = "Success=true but Filled=0 (IOC 미체결?)"
					}
				}
				writeLog(fmt.Sprintf("[분할청산] #%d 주문 거부: %s (잔여 %.4f)", orderNum, msg, remaining))
				orderCancel()
				break
			}
		} else {
			// minNotional 보호: 마지막 chunk 가 거래소 최소 주문 명목가 미만이면 거부된다.
			// (미매칭 단일 거래소 청산이라 헷지 불균형은 없지만, 주문 거부로 잔여가 남는 문제 해결)
			// chunk * bestPrice = USD notional (factor-scaled 심볼도 수학적으로 동일)
			if bestPrice > 0 {
				if mp, ok := ovsEx.(exchange.MinNotionalProvider); ok {
					minNot, _ := mp.GetFuturesMinNotional(orderCtx, p.coin)
					if minNot > 0 {
						const safetyMul = 1.05
						notional := chunk * bestPrice
						if notional < minNot*safetyMul {
							remainingNotional := remaining * bestPrice
							if remainingNotional < minNot*safetyMul {
								writeLog(fmt.Sprintf("[분할청산] [MANUAL] 잔여 %.6f (≈$%.2f) < Binance minNotional $%.2f -- 자동 청산 불가, 수동 처리 필요. 중단",
									remaining, remainingNotional, minNot))
								// TODO: telegram alert (CloseService 는 현재 notifier 미보유)
								orderCancel()
								break
							}
							requiredQty := (minNot * safetyMul) / bestPrice
							// stepSize 정렬: 어댑터의 truncateQty(floor) 가 bump 를 다시 minNotional 이하로
							// 떨어뜨리지 못하게 ceil 한다. (coarse-step 심볼 대응)
							if step, _ := mp.GetFuturesQtyStep(orderCtx, p.coin); step > 0 {
								requiredQty = math.Ceil(requiredQty/step) * step
							}
							newChunk := requiredQty
							if newChunk > remaining {
								newChunk = remaining // remaining 캡 — step 정렬 후에도 잔여는 못 넘는다
							}
							// 최종 검증: step align + remaining cap 후에도 여전히 minNotional 미만이면 abort
							// (safetyMul 없이 raw minNotional 비교 — 거래소가 실제로 거부할 임계점)
							finalNotional := newChunk * bestPrice
							if finalNotional < minNot {
								writeLog(fmt.Sprintf("[분할청산] [MANUAL] step 정렬 후에도 chunk %.8f notional $%.2f < minNotional $%.2f -- 자동 처리 불가, 중단",
									newChunk, finalNotional, minNot))
								orderCancel()
								break
							}
							writeLog(fmt.Sprintf("[분할청산] minNotional 보호: chunk %.6f → %.6f (notional $%.2f → ≥$%.2f)",
								chunk, newChunk, notional, minNot*safetyMul))
							chunk = newChunk
						}
					}
				}
			}

			req := &exchange.OrderRequest{
				Symbol:     p.coin,
				Side:       p.oppositeSide,
				OrderType:  exchange.OrderTypeMarket,
				Amount:     chunk,
				ReduceOnly: true,
			}

			result, oErr := ovsEx.PlaceFuturesOrder(orderCtx, req)
			if oErr != nil {
				if errors.Is(oErr, exchange.ErrOrderOutcomeUnknown) {
					// AC-4: 결과 확인 불가 — 추가 chunk 없이 중단 + [MANUAL] 알림.
					writeLog(fmt.Sprintf("[분할청산] #%d [MANUAL] 주문 결과 확인 불가 — 중단: %s",
						orderNum, cs.alertOrderUnknown(p.exchangeName, p.coin, result, oErr)))
				} else {
					writeLog(fmt.Sprintf("[분할청산] #%d 주문 실패: %v", orderNum, oErr))
				}
				orderCancel()
				break
			}
			// QA-3 A2: phantom-fill (Success=true, Filled=0) 차단.
			if result != nil && result.Success && result.Filled > 0 {
				filled = result.Filled
			} else {
				msg := ""
				if result != nil {
					msg = result.Message
					if result.Success && result.Filled <= 0 {
						msg = "Success=true but Filled=0 (IOC 미체결?)"
					}
				}
				writeLog(fmt.Sprintf("[분할청산] #%d 주문 거부: %s (잔여 %.4f)", orderNum, msg, remaining))
				orderCancel()
				break
			}
		}

		orderCancel()

		totalFilled += filled
		remaining -= filled
		if remaining < 0 {
			remaining = 0
		}
		progress := (p.targetQty - remaining) / p.targetQty * 100

		writeLog(fmt.Sprintf("[분할청산] #%d 호가물량 %.0f -> 소화 %.0f 체결 %.0f -- 잔여 %.0f (%.1f%%)",
			orderNum, availableQty, chunk, filled, remaining, progress))

		cs.emitEvent("gradual:progress", GradualProgressEvent{
			Key: p.logKey, Remaining: remaining, Total: p.targetQty, Progress: progress,
		})
		if cs.taskManager != nil {
			cs.taskManager.UpdateProgress(taskID, totalFilled, 0, orderNum,
				fmt.Sprintf("chunk %d 체결: %.4f (잔여 %.4f)", orderNum, filled, remaining))
		}

		if remaining > 0 {
			time.Sleep(p.orderInterval)
		}
	}

	// 검증: 포지션 재조회
	writeLog("===== 거래 검증 시작 =====")
	writeLog(fmt.Sprintf("주문 기록: %d건, 총 체결량: %.4f", orderNum, totalFilled))

	time.Sleep(2 * time.Second)
	verifyCtx, verifyCancel := context.WithTimeout(ctx, 10*time.Second)
	defer verifyCancel()

	if p.marketType == "futures" {
		pos, err := ovsEx.GetPosition(verifyCtx, p.coin)
		if err != nil {
			writeLog(fmt.Sprintf("[검증] 포지션 조회 실패: %v", err))
		} else if pos == nil || pos.Size <= 0 {
			writeLog(fmt.Sprintf("[검증] 포지션 없음 -- 전량 청산 확인 (시작 %.4f, 목표 %.4f, 체결 %.4f)", p.positionQty, p.targetQty, totalFilled))
		} else {
			expectedRemaining := p.positionQty - totalFilled
			diff := pos.Size - expectedRemaining
			match := "일치"
			if diff > 0.01 || diff < -0.01 {
				match = fmt.Sprintf("불일치 (차이: %.4f)", diff)
			}
			writeLog(fmt.Sprintf("[검증] 현재포지션=%.4f, 예상잔여=%.4f -> %s", pos.Size, expectedRemaining, match))
		}
	} else {
		bal, err := ovsEx.GetSpotBalance(verifyCtx, p.coin)
		if err != nil {
			writeLog(fmt.Sprintf("[검증] 잔고 조회 실패: %v", err))
		} else {
			freeAmt := float64(0)
			if bal != nil {
				freeAmt = bal.Free
			}
			writeLog(fmt.Sprintf("[검증] 현재잔고=%.4f, 체결량=%.4f", freeAmt, totalFilled))
		}
	}

	writeLog(fmt.Sprintf("===== 분할청산 완료: 총 %d회, %.4f 청산 =====", orderNum, totalFilled))

	// 히스토리 기록
	umStatus := "success"
	if totalFilled == 0 {
		umStatus = "failed"
	} else if remaining > 0 {
		umStatus = "partial"
	}
	umClosedRatio := 0.0
	if p.positionQty > 0 {
		umClosedRatio = totalFilled / p.positionQty
	}
	cs.recordClose(&CloseRecord{
		Timestamp:       time.Now().UTC().Format(time.RFC3339),
		Coin:            p.coin,
		FuturesExchange: p.exchangeName,
		MarketType:      p.marketType,
		Side:            p.oppositeSide,
		Size:            totalFilled,
		PnL:             p.positionPnL * umClosedRatio,
		CloseType:       "gradual",
		Status:          umStatus,
	})

	if cs.taskManager != nil {
		final := TaskStateCompleted
		msg := fmt.Sprintf("완료: %d회, %.4f 청산", orderNum, totalFilled)
		if umStatus == "failed" {
			final = TaskStateFailed
			msg = "실패: 체결 없음"
		} else if umStatus == "partial" {
			msg = fmt.Sprintf("부분완료: %.4f / %.4f", totalFilled, p.targetQty)
		}
		cs.taskManager.UpdateState(taskID, final, msg)
	}
}

// gradualCloseFuturesPair 선물 롱<->숏 헷지 쌍 분할 청산
// pairID 형식: "bybit_bybit_HOOK" (longEx_shortEx_coin)
// closeQty 는 현물 단위. fullClose=true 면 closeQty 무시하고 전량.
func (cs *CloseService) gradualCloseFuturesPair(ctx context.Context, pairID string, closeQty float64, fullClose bool, release func()) (string, error) {
	parts := strings.SplitN(pairID, "_", 3)
	if len(parts) != 3 {
		return "", fmt.Errorf("잘못된 pairID 형식: %s", pairID)
	}
	longExName := parts[0]
	shortExName := parts[1]
	coin := parts[2]

	logKey := fmt.Sprintf("gradual_%s_ff", pairID)

	// 선물 심볼 변환 (중앙 레지스트리 -- 롱 거래소 기준)
	futuresCoin, factor := exchange.ResolveFuturesMapping(longExName, coin)

	preCtx, preCancel := context.WithTimeout(ctx, 10*time.Second)
	defer preCancel()

	// 롱/숏 포지션 확인
	longEx, ok := cs.exchangeMgr.GetOverseasExchange(longExName)
	if !ok {
		return "", fmt.Errorf("거래소 %s 연결 안됨", longExName)
	}
	shortEx, ok := cs.exchangeMgr.GetOverseasExchange(shortExName)
	if !ok {
		return "", fmt.Errorf("거래소 %s 연결 안됨", shortExName)
	}

	futuresSymbol := futuresCoin + "USDT"
	var longPos, shortPos *exchange.Position

	// 롱 거래소에서 전체 포지션 조회
	longPositions, err := longEx.GetAllPositions(preCtx)
	if err != nil {
		return "", fmt.Errorf("%s 포지션 조회 실패: %v", longExName, err)
	}
	for _, p := range longPositions {
		if p != nil && strings.EqualFold(p.Symbol, futuresSymbol) && p.Side == "long" && p.Size > 0 {
			longPos = p
			break
		}
	}
	if longPos == nil {
		return "", fmt.Errorf("%s %s 롱 포지션 없음", longExName, futuresCoin)
	}

	// 숏 거래소에서 포지션 조회
	if longExName == shortExName {
		for _, p := range longPositions {
			if p != nil && strings.EqualFold(p.Symbol, futuresSymbol) && p.Side == "short" && p.Size > 0 {
				shortPos = p
				break
			}
		}
	} else {
		shortPositions, err := shortEx.GetAllPositions(preCtx)
		if err != nil {
			return "", fmt.Errorf("%s 포지션 조회 실패: %v", shortExName, err)
		}
		for _, p := range shortPositions {
			if p != nil && strings.EqualFold(p.Symbol, futuresSymbol) && p.Side == "short" && p.Size > 0 {
				shortPos = p
				break
			}
		}
	}
	if shortPos == nil {
		return "", fmt.Errorf("%s %s 숏 포지션 없음", shortExName, futuresCoin)
	}

	// 매칭 수량 (작은 쪽 기준)
	maxQty := longPos.Size
	if shortPos.Size < maxQty {
		maxQty = shortPos.Size
	}

	var targetQty float64
	if fullClose {
		targetQty = maxQty
	} else {
		if closeQty <= 0 {
			return "", fmt.Errorf("청산 수량이 0 이하입니다: %.4f", closeQty)
		}
		requested := closeQty / factor // 현물 단위 -> 선물 단위
		if requested > maxQty+1e-9 {
			return "", fmt.Errorf("청산 수량 %.4f 가 최대 %.4f 를 초과합니다", closeQty, maxQty*factor)
		}
		targetQty = requested
	}

	targetSpotQty := targetQty * factor // 표시용 현물 단위

	cs.logger.Info().Str("pairID", pairID).Str("coin", coin).
		Float64("targetQty", targetQty).Msg("선선분할 시작")

	// 비동기 분할 청산
	go func() {
		defer release()
		cs.runGradualFuturesPairClose(ctx, gradualFuturesPairParams{
			longExName:     longExName,
			shortExName:    shortExName,
			coin:           coin,
			futuresCoin:    futuresCoin,
			factor:         factor,
			targetQty:      targetQty,
			targetSpotQty:  targetSpotQty,
			absorptionRate: gradualAbsorptionRate,
			orderInterval:  gradualOrderInterval,
			maxSlippagePct: gradualMaxSlippagePct,
			maxSpreadPct:   gradualMaxSpreadPct,
			logKey:         logKey,
			longPos:        longPos,
			shortPos:       shortPos,
		})
	}()

	return fmt.Sprintf("선선분할 시작: %s %s(롱)-%s(숏) 목표 %.4f (오더북 30%% 소화)", coin, longExName, shortExName, targetQty), nil
}

// gradualFuturesPairParams 선선 분할 청산 파라미터
type gradualFuturesPairParams struct {
	longExName     string
	shortExName    string
	coin           string
	futuresCoin    string
	factor         float64
	targetQty      float64
	targetSpotQty  float64
	absorptionRate float64
	orderInterval  time.Duration
	maxSlippagePct float64
	maxSpreadPct   float64
	logKey         string
	longPos        *exchange.Position
	shortPos       *exchange.Position
}

// runGradualFuturesPairClose 선선 분할 청산 실행 (goroutine)
func (cs *CloseService) runGradualFuturesPairClose(ctx context.Context, p gradualFuturesPairParams) {
	var taskID string
	defer func() {
		if r := recover(); r != nil {
			msg := fmt.Sprintf("[CRITICAL][선선분할] PANIC: %v", r)
			cs.logger.Error().Interface("panic", r).Str("key", p.logKey).Str("coin", p.coin).Msg(msg)
			cs.emitEvent("gradual:log", GradualLogEvent{Key: p.logKey, Message: msg})
			if taskID != "" && cs.taskManager != nil {
				cs.taskManager.UpdateState(taskID, TaskStateFailed, msg)
			}
			if cs.notifier != nil {
				cs.notifier.SendAsync(fmt.Sprintf("🚨 [%s] gradual_ff PANIC — 수동 확인 필요: %v", p.coin, r))
			}
		}
	}()

	longEx, longOk := cs.exchangeMgr.GetOverseasExchange(p.longExName)
	shortEx, shortOk := cs.exchangeMgr.GetOverseasExchange(p.shortExName)
	if !longOk || longEx == nil || !shortOk || shortEx == nil {
		msg := fmt.Sprintf("[CRITICAL][선선분할] 거래소 disconnected (long=%s ok=%t, short=%s ok=%t) — 청산 중단",
			p.longExName, longOk, p.shortExName, shortOk)
		cs.logger.Error().Str("longEx", p.longExName).Str("shortEx", p.shortExName).Msg(msg)
		cs.emitEvent("gradual:log", GradualLogEvent{Key: p.logKey, Message: msg})
		if cs.notifier != nil {
			cs.notifier.SendAsync(fmt.Sprintf("🚨 [%s] gradual_ff 시작 실패: %s/%s 중 연결 안 됨", p.coin, p.longExName, p.shortExName))
		}
		return
	}

	// TaskManager 등록 (threshold 미적용 — Wave G2 범위 외)
	taskID = fmt.Sprintf("gradual-ff-%s-%d", p.coin, time.Now().UnixMilli())
	if cs.taskManager != nil {
		cs.taskManager.Register(taskID, &TaskInfo{
			ID:           taskID,
			Type:         "gradual_futures_pair",
			Coin:         p.coin,
			SpotExchange: p.longExName,
			FutExchange:  p.shortExName,
			Direction:    "close_long_short",
			TargetQty:    p.targetSpotQty,
			State:        TaskStateRunning,
		})
	}

	writeLog := func(msg string) {
		cs.logger.Info().Str("key", p.logKey).Msg(msg)
		cs.emitEvent("gradual:log", GradualLogEvent{Key: p.logKey, Message: msg})
		if cs.taskManager != nil {
			cs.taskManager.AppendLog(taskID, msg)
		}
	}

	writeLog(fmt.Sprintf("[선선분할] %s %s(롱)-%s(숏) 시작 -- 선물 %.4f (소화율 %.0f%%)",
		p.coin, p.longExName, p.shortExName, p.targetQty, p.absorptionRate*100))

	remaining := p.targetQty // 선물 단위
	orderNum := 0
	var totalLongFilled, totalShortFilled float64
	var refLongPrice, refShortPrice float64 // 기준가 (첫 주문 시 오더북 best price)
	consecutiveFails := 0
	zeroQtyRetries := 0

	for remaining > 0 {
		if cs.partialFillBlocked.Load() {
			writeLog("[선선분할] partialFillBlocked=true -- 후속 chunk 차단")
			break
		}
		orderCtx, orderCancel := context.WithTimeout(ctx, 15*time.Second)

		// 양쪽 오더북 병렬 조회
		type obResult struct {
			available float64
			bestPrice float64
			depth     []exchange.OrderbookEntry
			book      *exchange.Orderbook
			err       error
		}
		longObCh := make(chan obResult, 1)
		shortObCh := make(chan obResult, 1)

		// 롱 청산 = sell -> bid 물량 확인
		go func() {
			ob, err := longEx.GetFuturesOrderbook(orderCtx, p.futuresCoin)
			if err != nil || ob == nil {
				longObCh <- obResult{err: err}
				return
			}
			var avail float64
			for _, b := range ob.Bids {
				avail += b.Quantity
			}
			var best float64
			if len(ob.Bids) > 0 {
				best = ob.Bids[0].Price
			}
			longObCh <- obResult{available: avail, bestPrice: best, depth: ob.Bids, book: ob}
		}()

		// 숏 청산 = buy -> ask 물량 확인
		go func() {
			ob, err := shortEx.GetFuturesOrderbook(orderCtx, p.futuresCoin)
			if err != nil || ob == nil {
				shortObCh <- obResult{err: err}
				return
			}
			var avail float64
			for _, a := range ob.Asks {
				avail += a.Quantity
			}
			var best float64
			if len(ob.Asks) > 0 {
				best = ob.Asks[0].Price
			}
			shortObCh <- obResult{available: avail, bestPrice: best, depth: ob.Asks, book: ob}
		}()

		longOb := <-longObCh
		shortOb := <-shortObCh

		if longOb.err != nil || shortOb.err != nil {
			writeLog(fmt.Sprintf("[선선분할] #%d 오더북 조회 실패 (롱:%v, 숏:%v) -- 1초 후 재시도", orderNum+1, longOb.err, shortOb.err))
			orderCancel()
			consecutiveFails++
			if consecutiveFails >= 5 {
				writeLog("[선선분할] 오더북 조회 5회 연속 실패 -- 중단")
				break
			}
			time.Sleep(time.Second)
			continue
		}
		consecutiveFails = 0

		// 기준가 기록 (첫 주문 시)
		if orderNum == 0 {
			refLongPrice = longOb.bestPrice
			refShortPrice = shortOb.bestPrice
		}

		// 슬리피지 체크: 현재 best price vs 기준가
		if refLongPrice > 0 && longOb.bestPrice > 0 {
			slippage := math.Abs(longOb.bestPrice-refLongPrice) / refLongPrice * 100
			if slippage > p.maxSlippagePct {
				writeLog(fmt.Sprintf("[선선분할] 롱 슬리피지 %.2f%% > %.1f%% 초과 -- 중단 (기준 %.4f → 현재 %.4f)",
					slippage, p.maxSlippagePct, refLongPrice, longOb.bestPrice))
				orderCancel()
				break
			}
		}
		if refShortPrice > 0 && shortOb.bestPrice > 0 {
			slippage := math.Abs(shortOb.bestPrice-refShortPrice) / refShortPrice * 100
			if slippage > p.maxSlippagePct {
				writeLog(fmt.Sprintf("[선선분할] 숏 슬리피지 %.2f%% > %.1f%% 초과 -- 중단 (기준 %.4f → 현재 %.4f)",
					slippage, p.maxSlippagePct, refShortPrice, shortOb.bestPrice))
				orderCancel()
				break
			}
		}

		// TODO(spread-fix): single-side depth 로 잘못 계산하는 버그. Phase 4 에서 정확한
		// bid-ask 양측 spread 로 재구현. 현재는 false-positive abort 방지 위해 가드 비활성화. QA-2 MK1.

		// 양쪽 중 작은 쪽 기준 chunk (선물 단위)
		longChunk := longOb.available * p.absorptionRate
		shortChunk := shortOb.available * p.absorptionRate
		chunk := longChunk
		if shortChunk < chunk {
			chunk = shortChunk
		}
		if chunk <= 0 {
			zeroQtyRetries++
			if zeroQtyRetries >= 10 {
				writeLog("[선선분할] 호가 물량 0이 10회 연속 -- 중단")
				orderCancel()
				break
			}
			writeLog(fmt.Sprintf("[선선분할] 호가 물량 0 -- 1초 후 재시도 (%d/10)", zeroQtyRetries))
			orderCancel()
			time.Sleep(time.Second)
			continue
		}
		zeroQtyRetries = 0
		if chunk > remaining {
			chunk = remaining
		}
		if cs.IsCloseWalkEnabled() {
			if cs.closeWalkOrderbookStale(longOb.book) || cs.closeWalkOrderbookStale(shortOb.book) {
				writeLog("[선선분할] walk 오더북 stale -- 기존 chunk 경로 사용")
			} else {
				walk, err := cs.calcCloseWalk(close_walk.CloseWalkParams{
					KrBook:         longOb.book,
					FrBook:         shortOb.book,
					Remaining:      remaining,
					Fx:             1.0,
					CloseSide:      "sell",
					Mode:           close_walk.ModeImmediate,
					SlippageCapPct: cs.closeWalkConfig.ImmediateSlippageCapPct,
				})
				if err != nil {
					writeLog(fmt.Sprintf("[선선분할] walk 계산 실패 -- 기존 chunk 경로 사용: %v", err))
				} else if walk == nil || !validPositive(walk.Qty) {
					reason := "nil-or-invalid"
					if walk != nil && walk.RejectReason != "" {
						reason = walk.RejectReason
					}
					writeLog(fmt.Sprintf("[선선분할] walk qty=0 -- chunk 스킵: %s", reason))
					chunk = 0
				} else {
					chunk = walk.Qty
					if chunk > remaining {
						chunk = remaining
					}
					writeLog(fmt.Sprintf("[선선분할] walk chunk %.6f (remaining %.6f, slip %.4f%%)", chunk, remaining, walk.AvgSlippagePct))
				}
			}
		}
		if chunk <= 0 {
			zeroQtyRetries++
			if zeroQtyRetries >= 10 {
				writeLog("[선선분할] walk chunk 0이 10회 연속 -- 중단")
				orderCancel()
				break
			}
			writeLog(fmt.Sprintf("[선선분할] walk chunk 0 -- 1초 후 재시도 (%d/10)", zeroQtyRetries))
			orderCancel()
			time.Sleep(time.Second)
			continue
		}
		zeroQtyRetries = 0
		if remaining <= chunk*1.5 {
			chunk = remaining
		}

		orderNum++

		// 양쪽 동시 주문: 롱 청산(sell) + 숏 청산(buy)
		type orderRes struct {
			result *exchange.OrderResult
			err    error
		}
		longResCh := make(chan orderRes, 1)
		shortResCh := make(chan orderRes, 1)

		go func() {
			r, e := longEx.PlaceFuturesOrder(orderCtx, &exchange.OrderRequest{
				Symbol:     p.futuresCoin,
				Side:       "sell",
				OrderType:  exchange.OrderTypeMarket,
				Amount:     chunk,
				ReduceOnly: true,
			})
			longResCh <- orderRes{r, e}
		}()

		go func() {
			r, e := shortEx.PlaceFuturesOrder(orderCtx, &exchange.OrderRequest{
				Symbol:     p.futuresCoin,
				Side:       "buy",
				OrderType:  exchange.OrderTypeMarket,
				Amount:     chunk,
				ReduceOnly: true,
			})
			shortResCh <- orderRes{r, e}
		}()

		longR := <-longResCh
		shortR := <-shortResCh
		orderCancel()

		// QA-3 A2: Filled > 0 도 OK 조건. phantom-fill 차단.
		longOk := longR.err == nil && longR.result != nil && longR.result.Success && longR.result.Filled > 0
		shortOk := shortR.err == nil && shortR.result != nil && shortR.result.Success && shortR.result.Filled > 0

		var longFilled, shortFilled float64
		if longR.result != nil {
			longFilled = longR.result.Filled
		}
		if shortR.result != nil {
			shortFilled = shortR.result.Filled
		}

		// AC-4: 결과 확인 불가 leg 는 이미 체결됐을 수 있다 → rollback/block 없이 leg 당 알림 후 중단 (D1, OD-1).
		// 확인 체결된 leg 만 합산 (unknown leg 는 ok=false, OD-5).
		longUnknown := errors.Is(longR.err, exchange.ErrOrderOutcomeUnknown)
		shortUnknown := errors.Is(shortR.err, exchange.ErrOrderOutcomeUnknown)
		if longUnknown || shortUnknown {
			if longUnknown {
				writeLog(fmt.Sprintf("[선선분할] #%d [MANUAL] 롱청산 주문 결과 확인 불가 — rollback 안 함, 중단: %s",
					orderNum, cs.alertOrderUnknown(p.longExName, p.futuresCoin, longR.result, longR.err)))
			}
			if shortUnknown {
				writeLog(fmt.Sprintf("[선선분할] #%d [MANUAL] 숏청산 주문 결과 확인 불가 — rollback 안 함, 중단: %s",
					orderNum, cs.alertOrderUnknown(p.shortExName, p.futuresCoin, shortR.result, shortR.err)))
			}
			if longOk {
				totalLongFilled += longFilled
			}
			if shortOk {
				totalShortFilled += shortFilled
			}
			break
		}

		if !longOk && !shortOk {
			writeLog(fmt.Sprintf("[선선분할] #%d 양쪽 주문 실패 -- 중단", orderNum))
			break
		}
		if !longOk {
			// QA-3 A3: 숏만 체결됨 (롱 청산 sell 실패) → 숏 청산 rollback (반대 side)
			// p.shortPos.Side 는 "short". 숏 청산을 위해 한 매수 (filledSide="buy") → rollback은 sell
			rb := cs.rollbackOverseas(nil, p.shortExName, shortEx, p.futuresCoin, "buy", shortFilled, true /*isFutures*/)
			if rb.Success {
				writeLog(fmt.Sprintf("[선선분할] #%d 숏 rollback 완료 (%.6f)", orderNum, rb.FilledQty))
			} else {
				writeLog(fmt.Sprintf("[선선분할] #%d 숏 rollback 실패: %v", orderNum, rb.FinalErr))
			}
			cs.blockGradualPartialFill("선선분할", p.coin, orderNum, "롱청산", "숏청산", shortFilled, writeLog)
			totalShortFilled += shortFilled
			break
		}
		if !shortOk {
			// QA-3 A3: 롱만 체결됨 (숏 청산 buy 실패) → 롱 청산 rollback (반대 side)
			// 롱 청산을 위해 한 매도 (filledSide="sell") → rollback은 buy
			rb := cs.rollbackOverseas(nil, p.longExName, longEx, p.futuresCoin, "sell", longFilled, true /*isFutures*/)
			if rb.Success {
				writeLog(fmt.Sprintf("[선선분할] #%d 롱 rollback 완료 (%.6f)", orderNum, rb.FilledQty))
			} else {
				writeLog(fmt.Sprintf("[선선분할] #%d 롱 rollback 실패: %v", orderNum, rb.FinalErr))
			}
			cs.blockGradualPartialFill("선선분할", p.coin, orderNum, "숏청산", "롱청산", longFilled, writeLog)
			totalLongFilled += longFilled
			break
		}

		totalLongFilled += longFilled
		totalShortFilled += shortFilled
		filled := longFilled
		if shortFilled < filled {
			filled = shortFilled
		}
		remaining -= filled
		if remaining < 0 {
			remaining = 0
		}
		progress := (p.targetQty - remaining) / p.targetQty * 100

		writeLog(fmt.Sprintf("[선선분할] #%d 롱청산 %.4f, 숏청산 %.4f -- 잔여 %.4f (%.1f%%)",
			orderNum, longFilled, shortFilled, remaining, progress))

		cs.emitEvent("gradual:progress", GradualProgressEvent{
			Key: p.logKey, Remaining: remaining * p.factor, Total: p.targetSpotQty, Progress: progress,
		})
		if cs.taskManager != nil {
			cs.taskManager.UpdateProgress(taskID, totalLongFilled*p.factor, 0, orderNum,
				fmt.Sprintf("chunk %d: 롱 %.4f / 숏 %.4f (잔여 %.4f)", orderNum, longFilled, shortFilled, remaining))
		}

		if remaining > 0 {
			time.Sleep(p.orderInterval)
		}
	}

	// 검증
	writeLog("===== 거래 검증 =====")
	writeLog(fmt.Sprintf("총 %d회 주문, 롱청산: %.4f, 숏청산: %.4f", orderNum, totalLongFilled, totalShortFilled))

	time.Sleep(2 * time.Second)
	verifyCtx, verifyCancel := context.WithTimeout(ctx, 10*time.Second)
	defer verifyCancel()

	lp, err := longEx.GetPosition(verifyCtx, p.futuresCoin)
	if err != nil {
		writeLog(fmt.Sprintf("[검증] 롱 포지션 조회 실패: %v", err))
	} else if lp == nil || lp.Size <= 0 {
		writeLog("[검증] 롱 포지션 없음 -- 전량 청산 확인")
	} else {
		writeLog(fmt.Sprintf("[검증] 롱 현재=%.4f, 예상=%.4f", lp.Size, p.longPos.Size-totalLongFilled))
	}

	sp, err := shortEx.GetPosition(verifyCtx, p.futuresCoin)
	if err != nil {
		writeLog(fmt.Sprintf("[검증] 숏 포지션 조회 실패: %v", err))
	} else if sp == nil || sp.Size <= 0 {
		writeLog("[검증] 숏 포지션 없음 -- 전량 청산 확인")
	} else {
		writeLog(fmt.Sprintf("[검증] 숏 현재=%.4f, 예상=%.4f", sp.Size, p.shortPos.Size-totalShortFilled))
	}

	writeLog(fmt.Sprintf("===== 선선분할 완료: %s %s(롱)-%s(숏) =====", p.coin, p.longExName, p.shortExName))

	// 히스토리 기록
	ffStatus := "success"
	if totalLongFilled == 0 && totalShortFilled == 0 {
		ffStatus = "failed"
	} else if remaining > 0 {
		ffStatus = "partial"
	}
	ffClosedRatio := 0.0
	if p.longPos.Size > 0 {
		ffClosedRatio = totalLongFilled / p.longPos.Size
	}
	ffPnL := (p.longPos.UnrealizedPL + p.shortPos.UnrealizedPL) * ffClosedRatio
	cs.recordClose(&CloseRecord{
		Timestamp:       time.Now().UTC().Format(time.RFC3339),
		PairID:          p.logKey,
		Coin:            p.coin,
		SpotExchange:    p.longExName,
		FuturesExchange: p.shortExName,
		Size:            totalLongFilled,
		PnL:             ffPnL,
		CloseType:       "gradual",
		Status:          ffStatus,
	})

	if cs.taskManager != nil {
		final := TaskStateCompleted
		msg := fmt.Sprintf("완료: 롱 %.4f / 숏 %.4f", totalLongFilled, totalShortFilled)
		if ffStatus == "failed" {
			final = TaskStateFailed
			msg = "실패: 체결 없음"
		} else if ffStatus == "partial" {
			msg = fmt.Sprintf("부분완료: 롱 %.4f / 숏 %.4f (잔여 %.4f)", totalLongFilled, totalShortFilled, remaining)
		}
		cs.taskManager.UpdateState(taskID, final, msg)
	}
}

// CloseAllPairs 전체 헷지 쌍 청산
// 현재는 placeholder -- PositionCache 연동 후 구현 가능
func (cs *CloseService) CloseAllPairs(ctx context.Context) (string, error) {
	// PositionCache가 연동되면 모든 매칭 페어를 순회하며 CloseHedgedPair 호출
	// 현재는 미구현 반환
	return "", fmt.Errorf("CloseAllPairs: PositionCache 연동 필요 (Phase 3 완료 후 구현)")
}

// checkSlippage 청산 수량만큼 오더북을 소화했을 때의 슬리피지 사전 체크.
// side: "sell" (현물/선물 롱 청산) 또는 "buy" (선물 숏 청산)
// isFutures: true 면 선물 오더북, false 면 현물 오더북
// 슬리피지 = |avgPrice - bestPrice| / bestPrice * 100
// cfg.MaxSlippagePct 초과 시 에러 반환 (주문 없음).
func (cs *CloseService) checkSlippage(
	ctx context.Context,
	exName, symbol, side string,
	qty float64,
	isFutures bool,
) error {
	maxSlip := 0.3 // 변동성 높을 때 0.3%
	if cs.cfg != nil && cs.cfg.MaxSlippagePct > 0 {
		maxSlip = cs.cfg.MaxSlippagePct
	}

	var levels []exchange.OrderbookEntry

	ovsEx, ok := cs.exchangeMgr.GetOverseasExchange(exName)
	if ok {
		var ob *exchange.Orderbook
		var err error
		if isFutures {
			ob, err = ovsEx.GetFuturesOrderbook(ctx, symbol)
		} else {
			ob, err = ovsEx.GetSpotOrderbook(ctx, symbol)
		}
		if err != nil {
			return fmt.Errorf("오더북 조회 실패: %w", err)
		}
		if ob == nil {
			return fmt.Errorf("오더북 비어있음")
		}
		if side == "sell" {
			levels = ob.Bids
		} else {
			levels = ob.Asks
		}
	} else {
		domEx, ok := cs.exchangeMgr.GetDomesticExchange(exName)
		if !ok {
			return fmt.Errorf("거래소 %s 연결 안됨", exName)
		}
		ob, err := domEx.GetOrderbook(ctx, symbol)
		if err != nil {
			return fmt.Errorf("오더북 조회 실패: %w", err)
		}
		if ob == nil {
			return fmt.Errorf("오더북 비어있음")
		}
		if side == "sell" {
			levels = ob.Bids
		} else {
			levels = ob.Asks
		}
	}

	if len(levels) == 0 {
		return fmt.Errorf("오더북 비어있음")
	}

	bestPrice := levels[0].Price
	var notional, walked float64
	for _, lvl := range levels {
		take := lvl.Quantity
		if walked+take > qty {
			take = qty - walked
		}
		notional += lvl.Price * take
		walked += take
		if walked >= qty {
			break
		}
	}

	if walked < qty-1e-9 {
		return fmt.Errorf("오더북 depth 부족: %.6f / %.6f", walked, qty)
	}

	avgPrice := notional / walked
	var slip float64
	if side == "sell" {
		slip = (bestPrice - avgPrice) / bestPrice * 100
	} else {
		slip = (avgPrice - bestPrice) / bestPrice * 100
	}

	if slip > maxSlip {
		return fmt.Errorf("슬리피지 %.2f%% > 허용 %.2f%% — 주문 차단", slip, maxSlip)
	}

	return nil
}
