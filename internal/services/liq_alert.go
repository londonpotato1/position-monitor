// Package services - LiqAlertService: 사용자가 ON 한 선물 포지션 (sf 헷지 선물 숏, 미매칭 선물 숏/롱) 의
// 청산가 근접 / 진입가 대비 불리한 변동 (숏 상승, 롱 하락) 텔레그램 알림.
//
// 5초마다 PositionCache.Snapshot 만 읽는다 (Refresh/REST 호출 없음, WS 가격 미사용).
// 평가 1회의 항목은 한 메시지로 묶는다 (Telegram 4096자 초과 시 항목 경계에서 분할).
// 긴급 항목(청산 ≤15% 단계·도달/초과, 상승 알림)이 든 메시지는 같은 내용을 1초 간격 10회 보낸다 (상태 메시지만이면 1회).
// 발송 상태(단계/반복 시각/상승 레벨/감시 불가·복구/시작 메시지)는 전송 성공 후에만 기록한다 (반복 전송은 첫 성공 시 1회 기록).
// 영속(SQLite): 토글 + 마지막 발송 상승 레벨 + 자동 ON/수동 OFF 막음. 단계·타이머는 메모리 전용 (재시작 시 현재 단계 1회 재알림).
package services

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	localdb "github.com/londonpotato1/position-monitor/internal/db"
	"github.com/londonpotato1/position-monitor/internal/exchange"
	"github.com/londonpotato1/position-monitor/internal/notify"

	"github.com/rs/zerolog"
)

// 청산 거리 단계 (distance ≤ pct, 얕은→깊은 순) 와 체류 중 반복 주기 (0 = 반복 없음) — PD-1.
var liqTiers = []struct {
	pct    float64
	repeat time.Duration
}{
	{100, 0}, {80, 0}, {70, 0}, {60, 0}, {50, 0},
	{40, 4 * time.Hour}, {30, time.Hour}, {15, 15 * time.Minute}, {5, 2 * time.Minute},
}

var riseLevels = []float64{20, 30, 40} // PD-3

// 토글 가능한 선물 거래소 (PD-5). KuCoin/MEXC/HTX/Lighter 는 mark 신뢰 불가로 미지원.
var liqAlertExchanges = []string{"binance", "bybit", "okx", "gate", "bitget", "hyperliquid"}

// 포지션 규모로 알림 자동 ON/OFF 하는 키: 수량이 코인 개수인 USDT 무기한 (프론트 positionDisplay.ts positionNotional 과 같은 규칙).
var (
	liqAutoExchanges = []string{"binance", "bybit", "bitget"}
	liqAutoSymbol    = regexp.MustCompile(`^[A-Z0-9]+USDT$`)
)

const (
	liqAutoNotional = 3000.0 // 포지션 규모 (USDT) 이 값 초과면 알림 자동 ON, mark·진입가 기준 모두 미만이면 자동 OFF
	liqAutoOn       = 1      // liq_alert_keys.auto: 자동 ON 으로 켜짐 (0 = 없음)
	liqAutoBlocked  = 2      // liq_alert_keys.auto: 수동 OFF → 포지션이 없어질 때까지 자동 ON 안 함
)

const (
	liqTierExitPct    = 2.0 // PD-2: 단계 t 이탈은 distance > t + 2%p
	riseRearmPct      = 5.0 // PD-3: 레벨 재무장은 rise < level − 5%p
	liqStaleAfter     = 30 * time.Second
	liqDownAlertAfter = 60 * time.Second
	liqUrgentTierPct  = 15.0 // 이 이하 청산 단계 (15%/5%, 도달/초과) + 상승 알림 = 긴급
	liqUrgentCopies   = 10   // 긴급 메시지 반복 전송 횟수 (간격 burstGap)
	liqNetDropPct     = 20.0 // OD-1: 선물 총수량이 직전 기준보다 이만큼(%) 이상 줄면 급감
	telegramMaxChars  = 4096 // Bot API sendMessage: text 1-4096 characters
	liqSep            = "\n\n"
	liqFooter         = "※ 알림 끄기: 앱 헷지·미매칭 표의 알림 토글"

	liqWatchOK      = "ok"
	liqWatchNoLiq   = "청산가 없음"
	liqWatchBad     = "데이터 오류"
	liqWatchDown    = "감시 불가"
	liqWatchGone    = "행 없음"
	liqWatchPending = "확인 중"
)

const liqAlertSchema = `
CREATE TABLE IF NOT EXISTS liq_alert_keys (
    exchange   TEXT    NOT NULL,
    symbol     TEXT    NOT NULL,
    enabled    INTEGER NOT NULL DEFAULT 0,
    rise_level REAL    NOT NULL DEFAULT 0,
    auto       INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (exchange, symbol)
);`

// liqKey 토글 단위 = 선물 거래소 + 원시 선물 심볼 (D2/PD-5).
type liqKey struct{ exchange, symbol string }

// liqState 키별 메모리 상태.
type liqState struct {
	tier      int       // 현재 단계 index (-1 = 단계 밖)
	since     time.Time // 반복 주기 기준 (마지막 발송 또는 얕은 단계 이동 시각)
	beyond    bool      // 마지막 단계 발송이 도달/초과 (거리 ≤ 0) → 체류 중 재돌파 즉시 발송 안 함
	downSince time.Time // 감시 불가 시작 (zero = 감시 중)
	downSent  bool      // "감시 불가" 발송됨 → 복구 시 "감시 복구" 1회
	watch     string

	// 음성 (voiceTiers) — 전송 성공과 무관하게 judge 가 바로 진행. 만드는 곳마다 vTier -1, vRise = s.rise[k]
	vTier   int // 음성 단계 index (-1 = 단계 밖)
	vSince  time.Time
	vBeyond bool
	vRise   float64 // 마지막으로 말한 불리한 변동 레벨

	// 안전망 (선물 총수량 사라짐·급감) — 행 없음·감시 종료 초기화에도 남긴다. size·vSize 0 = 기준 없음
	size       float64   // 텔레그램 기준 — 전송 성공 commit 에서만 진행
	vSize      float64   // 음성 기준 — 바로 진행
	vSpot      float64   // 짝 현물 거래소들의 그 코인 현물 합 기준 (0 = sf 짝 없음·현물 조회 실패) — 현물 먼저 판 직후 선물 감소를 짝으로 보게 최대 2분 유지
	vSpotEx    string    // vSpot 때 짝 현물 거래소 목록 (정렬, 쉼표) — 바뀌면 짝으로 보지 않는다
	vSpotAt    time.Time // vSpot 을 잡은 (또는 같은 값을 다시 본) 스냅샷 시각
	vCutAt     time.Time // 마지막 급감 음성 시각 (10분에 1번)
	side, coin string    // 이름 녹음 (마지막으로 본 leg)
	goneTicks  int       // 총수량 0 을 본 새 스냅샷 수
	goneAt     time.Time // 마지막으로 센 스냅샷 시각 (같은 스냅샷은 두 번 세지 않는다)
	goneSpoken bool      // 사라짐을 이미 말함 (텔레그램 재시도 중 다시 말하지 않게)
}

// liqTarget 감시 대상 선물 leg 와 알림 첫 줄 이름 (헷지 = 코인, 미매칭 = "미매칭 숏"/"미매칭 롱").
type liqTarget struct {
	name string
	leg  *HedgedPositionLeg
}

// liqItem 알림 1줄. commit 은 이 항목이 든 메시지 (첫) 전송 성공 후 s.mu 하에서 실행된다.
// urgent 항목이 하나라도 든 메시지는 liqUrgentCopies 회 반복 전송한다.
type liqItem struct {
	text   string
	urgent bool
	commit func()
}

// LiqAlertKeyStatus ON 키 1개의 감시 상태.
type LiqAlertKeyStatus struct {
	Exchange string `json:"exchange"`
	Symbol   string `json:"symbol"`
	Watch    string `json:"watch"` // ok / 청산가 없음 / 데이터 오류 / 감시 불가 / 행 없음 / 확인 중
}

// LiqAlertStatus 알림 상태 조회 결과.
type LiqAlertStatus struct {
	Keys               []LiqAlertKeyStatus `json:"keys"`
	Deliverable        bool                `json:"deliverable"`
	Reason             string              `json:"reason"`
	SupportedExchanges []string            `json:"supportedExchanges"`
}

// LiqAlertService 청산 근접 / 상승 알림 서비스.
type LiqAlertService struct {
	db     *sql.DB
	logger zerolog.Logger

	// 외부 의존 (생성자가 실제 값으로 채우고 테스트가 교체)
	snapshot       func() (HedgedPositionsResponse, time.Time)
	exchangeUp     func(exchange string) bool // 등록 + 연결 (미등록이면 false)
	now            func() time.Time
	send           func(text string) error
	disabledReason func() error
	closing        func(exchange, symbol string) bool // 이 앱의 청산이 그 선물 키를 건드리는 중·끝난 지 60초 안 (CloseService.ClosingFutures)
	interval       time.Duration
	burstGap       time.Duration // 긴급 반복 전송 간격 (테스트 0)

	// 음성 안내 (liq_voice.go) — 평가는 voice 로 넘기기만 하고 기다리지 않는다
	voice     chan []voiceItem // 평가 1회의 음성 안내 묶음 → 재생 고루틴
	voiceDir  string           // 녹음 폴더 (빈 값 = 홈 폴더 모름 → 음성 끔)
	voiceFlag string           // 켜기·끄기 파일 (liq_alerts.db 옆 voice_alert.json)
	play      func(ctx context.Context, path string) error

	mu        sync.Mutex
	on        map[liqKey]bool
	rise      map[liqKey]float64   // 마지막 발송 상승 레벨 (0 = 없음)
	auto      map[liqKey]int       // liqAutoOn / liqAutoBlocked (없음 = 0)
	blockGone map[liqKey]time.Time // 막힌 키의 첫 빈 스냅샷 시각 (메모리 전용)
	state     map[liqKey]*liqState
	startSent bool
	retryAt   time.Time // Telegram 429 retry_after deadline
	running   bool
	stopCh    chan struct{}
	doneCh    chan struct{}

	// ADL·강제 청산 (Forced) — WS 읽기 루프에서 불리므로 s.mu 대신 자체 잠금 (evaluate 는 s.mu 를 쥔 채 DB 를 쓴다)
	forcedMu   sync.Mutex
	forcedLast map[[3]string]time.Time // 거래소·심볼·종류 → 마지막으로 받은 시각 (60초 중복 제거)
	forced     []struct {              // 보낼 텔레그램 줄 — 전송 성공 commit 에서만 뺀다
		text string
		at   time.Time // 거래소 사건 시각 (zero = 모름)
	}
}

// NewLiqAlertService DB 를 열고 저장된 토글/상승 레벨을 불러온다.
func NewLiqAlertService(dbPath string, posCache *PositionCache, exchangeMgr *ExchangeManager, notifier *notify.TelegramNotifier, closing func(exchange, symbol string) bool, logger zerolog.Logger) (*LiqAlertService, error) {
	db, err := localdb.Open(dbPath)
	if err != nil {
		return nil, fmt.Errorf("liq alert db open: %w", err)
	}
	s := &LiqAlertService{
		db:             db,
		logger:         logger.With().Str("component", "liq_alert").Logger(),
		snapshot:       posCache.Snapshot,
		exchangeUp:     exchangeMgr.IsConnected, // 미등록 거래소는 false (exchange_manager.go IsConnected)
		now:            time.Now,
		send:           notifier.Send,
		disabledReason: notifier.DisabledReason,
		closing:        closing,
		interval:       5 * time.Second,
		burstGap:       time.Second, // Telegram Bots FAQ: 한 채팅에 초당 1건 넘게 보내지 말 것
		on:             make(map[liqKey]bool),
		rise:           make(map[liqKey]float64),
		auto:           make(map[liqKey]int),
		blockGone:      make(map[liqKey]time.Time),
		state:          make(map[liqKey]*liqState),
		forcedLast:     make(map[[3]string]time.Time),
		voice:          make(chan []voiceItem, 256),
		voiceFlag:      filepath.Join(filepath.Dir(dbPath), "voice_alert.json"),
		play: func(ctx context.Context, path string) error {
			cmd := exec.CommandContext(ctx, "/usr/bin/afplay", path)
			cmd.Env = []string{} // 복호화된 API 키를 자식에게 물려주지 않는다 (nil 이면 전부 상속)
			return cmd.Run()
		},
	}
	if home, err := os.UserHomeDir(); err == nil {
		s.voiceDir = filepath.Join(home, "voice-alert", "clips_liq")
	} else {
		s.logger.Warn().Err(err).Msg("홈 폴더 모름 — 음성 안내 끔")
	}
	if err := s.load(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *LiqAlertService) load() error {
	if _, err := s.db.Exec(liqAlertSchema); err != nil {
		return fmt.Errorf("liq alert schema init: %w", err)
	}
	var hasAuto bool // auto 열 이전 DB → 열 추가 (기존 행은 0: 자동 ON 대상)
	if err := s.db.QueryRow(`SELECT COUNT(*) > 0 FROM pragma_table_info('liq_alert_keys') WHERE name = 'auto'`).Scan(&hasAuto); err != nil {
		return fmt.Errorf("liq alert schema check: %w", err)
	}
	if !hasAuto {
		if _, err := s.db.Exec(`ALTER TABLE liq_alert_keys ADD COLUMN auto INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("liq alert schema migrate: %w", err)
		}
	}
	rows, err := s.db.Query(`SELECT exchange, symbol, enabled, rise_level, auto FROM liq_alert_keys`)
	if err != nil {
		return fmt.Errorf("liq alert load: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var k liqKey
		var enabled bool
		var rise float64
		var auto int
		if err := rows.Scan(&k.exchange, &k.symbol, &enabled, &rise, &auto); err != nil {
			return fmt.Errorf("liq alert load: %w", err)
		}
		if enabled {
			s.on[k] = true
		}
		if auto != 0 {
			s.auto[k] = auto
		}
		s.rise[k] = rise
	}
	return rows.Err()
}

// Close DB 닫기 (Stop 이후 호출).
func (s *LiqAlertService) Close() error {
	return s.db.Close()
}

// SetEnabled 키 토글을 저장한다. 미지원 거래소/빈 심볼/저장 실패는 error (메모리 불변).
// 수동 ON 은 자동 OFF 대상에서 빠지고, 수동 OFF 는 포지션이 없어질 때까지 자동 ON 을 막는다.
func (s *LiqAlertService) SetEnabled(exchange, symbol string, enabled bool) error {
	if !slices.Contains(liqAlertExchanges, exchange) || symbol == "" {
		return fmt.Errorf("알림 미지원: %q %q", exchange, symbol)
	}
	auto := liqAutoBlocked
	if enabled {
		auto = 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(`INSERT INTO liq_alert_keys (exchange, symbol, enabled, auto) VALUES (?, ?, ?, ?)
		ON CONFLICT(exchange, symbol) DO UPDATE SET enabled = excluded.enabled, auto = excluded.auto`, exchange, symbol, boolToInt(enabled), auto); err != nil {
		return fmt.Errorf("알림 토글 저장 실패: %w", err)
	}
	k := liqKey{exchange, symbol}
	// 빈 스냅샷 세기는 처음부터: ON 키는 세지 않아 기록이 남을 수 있다. ON 에서 벗어나는 길은 여기 (수동 OFF) 와
	// 자동 OFF 뿐인데, 자동 OFF 는 포지션이 있는 평가에서만 일어나 같은 평가의 gone 이 기록을 지운다.
	delete(s.blockGone, k)
	if enabled {
		if !s.on[k] {
			delete(s.state, k) // 자동 OFF 가 남긴 상태도 버린다 → 현재 단계를 즉시 알림
		}
		s.on[k] = true
		delete(s.auto, k)
	} else {
		s.auto[k] = liqAutoBlocked
		delete(s.on, k)
		delete(s.state, k) // 다시 ON 하면 현재 단계를 즉시 알림
	}
	s.logger.Info().Str("exchange", exchange).Str("symbol", symbol).Bool("enabled", enabled).Msg("알림 토글 변경")
	return nil
}

// Status ON 키별 감시 상태, 전달 가능 여부/사유, 지원 거래소.
func (s *LiqAlertService) Status() LiqAlertStatus {
	st := LiqAlertStatus{Keys: []LiqAlertKeyStatus{}, Deliverable: true, SupportedExchanges: slices.Clone(liqAlertExchanges)}
	if err := s.disabledReason(); err != nil {
		st.Deliverable, st.Reason = false, err.Error()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range s.onKeys() {
		w := liqWatchPending
		if ks := s.state[k]; ks != nil && ks.watch != "" {
			w = ks.watch
		}
		st.Keys = append(st.Keys, LiqAlertKeyStatus{Exchange: k.exchange, Symbol: k.symbol, Watch: w})
	}
	return st
}

// Start 5초 평가 루프 시작 (RuleEngine 과 같은 세대별 stopCh/doneCh).
func (s *LiqAlertService) Start(ctx context.Context) {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return
	}
	stopCh, doneCh := make(chan struct{}), make(chan struct{})
	s.stopCh, s.doneCh, s.running, s.startSent = stopCh, doneCh, true, false
	s.mu.Unlock()

	voiceCtx, stopVoice := context.WithCancel(ctx)
	if s.voiceDir != "" {
		go s.runVoice(voiceCtx)
	}
	go func() {
		defer close(doneCh)
		defer stopVoice() // 음성 재생도 이 세대와 함께 끝낸다
		defer func() {
			s.mu.Lock()
			if s.doneCh == doneCh {
				s.running = false
			}
			s.mu.Unlock()
		}()
		ticker := time.NewTicker(s.interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stopCh:
				return
			case <-ticker.C:
				s.evaluate(stopCh)
			}
		}
	}()
	s.logger.Info().Msg("liq alert started")
}

// Stop 루프 중지. 현재 세대 goroutine 종료를 기다린다 (5초 timeout).
func (s *LiqAlertService) Stop() {
	s.mu.Lock()
	if !s.running {
		s.mu.Unlock()
		return
	}
	stopCh, doneCh := s.stopCh, s.doneCh
	s.running = false
	s.mu.Unlock()

	close(stopCh)
	select {
	case <-doneCh:
		s.logger.Info().Msg("liq alert stopped")
	case <-time.After(5 * time.Second):
		s.logger.Warn().Msg("liq alert stop timeout")
	}
}

// Forced 거래소 private WS 의 ADL ("adl") / 강제 청산 ("liq") — 키 ON 과 무관, 같은 거래소·심볼·종류는 60초에 1번.
// WS 읽기 루프에서 불리므로 막지 않고 DB·s.mu 를 건드리지 않는다. 음성은 바로 넘기고 (텔레그램 전달 가능 여부와 무관),
// 텔레그램 줄은 다음 평가가 보낸다. side = 포지션 방향 (short/long), at = 거래소 사건 시각 (zero = 모름 → 시각 생략).
func (s *LiqAlertService) Forced(exchange, symbol, side, kind string, at time.Time) {
	now, key := s.now(), [3]string{exchange, symbol, kind}
	text, pos := "[ADL 발생] ", "숏"
	if kind == "liq" {
		text = "[강제 청산 발생] "
	}
	if side == "long" {
		pos = "롱"
	}
	text += exchange + " " + symbol + " " + pos
	if !at.IsZero() {
		text += " — " + at.Format("15:04:05")
	}
	s.forcedMu.Lock()
	if now.Sub(s.forcedLast[key]) < time.Minute { // 처음이면 zero 시각 → 한참 전
		s.forcedMu.Unlock()
		return
	}
	s.forcedLast[key] = now
	s.forced = append(s.forced, struct {
		text string
		at   time.Time
	}{text, at})
	s.forcedMu.Unlock()

	select {
	case s.voice <- []voiceItem{{tone: "crit", side: side, coin: voiceCoin(exchange, symbol, false), sentence: kind, plays: 5, lead: voiceSiren}}:
	default:
		s.logger.Warn().Str("exchange", exchange).Str("symbol", symbol).Str("kind", kind).Msg("음성 대기열 가득 — 버림")
	}
}

// evaluate 1회 평가: 상태 판정은 s.mu 하에서, 전송은 잠금 밖에서, 발송 상태는 성공한 분할분만 기록.
// stop 이 닫히면 (세대 Stop) 남은 분할은 보내지 않는다.
func (s *LiqAlertService) evaluate(stop <-chan struct{}) {
	if s.disabledReason() != nil {
		return // 전달 불가 → 평가 생략, 상태 진행 없음 (마스터 ON 시 현재 상태 즉시 발송)
	}
	up := make(map[string]bool, len(liqAlertExchanges)) // ExchangeManager 잠금 대기를 s.mu 밖에서
	for _, ex := range liqAlertExchanges {
		up[ex] = s.exchangeUp(ex)
	}
	now := s.now()
	s.mu.Lock()
	if now.Before(s.retryAt) {
		s.mu.Unlock()
		return
	}
	var items []liqItem
	s.forcedMu.Lock()
	for _, f := range s.forced { // ADL·강제 청산 줄: 키 ON 과 무관, 10분 넘게 묵은 줄은 1회만
		items = append(items, liqItem{f.text, f.at.IsZero() || now.Sub(f.at) <= 10*time.Minute, func() {
			s.forcedMu.Lock()
			if i := slices.Index(s.forced, f); i >= 0 {
				s.forced = slices.Delete(s.forced, i, i+1)
			}
			s.forcedMu.Unlock()
		}})
	}
	s.forcedMu.Unlock()
	snap, refreshed := s.snapshot() // ON 키가 없어도 읽는다 (자동 ON)
	stale := now.Sub(refreshed) > liqStaleAfter
	targets := make(map[liqKey]liqTarget)
	// 안전망: 키별 선물 leg 수량 합 (MatchedSize·sf 현물 leg 제외) 과 처음 본 leg (이름 녹음용)
	total, legOf := map[liqKey]float64{}, map[liqKey]*HedgedPositionLeg{}
	// 급감 음성의 현물 짝: 키별 첫 sf 행·짝 현물 거래소들, 현물 거래소·코인별 현물 합 (sf 현물 leg + 미매칭 현물, 현물 단위)
	sfOf, spotExOf, held := map[liqKey]*HedgedPositionPair{}, map[liqKey][]string{}, map[[2]string]float64{}
	count := func(l *HedgedPositionLeg) {
		k := liqKey{l.Exchange, l.Symbol}
		total[k] += l.Size
		if legOf[k] == nil {
			legOf[k] = l
		}
	}
	for i := range snap.Pairs {
		switch p := &snap.Pairs[i]; {
		case p.PairType == "spot_futures" && p.FuturesLeg != nil:
			count(p.FuturesLeg)
			k := liqKey{p.FuturesLeg.Exchange, p.FuturesLeg.Symbol}
			if targets[k].leg == nil {
				targets[k] = liqTarget{p.Coin, p.FuturesLeg} // 같은 키 여러 행 → 1건
				sfOf[k] = p
			}
			if p.SpotLeg != nil {
				held[[2]string{p.SpotLeg.Exchange, strings.ToUpper(exchange.ResolveCommonCoin(p.SpotLeg.Exchange, p.Coin))}] += p.SpotLeg.Size
				if !slices.Contains(spotExOf[k], p.SpotLeg.Exchange) {
					spotExOf[k] = append(spotExOf[k], p.SpotLeg.Exchange)
				}
			}
		case p.PairType == "futures_futures": // SpotLeg·FuturesLeg 는 LongLeg·ShortLeg 와 같은 leg (position_cache.go) → 한 번씩만
			for _, l := range []*HedgedPositionLeg{p.LongLeg, p.ShortLeg} {
				if l != nil {
					count(l)
				}
			}
		}
	}
	for i := range snap.Unmatched { // 헷지 행이 없는 키만 (부분 매칭 잔여분은 헷지 행과 같은 포지션)
		if u := &snap.Unmatched[i]; u.MarketType == "futures" {
			count(u)
			k := liqKey{u.Exchange, u.Symbol}
			if targets[k].leg == nil {
				name := "미매칭 숏"
				if u.Side == "long" {
					name = "미매칭 롱"
				}
				targets[k] = liqTarget{name, u}
			}
		} else if u.MarketType == "spot" {
			held[[2]string{u.Exchange, strings.ToUpper(exchange.ResolveCommonCoin(u.Exchange, u.Symbol))}] += u.Size
		}
	}
	futFailed, spotFailed := map[string]bool{}, false
	for _, f := range snap.FailedExchanges {
		futFailed[f.Exchange] = futFailed[f.Exchange] || f.Scope == "futures"
		spotFailed = spotFailed || f.Scope == "spot"
	}

	// 자동 ON/OFF (바이낸스·바이빗·비트겟 USDT 무기한): 새 스냅샷·거래소 정상일 때만. 이번 평가에서 바로 판정되게 onKeys 전에
	autoOK := func(k liqKey) bool {
		return !stale && up[k.exchange] && !futFailed[k.exchange] &&
			slices.Contains(liqAutoExchanges, k.exchange) && liqAutoSymbol.MatchString(strings.ToUpper(k.symbol))
	}
	for k, l := range legOf {
		if !autoOK(k) || s.auto[k] == liqAutoBlocked || !validPrice(l.MarkPrice) || !validPrice(l.EntryPrice) {
			continue
		}
		size := math.Abs(total[k])
		markN, entryN := size*l.MarkPrice, size*l.EntryPrice
		// ON: 알림 행 (헷지 sf 선물·미매칭 선물) 이 있는 키만. OFF: 자동으로 켠 키만, 진입가 기준도 미만일 때 (롱이 떨어져 규모가 줄어도 유지)
		// OFF 보류: 안전망 급감 조건 (아래 키 루프와 같은 식) 이거나 [감시 불가] 후속 (복구·종료) 이 남은 평가 → 그 알림이 먼저 나간 뒤 OFF
		on := !s.on[k] && targets[k].leg != nil && markN > liqAutoNotional
		ks, keep := s.state[k], 1-liqNetDropPct/100
		off := s.on[k] && s.auto[k] == liqAutoOn && size > 0 && markN < liqAutoNotional && entryN < liqAutoNotional &&
			(ks == nil || (!ks.downSent && size > keep*ks.size && size > keep*ks.vSize))
		if !on && !off {
			continue
		}
		auto := 0
		if on {
			auto = liqAutoOn
		}
		if _, err := s.db.Exec(`INSERT INTO liq_alert_keys (exchange, symbol, enabled, auto) VALUES (?, ?, ?, ?)
			ON CONFLICT(exchange, symbol) DO UPDATE SET enabled = excluded.enabled, auto = excluded.auto`, k.exchange, k.symbol, boolToInt(on), auto); err != nil {
			s.logger.Error().Err(err).Str("exchange", k.exchange).Str("symbol", k.symbol).Bool("on", on).Msg("알림 자동 변경 저장 실패 — 다음 평가에서 재시도")
			continue
		}
		if on {
			s.on[k], s.auto[k] = true, liqAutoOn
		} else {
			delete(s.on, k)
			delete(s.auto, k)
			if ks != nil { // 단계·음성·상승 상태는 남긴다 (3000 근처를 오가도 다시 켤 때 현재 단계를 또 알리지 않음). 안전망 기준·감시 불가는 새로 시작
				*ks = liqState{tier: ks.tier, since: ks.since, beyond: ks.beyond, watch: ks.watch,
					vTier: ks.vTier, vSince: ks.vSince, vBeyond: ks.vBeyond, vRise: ks.vRise}
			}
		}
		s.logger.Info().Str("exchange", k.exchange).Str("symbol", k.symbol).Bool("on", on).Float64("markNotional", markN).Float64("entryNotional", entryN).Msg("알림 자동 변경 (포지션 규모)")
	}
	// 포지션 없음 확인: 새 정상 스냅샷 2번 연속 선물 포지션 없음 (사라짐 goneTicks 와 같은 규칙). 같은 스냅샷은 두 번 세지 않는다.
	// 아래 두 루프는 같은 키를 다루지 않는다: 상태가 남은 OFF 키는 자동 OFF (auto 0) 뿐이고, 막힌 키는 수동 OFF 가 상태를 지웠다.
	gone := func(k liqKey) bool {
		if !autoOK(k) {
			return false
		}
		switch at, seen := s.blockGone[k]; {
		case total[k] != 0:
			delete(s.blockGone, k)
		case !seen:
			s.blockGone[k] = refreshed // 첫 빈 스냅샷
		case refreshed.After(at):
			return true
		}
		return false
	}
	for k := range s.state { // 자동 OFF 키의 남긴 단계 상태: 포지션이 없어지면 버린다 → 같은 심볼 새 포지션은 단계를 처음부터 알림
		if !s.on[k] && gone(k) {
			delete(s.state, k)
			delete(s.blockGone, k)
			s.logger.Info().Str("exchange", k.exchange).Str("symbol", k.symbol).Msg("자동 OFF 키 단계 상태 정리 (포지션 없음)")
		}
	}
	for k, a := range s.auto { // 수동 OFF 막음 해제 → 다음 새 포지션은 다시 자동 ON
		if a != liqAutoBlocked || !gone(k) {
			continue
		}
		if _, err := s.db.Exec(`UPDATE liq_alert_keys SET auto = 0 WHERE exchange = ? AND symbol = ?`, k.exchange, k.symbol); err != nil {
			s.logger.Error().Err(err).Str("exchange", k.exchange).Str("symbol", k.symbol).Msg("자동 ON 막음 해제 저장 실패 — 다음 평가에서 재시도")
			continue
		}
		delete(s.auto, k)
		delete(s.blockGone, k)
		s.logger.Info().Str("exchange", k.exchange).Str("symbol", k.symbol).Msg("자동 ON 막음 해제 (포지션 없음)")
	}
	if len(s.on) == 0 && len(items) == 0 {
		s.mu.Unlock()
		return
	}

	var voice []voiceItem
	keys := s.onKeys()
	for _, k := range keys {
		ks := s.state[k]
		if ks == nil {
			ks = &liqState{tier: -1, vTier: -1, vRise: s.rise[k]}
			s.state[k] = ks
		}
		t := targets[k]
		down := stale || (t.leg == nil && (!up[k.exchange] || futFailed[k.exchange] || spotFailed))
		switch {
		case down:
			s.setWatch(k, ks, liqWatchDown) // 감시 불가: 단계 상태 유지
			if ks.downSince.IsZero() {
				ks.downSince = now
			}
			if !ks.downSent && now.Sub(ks.downSince) >= liqDownAlertAfter {
				items = append(items, liqItem{fmt.Sprintf("[감시 불가] %s %s — 60초 넘게 포지션 확인 불가 (단계 상태 유지)", k.exchange, k.symbol), false,
					func() { ks.downSent = true }})
			}
		case t.leg == nil:
			s.setWatch(k, ks, liqWatchGone) // 진짜 사라짐: 메모리 상태 정리 (안전망 기준만 남김), 토글 유지
			reset := func() {
				*ks = liqState{tier: -1, watch: liqWatchGone, vTier: -1, vRise: s.rise[k],
					size: ks.size, vSize: ks.vSize, vSpot: ks.vSpot, vSpotEx: ks.vSpotEx, vSpotAt: ks.vSpotAt, vCutAt: ks.vCutAt,
					side: ks.side, coin: ks.coin, goneTicks: ks.goneTicks, goneAt: ks.goneAt, goneSpoken: ks.goneSpoken}
			}
			if ks.downSent { // D9: 감시 불가를 보냈으면 종료 1건 발송 후 정리
				items = append(items, liqItem{fmt.Sprintf("[감시 종료 (포지션 없음)] %s %s", k.exchange, k.symbol), false, reset})
			} else {
				reset()
			}
		default:
			if ks.downSent {
				items = append(items, liqItem{fmt.Sprintf("[감시 복구] %s %s — 감시 재개", k.exchange, k.symbol), false,
					func() { ks.downSince, ks.downSent = time.Time{}, false }})
			} else {
				ks.downSince = time.Time{}
			}
			li, vi := s.judge(k, ks, t, refreshed, now)
			items, voice = append(items, li...), append(voice, vi...)
		}
		if down {
			continue // 감시 불가·오래된 스냅샷: 안전망 기준 유지
		}

		// 안전망 (AC-4..6): 선물 총수량이 새 스냅샷 2번 연속 0 (사라짐) 이거나 직전 기준보다 20% 이상 줄면 (급감) 1번.
		// 음성 기준 (vSize, goneSpoken) 은 바로, 텔레그램 기준 (size) 과 사라짐 정리는 전송 성공 commit 에서.
		tot, keep := total[k], 1-liqNetDropPct/100
		if tot == 0 && (ks.size > 0 || ks.vSize > 0) && refreshed.After(ks.goneAt) {
			ks.goneTicks, ks.goneAt = ks.goneTicks+1, refreshed
		}
		vanish, quiet := tot == 0 && ks.goneTicks >= 2, false
		if vanish || (tot > 0 && (tot <= keep*ks.size || tot <= keep*ks.vSize)) {
			quiet = s.closing(k.exchange, k.symbol) // 이 앱의 청산 중·끝난 지 60초 안
			s.forcedMu.Lock()
			for _, kind := range []string{"adl", "liq"} { // 같은 키의 ADL·강제 청산을 60초 안에 이미 울림
				quiet = quiet || now.Sub(s.forcedLast[[3]string{k.exchange, k.symbol, kind}]) < time.Minute
			}
			s.forcedMu.Unlock()
		}
		spot, ex, factor := 0.0, "", 1.0 // 이 키 짝 현물 거래소들의 지금 그 코인 현물 합 (짝 없음·현물 조회 실패 = 0, 목록 "")
		if p := sfOf[k]; p != nil && p.SpotLeg != nil && !spotFailed {
			slices.Sort(spotExOf[k])
			ex = strings.Join(spotExOf[k], ",")
			coin := strings.ToUpper(exchange.ResolveCommonCoin(p.SpotLeg.Exchange, p.Coin)) // held 키와 같은 공통 코드 (빗썸 MEME·업비트 MEME2 → MEME), 첫 행 코인과 무관
			for _, e := range spotExOf[k] {
				spot += held[[2]string{e, coin}]
			}
			if f := p.FuturesLeg.PriceScaleFactor; f != 0 {
				factor = f
			}
		}
		// 다음 현물 기준: 선물 기준 바뀜·처음·0·짝 거래소 바뀜·2분 지남이면 다시 잡고, 같은 값이면 시각만, 늘거나 줄면 옛 값 유지
		nextSpot, nextEx, nextAt := ks.vSpot, ks.vSpotEx, ks.vSpotAt
		switch {
		case tot != ks.vSize || ks.vSpotAt.IsZero() || ks.vSpot == 0 || ex != ks.vSpotEx || refreshed.Sub(ks.vSpotAt) > 2*time.Minute:
			nextSpot, nextEx, nextAt = spot, ex, refreshed
		case spot == ks.vSpot:
			nextAt = refreshed
		}
		switch {
		case quiet: // 소리 없이 기준만 따라간다
			ks.size, ks.vSize, ks.goneTicks, ks.goneAt, ks.goneSpoken = tot, tot, 0, time.Time{}, false
			ks.vSpot, ks.vSpotEx, ks.vSpotAt = nextSpot, nextEx, nextAt
		case vanish:
			if !ks.goneSpoken && ks.vSize > 0 {
				ks.goneSpoken, ks.vSize = true, 0 // 말했으면 음성 기준은 바로 0 — 텔레그램 재시도 중 더 작게 다시 열어도 "급감"으로 말하지 않는다
				voice = append(voice, voiceItem{tone: "crit", side: ks.side, coin: ks.coin, sentence: "gone", plays: 2, lead: voiceSiren})
			}
			if ks.size > 0 {
				items = append(items, liqItem{fmt.Sprintf("[포지션 사라짐] %s %s — 직전 수량 %s", k.exchange, k.symbol, fmtPrice(ks.size)), false,
					func() { ks.size, ks.vSize, ks.goneTicks, ks.goneAt, ks.goneSpoken = 0, 0, 0, time.Time{}, false }})
			}
		case tot > 0:
			if tot <= keep*ks.vSize { // 음성만: 현물 짝도 선물 감소의 80% 이상 같이 줄면 생략, 말하면 10분에 1번
				skip := ""
				switch {
				case ex != "" && ex == ks.vSpotEx && ks.vSpot > 0 && refreshed.Sub(ks.vSpotAt) <= 2*time.Minute && ks.vSpot-spot >= 0.8*(ks.vSize-tot)*factor: // 짝 없음·현물 조회 실패·짝 거래소 바뀜 → 말한다
					skip = "현물 짝도 같이 줄어듦"
				case now.Sub(ks.vCutAt) < 10*time.Minute:
					skip = "10분 안 반복"
				default:
					ks.vCutAt = now
					voice = append(voice, voiceItem{tone: "crit", side: ks.side, coin: ks.coin, sentence: "cut", plays: 2, lead: voiceSiren})
				}
				ev := s.logger.Info().Str("exchange", k.exchange).Str("symbol", k.symbol).Float64("vSize", ks.vSize).Float64("tot", tot)
				if skip != "" {
					ev.Str("reason", skip).Msg("급감 음성 생략")
				} else {
					ev.Msg("급감 음성 넘김")
				}
			}
			if before := ks.size; tot <= keep*before {
				items = append(items, liqItem{fmt.Sprintf("[포지션 급감] %s %s — %s → %s (-%.0f%%)", k.exchange, k.symbol, fmtPrice(before), fmtPrice(tot), (before-tot)/before*100), false,
					func() { ks.size = tot }})
			} else {
				ks.size = tot // 첫 관찰·증가·작은 감소
			}
			ks.vSize, ks.goneTicks, ks.goneAt, ks.goneSpoken = tot, 0, time.Time{}, false
			ks.vSpot, ks.vSpotEx, ks.vSpotAt = nextSpot, nextEx, nextAt
		}
		if l := legOf[k]; l != nil { // 다음 안내의 이름 — 이번 안내는 저장된 값으로 말했다
			ks.side, ks.coin = "short", voiceCoin(k.exchange, k.symbol, l.TradFi)
			if l.Side == "long" {
				ks.side = "long"
			}
		}
	}
	if !s.startSent && len(keys) > 0 { // 키 없이 ADL·강제 청산 줄만 보낼 때는 시작 메시지를 첫 키까지 아낀다
		lines := []string{fmt.Sprintf("모니터링 시작 (ON %d개)", len(keys))}
		for _, k := range keys {
			line := "- " + k.exchange + " " + k.symbol
			if w := s.state[k].watch; w != liqWatchOK {
				line += " (" + w + ")"
			}
			lines = append(lines, line)
		}
		items = append([]liqItem{{strings.Join(lines, "\n"), false, func() { s.startSent = true }}}, items...)
	}
	s.mu.Unlock()

	if len(voice) > 0 { // 전송 전에 넘긴다 — 첫 전송 실패·429·긴급 반복이 음성을 버리거나 늦추지 않게. 막지 않음
		select {
		case s.voice <- voice:
		default:
			s.logger.Warn().Int("items", len(voice)).Msg("음성 대기열 가득 — 버림")
		}
	}

	for len(items) > 0 {
		select {
		case <-stop:
			return
		default:
		}
		n, text := 1, items[0].text
		for n < len(items) && utf8.RuneCountInString(text+liqSep+items[n].text+liqSep+liqFooter) <= telegramMaxChars {
			text += liqSep + items[n].text
			n++
		}
		copies := 1
		if slices.ContainsFunc(items[:n], func(it liqItem) bool { return it.urgent }) {
			copies = liqUrgentCopies
		}
		for c := 1; c <= copies; c++ {
			if c > 1 {
				select {
				case <-stop:
					return
				case <-time.After(s.burstGap):
				}
			}
			if err := s.send(text + liqSep + liqFooter); err != nil {
				var apiErr *notify.APIError
				if errors.As(err, &apiErr) && apiErr.RetryAfter > 0 {
					s.mu.Lock()
					s.retryAt = s.now().Add(apiErr.RetryAfter)
					s.mu.Unlock()
				}
				msg, pending := "알림 전송 실패 — 다음 평가에서 재시도", len(items)
				if c > 1 { // 첫 전송은 성공 → 이 메시지 항목은 발송 처리됨, 남은 반복만 생략
					msg, pending = fmt.Sprintf("긴급 반복 %d/%d번째 전송 실패 — 남은 반복 생략, 미발송 항목은 다음 평가에서 재시도", c, copies), len(items)-n
				}
				s.logger.Warn().Err(err).Int("copy", c).Int("pending", pending).Msg(msg)
				return
			}
			if c == 1 {
				s.mu.Lock()
				for _, it := range items[:n] {
					it.commit()
				}
				s.mu.Unlock()
			}
		}
		items = items[n:]
	}
}

// judge 감시 가능한 키 1개의 청산 근접/불리한 변동 (숏 상승, 롱 하락) 판정. 발송 없는 변화(얕은 이동, 재무장)는 즉시 반영.
// 음성 안내는 따로 돌려주고 음성 상태는 바로 진행한다 (전송 성공과 무관 — commit 을 거치지 않음).
func (s *LiqAlertService) judge(k liqKey, ks *liqState, tg liqTarget, snapAt, now time.Time) ([]liqItem, []voiceItem) {
	leg := tg.leg
	dir := liqDir(leg)
	mark, entry, lp := leg.MarkPrice, leg.EntryPrice, leg.LiquidationPrice
	liqOK := lp != nil && validPrice(*lp) // D8: mark 가 청산가에 닿거나 넘으면 거리 ≤ 0 → 최심 단계
	switch {
	case !validPrice(mark) || !validPrice(entry) || (lp != nil && !liqOK):
		if ks.watch != liqWatchBad {
			s.logger.Warn().Str("exchange", k.exchange).Str("symbol", k.symbol).Float64("mark", mark).Float64("entry", entry).
				Interface("liq", lp).Msg("불량 입력 — 해당 판정 건너뜀")
		}
		s.setWatch(k, ks, liqWatchBad)
	case lp == nil:
		s.setWatch(k, ks, liqWatchNoLiq)
	default:
		s.setWatch(k, ks, liqWatchOK)
	}
	if !validPrice(mark) {
		return nil, nil
	}

	var items []liqItem
	var voice []voiceItem
	if liqOK {
		d := dir * (*lp - mark) / mark * 100
		raw := -1
		for i, t := range liqTiers {
			if d <= t.pct {
				raw = i
			}
		}
		cur := ks.tier
		switch {
		case raw < cur && d > liqTiers[cur].pct+liqTierExitPct:
			ks.tier, ks.since, ks.beyond = raw, now, false // 얕은 단계로 이동: 발송 없음, 새 단계 주기는 지금부터
		// 진입, 체류 반복, 또는 최심 단계 체류 중 청산가 도달/초과 (P5e: 반복을 기다리지 않고 즉시, 주기는 그 발송부터)
		case raw > cur || (d <= 0 && !ks.beyond) || (cur >= 0 && liqTiers[cur].repeat > 0 && now.Sub(ks.since) >= liqTiers[cur].repeat):
			t := max(raw, cur) // 더 깊은 단계 진입이면 raw, 체류 반복이면 cur
			next := "없음"
			if r := liqTiers[t].repeat; r > 0 {
				next = now.Add(r).Format("15:04:05")
			}
			head := fmt.Sprintf("[청산 근접 ≤%.0f%%]", liqTiers[t].pct)
			if d <= 0 {
				head = "[추정 청산가 도달/초과]" // D8: 미리보기(첫 줄)에서 ≤5% 와 구분
			}
			items = append(items, liqItem{liqLine(head, tg, snapAt, next), liqTiers[t].pct <= liqUrgentTierPct,
				func() { ks.tier, ks.since, ks.beyond = t, now, d <= 0 }})
		}

		// 음성: 같은 규칙 (진입·도달/초과·체류 반복, +2%p 이탈, 얕은 이동 시 주기 재시작) 을 음성 단계와 자체 필드로
		vraw := -1
		for i, t := range voiceTiers {
			if d <= t.pct {
				vraw = i
			}
		}
		vcur := ks.vTier
		switch {
		case vraw < vcur && d > voiceTiers[vcur].pct+liqTierExitPct:
			ks.vTier, ks.vSince, ks.vBeyond = vraw, now, false
		case vraw > vcur || (d <= 0 && !ks.vBeyond) || (vcur >= 0 && voiceTiers[vcur].repeat > 0 && now.Sub(ks.vSince) >= voiceTiers[vcur].repeat):
			t := max(vraw, vcur)
			ks.vTier, ks.vSince, ks.vBeyond = t, now, d <= 0
			vt := voiceTiers[t]
			v := voiceItem{tone: vt.tone, sentence: fmt.Sprintf("tier_%.0f", vt.pct), plays: vt.plays, lead: vt.lead, depth: t}
			if d <= 0 {
				v.sentence, v.plays, v.lead = "tier_0", 10, voiceSiren
			}
			voice = append(voice, v)
		}
	}
	if validPrice(entry) {
		rise := dir * (mark - entry) / entry * 100 // 불리한 방향 변동 (숏 상승, 롱 하락)
		sent, keep, vkeep, hit := s.rise[k], 0.0, 0.0, 0.0
		for _, lv := range riseLevels {
			if lv <= sent && rise >= lv-riseRearmPct {
				keep = lv
			}
			if lv <= ks.vRise && rise >= lv-riseRearmPct {
				vkeep = lv // 음성 자체 레벨의 재무장
			}
			if rise >= lv {
				hit = lv
			}
		}
		if keep != sent {
			s.saveRise(k, keep) // 재무장 (발송 없음)
		}
		if hit > keep {
			head := fmt.Sprintf("[상승 +%.0f%%]", hit)
			if dir < 0 {
				head = fmt.Sprintf("[하락 -%.0f%%]", hit)
			}
			items = append(items, liqItem{liqLine(head, tg, snapAt, "없음"), true,
				func() { s.saveRise(k, hit) }})
		}
		ks.vRise = vkeep
		if hit > vkeep {
			ks.vRise = hit
			sentence := fmt.Sprintf("rise_%.0f", hit)
			if dir < 0 {
				sentence = fmt.Sprintf("fall_%.0f", hit)
			}
			voice = append(voice, voiceItem{tone: "crit", sentence: sentence, plays: 3, lead: voiceBeep}) // OD-1: 비프 + 3회
		}
	}
	if len(voice) > 0 {
		side, coin := "short", voiceCoin(leg.Exchange, leg.Symbol, leg.TradFi)
		if dir < 0 {
			side = "long"
		}
		for i := range voice {
			voice[i].side, voice[i].coin = side, coin
		}
	}
	return items, voice
}

// voiceCoin 이름 녹음의 코인 (judge, Forced): matchPairs 와 같은 순서 (TradFi 예외는 정규화 전 코인으로 확인).
// 파일 경로에 쓰이므로 글자·숫자만, 아니면 "" (이름 없는 녹음).
func voiceCoin(ex, symbol string, tradFi bool) string {
	coin := extractCoin(symbol)
	if tradFi && !tradFiExempt[coin] {
		return "" // TradFi 는 같은 티커 암호화폐 이름으로 말하지 않는다
	}
	if exchange.ResolveFuturesSymbol(ex, coin) != coin {
		return "" // 레지스트리가 이 거래소에서 다른 계약으로 바꾸는 코인 (Gate AI_USDT ≠ Gensyn) — matchPairs remapped 와 같다
	}
	coin, _ = normalize1000x(coin)
	if strings.ContainsFunc(coin, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		return ""
	}
	return coin
}

func (s *LiqAlertService) saveRise(k liqKey, level float64) {
	s.rise[k] = level
	if _, err := s.db.Exec(`UPDATE liq_alert_keys SET rise_level = ? WHERE exchange = ? AND symbol = ?`, level, k.exchange, k.symbol); err != nil {
		s.logger.Error().Err(err).Str("exchange", k.exchange).Str("symbol", k.symbol).Msg("상승 레벨 저장 실패 — 재시작 후 1회 중복 가능")
	}
}

func (s *LiqAlertService) setWatch(k liqKey, ks *liqState, w string) {
	if ks.watch != w {
		s.logger.Info().Str("exchange", k.exchange).Str("symbol", k.symbol).Str("from", ks.watch).Str("to", w).Msg("감시 상태 변경")
		ks.watch = w
	}
}

func (s *LiqAlertService) onKeys() []liqKey {
	keys := make([]liqKey, 0, len(s.on))
	for k := range s.on {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b liqKey) int {
		return cmp.Or(cmp.Compare(a.exchange, b.exchange), cmp.Compare(a.symbol, b.symbol))
	})
	return keys
}

// liqLine 알림 1줄 (AC-9). 가격은 표와 같은 단위 (÷ PriceScaleFactor), 거리/상승 % 는 factor 무관.
func liqLine(head string, tg liqTarget, snapAt time.Time, next string) string {
	leg := tg.leg
	f := leg.PriceScaleFactor
	if !validPrice(f) {
		f = 1
	}
	liq, dist, rise := "없음", "-", "-"
	if lp := leg.LiquidationPrice; lp != nil {
		liq = fmtPrice(*lp / f)
		if d := liqDir(leg) * (*lp - leg.MarkPrice); validPrice(*lp) && d > 0 {
			dist = fmt.Sprintf("%.2f%%", d/leg.MarkPrice*100)
		} else if validPrice(*lp) {
			dist = "≤0%, 추정 청산가 도달/초과"
		}
	}
	if validPrice(leg.EntryPrice) {
		rise = fmt.Sprintf("%+.2f%%", (leg.MarkPrice-leg.EntryPrice)/leg.EntryPrice*100)
	}
	return fmt.Sprintf("%s %s\n%s %s\nmark %s / 청산가 %s (청산까지 %s)\n진입가 %s (진입가 대비 %s) / 레버리지 %dx\n스냅샷 %s / 다음 반복 %s",
		head, tg.name, leg.Exchange, leg.Symbol, fmtPrice(leg.MarkPrice/f), liq, dist, fmtPrice(leg.EntryPrice/f), rise,
		leg.Leverage, snapAt.Format("15:04:05"), next)
}

// liqDir 위험 방향: 숏은 가격 상승 (+1), 롱은 하락 (-1).
func liqDir(leg *HedgedPositionLeg) float64 {
	if leg.Side == "long" {
		return -1
	}
	return 1
}

func validPrice(v float64) bool { return v > 0 && !math.IsInf(v, 0) }

// fmtPrice 유효숫자 8자리. 거래소 앱 가격과 대조하도록 텔레그램 메시지는 8자리를 유지한다 (프론트 표 표시 자릿수와는 별개).
func fmtPrice(v float64) string {
	if !validPrice(v) {
		return "-"
	}
	s := strconv.FormatFloat(v, 'f', max(0, 7-int(math.Floor(math.Log10(v)))), 64)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	return s
}
