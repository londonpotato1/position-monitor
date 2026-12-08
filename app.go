// Package main - Wails 앱 바인딩 (Position Manager)
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/londonpotato1/position-monitor/internal/config"
	"github.com/londonpotato1/position-monitor/internal/exchange"
	"github.com/londonpotato1/position-monitor/internal/exchange/binance"
	"github.com/londonpotato1/position-monitor/internal/exchange/bitget"
	"github.com/londonpotato1/position-monitor/internal/exchange/bithumb"
	"github.com/londonpotato1/position-monitor/internal/exchange/bybit"
	"github.com/londonpotato1/position-monitor/internal/exchange/gate"
	"github.com/londonpotato1/position-monitor/internal/exchange/okx"
	"github.com/londonpotato1/position-monitor/internal/exchange/upbit"
	"github.com/londonpotato1/position-monitor/internal/gap"
	"github.com/londonpotato1/position-monitor/internal/notify"
	"github.com/londonpotato1/position-monitor/internal/services"
	"github.com/londonpotato1/position-monitor/pkg/logger"

	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// App struct
type App struct {
	ctx          context.Context
	cfg          *config.Config
	cfgMu        sync.Mutex // #S2 fix: cfg 동시 수정/저장 race 방지
	logger       *logger.Logger
	exchangeMgr  *services.ExchangeManager
	posCache     *services.PositionCache
	closeSvc     *services.CloseService
	historySvc   *services.HistoryService
	ruleEngine   *services.RuleEngine
	liqAlertSvc  *services.LiqAlertService
	portfolioSvc *services.PortfolioService
	snapshotSvc  *services.SnapshotService
	btcPriceSvc  *services.BTCPriceService
	exportSvc    *services.ExportService
	gsheetsSvc   *services.GoogleSheetsService
	notifier     *notify.TelegramNotifier

	// Wave G1 Phase 1: WS 가격 스트림 + 환율 + 갭 계산 인프라
	// Phase 2 에서 rateManager.AddSource(...) + wsManager.RegisterClient(...) 호출 후 Start.
	wsManager   *gap.Manager
	rateManager *gap.ExchangeRateManager
	gapCalc     *gap.GapCalculator

	// Wave G2: 분할청산 작업 등록/상태/제어
	taskManager *services.TaskManager

	// 현물-선물 갭 감지 (arbitrage.enabled 일 때만 non-nil)
	arbScanner *services.ArbitrageScanner
}

// NewApp creates a new App application struct
func NewApp() *App {
	return &App{}
}

// resolveDataPath data/ 상대경로를 실행파일 기준으로 절대경로로 변환
// macOS .app 번들 실행 시 CWD=/ 이므로 상대경로가 동작하지 않음
// 탐색 순서: 이미 존재하는 파일 우선 → 실행파일 기준 경로로 생성
func resolveDataPath(rel string) string {
	if filepath.IsAbs(rel) {
		return rel
	}
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		// 후보 목록: 실행파일 위치에서 상위로 올라가며 기존 파일 탐색
		candidates := []string{
			// wails dev / go run: 현재 디렉터리
			rel,
			// 실행파일과 같은 디렉터리
			filepath.Join(exeDir, rel),
			// .app/Contents/MacOS/ → build/bin/
			filepath.Join(exeDir, "..", "..", "..", rel),
			// .app/Contents/MacOS/ → 프로젝트 루트 (data/ 위치)
			filepath.Join(exeDir, "..", "..", "..", "..", "..", rel),
		}
		for _, c := range candidates {
			if _, err := os.Stat(c); err == nil {
				if abs, err := filepath.Abs(c); err == nil {
					return abs
				}
			}
		}
		// 기존 파일 없음 → 프로젝트 루트 기준으로 생성
		// .app/Contents/MacOS/ 기준 5단계 상위 = 프로젝트 루트
		projectRoot := filepath.Join(exeDir, "..", "..", "..", "..", "..")
		if abs, err := filepath.Abs(filepath.Join(projectRoot, rel)); err == nil {
			return abs
		}
		// fallback: 실행파일 기준
		if abs, err := filepath.Abs(filepath.Join(exeDir, rel)); err == nil {
			return abs
		}
	}
	return rel
}

// startup is called when the app starts
func (a *App) startup(ctx context.Context) {
	a.ctx = ctx

	// config 로드 — 보안 위반(평문 키) 또는 설정 파일 손상 시 즉시 crash.
	// 에러를 삼키고 DefaultConfig 로 fallback 하면 키 없이 봇이 동작하는 사고 발생.
	cfg, err := config.LoadConfig("config.yaml")
	if err != nil {
		panic(fmt.Sprintf("config load failed: %v", err))
	}
	a.cfg = cfg

	// logger 초기화 — 파일 경로는 data/ 와 같은 기준으로 해석 (빈 값 = 콘솔만)
	logFile := cfg.Logging.File
	if logFile != "" {
		logFile = resolveDataPath(logFile)
	}
	if err := logger.Init(cfg.Logging.Level, logFile); err != nil {
		fmt.Fprintf(os.Stderr, "logger init failed: %v\n", err)
	}
	a.logger = logger.NewLogger("app")

	a.logger.Info("Position Manager started")
	a.logger.Info("enabled exchanges", "count", len(cfg.GetEnabledExchanges()))

	// ExchangeManager 초기화
	zlog := logger.ZeroLogger()
	a.exchangeMgr = services.NewExchangeManager(zlog)
	if err := a.exchangeMgr.Initialize(ctx, cfg); err != nil {
		a.logger.Error("exchange manager init failed", "error", err)
	}

	// 잔고 갱신 루프 시작
	a.exchangeMgr.StartBalanceRefreshLoop(ctx, 1*time.Minute)

	// PositionCache 초기화 (헷지 포지션 쌍 조회)
	a.posCache = services.NewPositionCache(a.exchangeMgr, 5*time.Second, zlog)
	go a.posCache.StartAutoRefresh(a.ctx)

	// Bithumb private WS 잔고 스트림 (myAsset) — 잔고 변경 즉시 캐시 갱신
	if bhEx, ok := a.exchangeMgr.GetDomesticExchange("bithumb"); ok {
		if bhAdapter, ok := bhEx.(*bithumb.Adapter); ok {
			bhAdapter.StartAssetStream(ctx, func(_ map[string]*exchange.Balance) {
				a.posCache.TriggerRefresh(ctx, "bithumb")
			})
		}
	}

	// Upbit private WS 잔고 스트림 (myAsset) — 실시간 잔고 변경 즉시 캐시 갱신
	if upEx, ok := a.exchangeMgr.GetDomesticExchange("upbit"); ok {
		if upAdapter, ok := upEx.(*upbit.Adapter); ok {
			upAdapter.StartAssetStream(ctx, func(_ map[string]*exchange.Balance) {
				a.posCache.TriggerRefresh(ctx, "upbit")
			})
		}
	}

	// OKX V5 Private WS — account + positions(SWAP) 이벤트 수신 시 즉시 캐시 갱신
	if okEx, ok := a.exchangeMgr.GetOverseasExchange("okx"); ok {
		if okAdapter, ok := okEx.(*okx.Adapter); ok {
			okAdapter.StartPrivateWS(ctx, func() {
				a.posCache.TriggerRefresh(ctx, "okx")
			})
		}
	}

	// CloseService 초기화 (청산/분할 로직)
	a.closeSvc = services.NewCloseService(a.exchangeMgr, zlog)
	a.closeSvc.SetEventCallback(func(eventType string, data interface{}) {
		wailsRuntime.EventsEmit(a.ctx, eventType, data)
	})
	walkCfg := services.CloseWalkConfig{
		Enabled:                 a.cfg.CloseWalk.Enabled,
		AbsorptionRate:          a.cfg.CloseWalk.AbsorptionRate,
		ImmediateSlippageCapPct: a.cfg.CloseWalk.ImmediateSlippageCapPct,
		StaleThresholdMs:        a.cfg.CloseWalk.StaleThresholdMs,
	}
	a.closeSvc.SetCloseWalkProvider(nil, nil, walkCfg)

	// HistoryService 초기화 (청산 히스토리 SQLite)
	historySvc, err := services.NewHistoryService(resolveDataPath("data/history.db"), zlog)
	if err != nil {
		a.logger.Error("history service init failed", "error", err)
	} else {
		a.historySvc = historySvc
		a.closeSvc.SetHistoryService(historySvc)
	}

	// PortfolioService 초기화 (포트폴리오 대시보드)
	portfolioSvc, err := services.NewPortfolioService(a.exchangeMgr, a.posCache, resolveDataPath("data/history.db"), zlog)
	if err != nil {
		a.logger.Error("portfolio service init failed", "error", err)
	} else {
		a.portfolioSvc = portfolioSvc
		a.portfolioSvc.StartDailySnapshot(ctx)
	}

	// SnapshotService 초기화 (5분 간격 잔고 스냅샷)
	if a.portfolioSvc != nil {
		snapshotSvc, err := services.NewSnapshotService(a.portfolioSvc, resolveDataPath("data/snapshots.db"), zlog)
		if err != nil {
			a.logger.Error("snapshot service init failed", "error", err)
		} else {
			a.snapshotSvc = snapshotSvc
			go a.snapshotSvc.Start5MinLoop(ctx)
		}
	}

	// RuleEngine 초기화 (자동 청산 규칙)
	ruleEngine, err := services.NewRuleEngine(resolveDataPath("data/rules.db"), a.posCache, a.closeSvc, a.exchangeMgr, zlog)
	if err != nil {
		a.logger.Error("rule engine init failed", "error", err)
	} else {
		a.ruleEngine = ruleEngine
		a.ruleEngine.Start(ctx)
	}

	// BTCPriceService 초기화
	a.btcPriceSvc = services.NewBTCPriceService(zlog)

	// ExportService 초기화 (엑셀 내보내기)
	if a.portfolioSvc != nil {
		a.exportSvc = services.NewExportService(a.portfolioSvc, a.snapshotSvc, zlog)
	}

	// GoogleSheetsService 초기화
	a.gsheetsSvc = services.NewGoogleSheetsService(cfg.GoogleSheets, zlog)

	// TelegramNotifier 초기화 — 마스터 스위치를 시작 시점부터 반영 (생성자가 실효 상태/사유를 로그)
	a.notifier = notify.NewTelegramNotifier(cfg.Telegram.BotToken, cfg.Telegram.ChatID, cfg.Telegram.Enabled, zlog)

	// 텔레그램 명령 수신 (/hedge → 헷지 목록 + 코인별 상세). 설정된 chat_id 에서 온 입력만 처리
	hedgeBot := services.NewHedgeBotHandler(a.posCache)
	arbBot := services.NewArbitrageBotHandler(func() *services.ArbitrageScanner { return a.arbScanner }) // /arb → 차익 갭 현황
	a.notifier.SetBotCommands(ctx, services.BotCommandMenu)
	a.notifier.StartBot(ctx, func(input string) notify.BotReply {
		if r := arbBot(input); r.HTML != "" {
			return r
		}
		return hedgeBot(input)
	})

	// CloseService 에 notifier + config 주입 (rollback 알림 + 병렬 파라미터용)
	if a.closeSvc != nil {
		a.closeSvc.SetNotifier(a.notifier)
		a.closeSvc.SetConfig(cfg)
	}

	// LiqAlertService 초기화 (ON 토글된 헷지 선물 숏의 청산 근접/상승 알림) — notifier·posCache·exchangeMgr 준비 후
	liqAlertSvc, err := services.NewLiqAlertService(resolveDataPath("data/liq_alerts.db"), a.posCache, a.exchangeMgr, a.notifier, a.closeSvc.ClosingFutures, zlog)
	if err != nil {
		a.logger.Error("liq alert service init failed", "error", err)
	} else {
		a.liqAlertSvc = liqAlertSvc
		a.liqAlertSvc.Start(ctx)
	}

	// Binance·Bybit private 스트림은 LiqAlertService 다음에 시작 — ADL·강제 청산을 바로 알림으로 (서비스 실패 시 liqAlertSvc nil → 로그만)
	// Binance User Data Stream — ACCOUNT_UPDATE 실시간 수신 (선물 포지션/잔고 변경 즉시 캐시 갱신)
	if bnEx, ok := a.exchangeMgr.GetOverseasExchange("binance"); ok {
		if bnAdapter, ok := bnEx.(*binance.Adapter); ok {
			bnAdapter.StartUserStream(ctx, func() {
				a.posCache.TriggerRefresh(ctx, "binance")
			}, func(symbol, side, kind string, at time.Time) {
				a.logger.Warn("forced close event", "exchange", "binance", "symbol", symbol, "side", side, "kind", kind, "at", at)
				if liqAlertSvc != nil {
					liqAlertSvc.Forced("binance", symbol, side, kind, at)
				}
			})
		}
	}

	// Bybit V5 Private WS — wallet + position 이벤트 실시간 수신 → 캐시 갱신
	if byEx, ok := a.exchangeMgr.GetOverseasExchange("bybit"); ok {
		if byAdapter, ok := byEx.(*bybit.Adapter); ok {
			byAdapter.StartPrivateWS(ctx, func() {
				a.posCache.TriggerRefresh(ctx, "bybit")
			}, func(symbol, side, kind string, at time.Time) {
				a.logger.Warn("forced close event", "exchange", "bybit", "symbol", symbol, "side", side, "kind", kind, "at", at)
				if liqAlertSvc != nil {
					liqAlertSvc.Forced("bybit", symbol, side, kind, at)
				}
			})
		}
	}

	// Wave G1 Phase 3: WS 인프라 초기화 + 거래소 클라이언트 등록
	priceCache := gap.NewPriceCache()
	orderbookCache := gap.NewOrderbookCache()
	a.wsManager = gap.NewManager(priceCache, orderbookCache, zlog)
	a.rateManager = gap.NewExchangeRateManager()
	a.gapCalc = gap.NewGapCalculator(a.wsManager, a.rateManager)

	// 각 거래소 Public WS 클라이언트 생성 및 enabled 거래소만 등록
	// upbit/bithumb: zerolog.Logger 인자 필요; 나머지 5개: 인자 없음
	if _, ok := a.exchangeMgr.GetDomesticExchange("upbit"); ok {
		a.wsManager.RegisterClient(upbit.NewPublicWSClient(zlog))
	}
	if _, ok := a.exchangeMgr.GetDomesticExchange("bithumb"); ok {
		a.wsManager.RegisterClient(bithumb.NewPublicWSClient(zlog))
	}
	if _, ok := a.exchangeMgr.GetOverseasExchange("binance"); ok {
		a.wsManager.RegisterClient(binance.NewPublicWSClient())
	}
	if _, ok := a.exchangeMgr.GetOverseasExchange("bybit"); ok {
		a.wsManager.RegisterClient(bybit.NewPublicWSClient())
	}
	if _, ok := a.exchangeMgr.GetOverseasExchange("okx"); ok {
		a.wsManager.RegisterClient(okx.NewPublicWSClient())
	}
	if _, ok := a.exchangeMgr.GetOverseasExchange("gate"); ok {
		a.wsManager.RegisterClient(gate.NewPublicWSClient())
	}
	if _, ok := a.exchangeMgr.GetOverseasExchange("bitget"); ok {
		a.wsManager.RegisterClient(bitget.NewPublicWSClient())
	}

	// ExchangeRate 소스 추가 (upbit 우선순위 0, bithumb 1)
	if upAdapter, ok := a.exchangeMgr.GetDomesticExchange("upbit"); ok {
		a.rateManager.AddSource(gap.NewUpbitUSDTSource(upAdapter, 0))
	}
	if bhAdapter, ok := a.exchangeMgr.GetDomesticExchange("bithumb"); ok {
		a.rateManager.AddSource(gap.NewBithumbUSDTSource(bhAdapter, 1))
	}

	// WS Manager 시작
	if err := a.wsManager.Start(ctx); err != nil {
		a.logger.Error("WS manager start failed", "error", err)
	}

	// position_cache 와 WS Manager 연결
	a.posCache.SetWSManager(a.wsManager)

	// Wave G2: TaskManager 초기화 + closeSvc 에 gapCalc/taskManager 주입
	a.taskManager = services.NewTaskManager(zlog)
	a.taskManager.SetEventsContext(ctx)
	if a.closeSvc != nil {
		a.closeSvc.SetGapCalculator(a.gapCalc)
		a.closeSvc.SetTaskManager(a.taskManager)
	}

	// 현물-선물 갭 감지 (opt-in: config.yaml 의 arbitrage.enabled). WS Manager 시작 이후에 구독을 건다.
	if cfg.Arbitrage.Enabled {
		a.startArbitrageScanner(ctx)
	}
}

// startArbitrageScanner 연결된 거래소만으로 현물×선물 조합을 구성해 갭 스캐너를 시작한다.
func (a *App) startArbitrageScanner(ctx context.Context) {
	domestic := map[string]bool{}
	var spotExs, futExs []string
	for _, name := range []string{"upbit", "bithumb"} {
		if _, ok := a.exchangeMgr.GetDomesticExchange(name); ok {
			spotExs = append(spotExs, name)
			domestic[name] = true
		}
	}
	for _, name := range []string{"binance", "bybit", "okx", "gate", "bitget"} { // Public WS 클라이언트가 있는 해외 거래소
		if _, ok := a.exchangeMgr.GetOverseasExchange(name); ok {
			spotExs = append(spotExs, name)
			futExs = append(futExs, name)
		}
	}
	if len(spotExs) == 0 || len(futExs) == 0 {
		a.logger.Warn("arbitrage scanner not started: need at least one spot and one futures exchange connected")
		return
	}

	var n interface{ SendAsync(string) }
	if a.notifier != nil {
		n = a.notifier
	}
	a.arbScanner = services.NewArbitrageScanner(a.cfg.Arbitrage, a.wsManager, a.rateManager, n, spotExs, futExs, domestic, logger.ZeroLogger())
	a.arbScanner.Start(ctx)
	a.logger.Info("arbitrage scanner started", "spot", spotExs, "futures", futExs, "topN", a.cfg.Arbitrage.TopN, "minGapPct", a.cfg.Arbitrage.MinGapPct)
}

// GetArbitrageOpportunities 현재 임계값 이상인 현물-선물 갭 목록 (갭 큰 순). 스캐너가 꺼져 있으면 빈 목록.
func (a *App) GetArbitrageOpportunities() []gap.Opportunity {
	if a.arbScanner == nil {
		return []gap.Opportunity{}
	}
	return a.arbScanner.Opportunities()
}

// shutdown is called when the app is closing
func (a *App) shutdown(ctx context.Context) {
	if a.logger != nil {
		a.logger.Info("Position Manager shutting down")
	}
	if a.wsManager != nil {
		_ = a.wsManager.Stop()
	}
	if a.snapshotSvc != nil {
		a.snapshotSvc.Close()
	}
	if a.ruleEngine != nil {
		a.ruleEngine.Stop()
	}
	if a.liqAlertSvc != nil {
		a.liqAlertSvc.Stop()
		_ = a.liqAlertSvc.Close()
	}
	if a.historySvc != nil {
		_ = a.historySvc.Close()
	}
	if a.portfolioSvc != nil {
		_ = a.portfolioSvc.Close()
	}
}

// GetAPIStatus 거래소 API 설정 상태 반환 (프론트엔드용)
func (a *App) GetAPIStatus() map[string]bool {
	if a.cfg == nil {
		return nil
	}
	return a.cfg.GetAPIStatus()
}

// GetHedgedPositions 헷지 포지션 쌍 조회 (프론트엔드용)
func (a *App) GetHedgedPositions() (*services.HedgedPositionsResponse, error) {
	if a.posCache == nil {
		return nil, fmt.Errorf("position cache not initialized")
	}
	resp := a.posCache.Get(context.Background())
	return &resp, nil
}

// GetFailureLogs API 호출 실패 등 WARN 이상 로그 (최근 발생 순, 같은 실패는 횟수로 묶임)
func (a *App) GetFailureLogs() []logger.FailureEntry {
	return logger.GetFailures()
}

// ClearFailureLogs 실패 로그 비우기
func (a *App) ClearFailureLogs() {
	logger.ClearFailures()
}

// RefreshHedgedPositions 헷지 포지션 강제 새로고침 (프론트엔드용)
func (a *App) RefreshHedgedPositions() error {
	if a.posCache == nil {
		return fmt.Errorf("position cache not initialized")
	}
	a.posCache.Refresh(context.Background())
	return nil
}

// ========== 청산/분할 Wails 바인딩 ==========

// CloseHedgedPair 헷지 쌍 청산
// pairID 형식: "upbit_bybit_ICP"
// quantity: 청산할 현물 수량. fullClose=true 면 quantity 무시하고 전량 청산.
func (a *App) CloseHedgedPair(pairID string, quantity float64, fullClose bool) (string, error) {
	if a.closeSvc == nil {
		return "", fmt.Errorf("close service not initialized")
	}
	result, err := a.closeSvc.CloseHedgedPair(context.Background(), pairID, quantity, fullClose)
	if err == nil && a.posCache != nil {
		go a.posCache.Refresh(context.Background())
	}
	return result, err
}

// CloseUnmatchedPosition 미매칭 포지션 개별 청산
func (a *App) CloseUnmatchedPosition(exchange, marketType, symbol, side string) (string, error) {
	if a.closeSvc == nil {
		return "", fmt.Errorf("close service not initialized")
	}
	result, err := a.closeSvc.CloseUnmatchedPosition(context.Background(), exchange, marketType, symbol, side)
	if err == nil && a.posCache != nil {
		go func() { time.Sleep(time.Second); a.posCache.Refresh(context.Background()) }()
	}
	return result, err
}

// GradualCloseHedgedPair 헷지 쌍 분할 청산 (오더북 소화율 기반)
// pairID 형식: "upbit_bybit_ICP" 또는 "bybit_bybit_HOOK_ff"
// quantity: 현물 기준 청산 수량. fullClose=true 면 quantity 무시하고 전량.
// thresholdPct: 갭 임계값%. 0 이면 즉시 walk 시작 (게이트 없음).
func (a *App) GradualCloseHedgedPair(pairID string, quantity float64, fullClose bool, thresholdPct float64) (string, error) {
	if a.closeSvc == nil {
		return "", fmt.Errorf("close service not initialized")
	}
	return a.closeSvc.GradualCloseHedgedPair(context.Background(), pairID, quantity, fullClose, thresholdPct)
}

// ========== Wave G2: TaskManager Wails 바인딩 ==========

// GetActiveTasks 등록된 분할청산 작업 전체 조회 (UI 진행 패널용).
func (a *App) GetActiveTasks() []*services.TaskInfo {
	if a.taskManager == nil {
		return nil
	}
	return a.taskManager.GetAll()
}

// PauseTask 실행 중인 작업을 일시정지.
func (a *App) PauseTask(taskID string) error {
	if a.taskManager == nil {
		return fmt.Errorf("task manager not initialized")
	}
	return a.taskManager.Pause(taskID)
}

// ResumeTask 일시정지 중인 작업을 재개.
func (a *App) ResumeTask(taskID string) error {
	if a.taskManager == nil {
		return fmt.Errorf("task manager not initialized")
	}
	return a.taskManager.Resume(taskID)
}

// CancelTask 작업 취소 (다음 chunk 부터 중단, 체결분 롤백 없음).
func (a *App) CancelTask(taskID string) error {
	if a.taskManager == nil {
		return fmt.Errorf("task manager not initialized")
	}
	return a.taskManager.Cancel(taskID)
}

// GradualCloseUnmatched 미매칭 포지션 분할 청산 (오더북 소화율 기반)
// closeQty: 청산할 수량. fullClose=true 면 closeQty 무시하고 전량.
func (a *App) GradualCloseUnmatched(exchange, marketType, symbol, side string, closeQty float64, fullClose bool) (string, error) {
	if a.closeSvc == nil {
		return "", fmt.Errorf("close service not initialized")
	}
	return a.closeSvc.GradualCloseUnmatched(context.Background(), exchange, marketType, symbol, side, closeQty, fullClose)
}

// CloseAllPairs 전체 헷지 쌍 청산
func (a *App) CloseAllPairs() (string, error) {
	if a.closeSvc == nil {
		return "", fmt.Errorf("close service not initialized")
	}
	return a.closeSvc.CloseAllPairs(context.Background())
}

// ========== 청산 히스토리 Wails 바인딩 ==========

// GetCloseHistory 청산 히스토리 조회
func (a *App) GetCloseHistory(filter services.HistoryFilter) ([]services.CloseRecord, error) {
	if a.historySvc == nil {
		return nil, fmt.Errorf("history service not initialized")
	}
	return a.historySvc.GetHistory(filter)
}

// GetCloseStats 청산 통계 조회
func (a *App) GetCloseStats() (*services.CloseStats, error) {
	if a.historySvc == nil {
		return nil, fmt.Errorf("history service not initialized")
	}
	return a.historySvc.GetStats()
}

// GetCloseFilterOptions 청산 기록에서 사용된 코인/거래소 목록
func (a *App) GetCloseFilterOptions() (*services.FilterOptions, error) {
	if a.historySvc == nil {
		return &services.FilterOptions{Coins: []string{}, Exchanges: []string{}}, nil
	}
	return a.historySvc.GetFilterOptions()
}

// GetDailyPnL 일별 PnL 집계
func (a *App) GetDailyPnL(days int) ([]services.DailyPnL, error) {
	if a.historySvc == nil {
		return nil, fmt.Errorf("history service not initialized")
	}
	return a.historySvc.GetDailyPnL(days)
}

// ========== 자동 청산 규칙 Wails 바인딩 ==========

// CreateAutoRule 자동 청산 규칙 생성
func (a *App) CreateAutoRule(rule services.AutoRule) (int64, error) {
	if a.ruleEngine == nil {
		return 0, fmt.Errorf("rule engine not initialized")
	}
	return a.ruleEngine.CreateRule(&rule)
}

// UpdateAutoRule 자동 청산 규칙 수정
func (a *App) UpdateAutoRule(rule services.AutoRule) error {
	if a.ruleEngine == nil {
		return fmt.Errorf("rule engine not initialized")
	}
	return a.ruleEngine.UpdateRule(&rule)
}

// DeleteAutoRule 자동 청산 규칙 삭제
func (a *App) DeleteAutoRule(id int64) error {
	if a.ruleEngine == nil {
		return fmt.Errorf("rule engine not initialized")
	}
	return a.ruleEngine.DeleteRule(id)
}

// GetAutoRules 자동 청산 규칙 전체 조회
func (a *App) GetAutoRules() ([]services.AutoRule, error) {
	if a.ruleEngine == nil {
		return nil, fmt.Errorf("rule engine not initialized")
	}
	return a.ruleEngine.GetRules()
}

// ToggleAutoRule 자동 청산 규칙 활성/비활성 전환
func (a *App) ToggleAutoRule(id int64, enabled bool) error {
	if a.ruleEngine == nil {
		return fmt.Errorf("rule engine not initialized")
	}
	return a.ruleEngine.ToggleRule(id, enabled)
}

// ========== 청산 근접/상승 알림 Wails 바인딩 ==========

// GetLiqAlertStatus ON 키별 감시 상태, 전달 가능 여부/사유, 알림 지원 거래소
func (a *App) GetLiqAlertStatus() (services.LiqAlertStatus, error) {
	if a.liqAlertSvc == nil {
		return services.LiqAlertStatus{}, fmt.Errorf("liq alert service not initialized")
	}
	return a.liqAlertSvc.Status(), nil
}

// SetLiqAlertEnabled 선물 포지션 키(거래소 + 원시 선물 심볼) 알림 ON/OFF. 미지원 거래소/저장 실패는 error.
func (a *App) SetLiqAlertEnabled(exchange, symbol string, enabled bool) error {
	if a.liqAlertSvc == nil {
		return fmt.Errorf("liq alert service not initialized")
	}
	return a.liqAlertSvc.SetEnabled(exchange, symbol, enabled)
}

// GetVoiceAlertEnabled 청산 알림 음성 안내 켜짐 여부 (설정 파일 없으면 켜짐)
func (a *App) GetVoiceAlertEnabled() (bool, error) {
	if a.liqAlertSvc == nil {
		return false, fmt.Errorf("liq alert service not initialized")
	}
	return a.liqAlertSvc.VoiceEnabled(), nil
}

// SetVoiceAlertEnabled 청산 알림 음성 안내 ON/OFF 저장. 텔레그램 알림은 그대로.
func (a *App) SetVoiceAlertEnabled(enabled bool) error {
	if a.liqAlertSvc == nil {
		return fmt.Errorf("liq alert service not initialized")
	}
	return a.liqAlertSvc.SetVoiceEnabled(enabled)
}

// ========== 텔레그램 알림 Wails 바인딩 ==========

// NotificationSettings 알림 설정 구조체
type NotificationSettings struct {
	Enabled          bool `json:"enabled"`
	OnClose          bool `json:"onClose"`
	OnRuleTrigger    bool `json:"onRuleTrigger"`
	OnUnmatchedAlert bool `json:"onUnmatchedAlert"`
	DailySummary     bool `json:"dailySummary"`
	Configured       bool `json:"configured"` // 읽기 전용: TELEGRAM_* 키 존재 여부 (Update 에서 무시, 저장 안 함)
}

// TestTelegramNotification 텔레그램 테스트 메시지 전송
func (a *App) TestTelegramNotification() error {
	if a.notifier == nil {
		return fmt.Errorf("notifier not initialized")
	}
	// 비활성이면 사유(마스터 OFF / 없는 TELEGRAM_* 키 이름)가 오류로 반환됨
	return a.notifier.SendFormatted("[포지션매니저] 테스트", "텔레그램 알림 연결 테스트입니다.")
}

// GetNotificationSettings 알림 설정 조회
func (a *App) GetNotificationSettings() NotificationSettings {
	a.cfgMu.Lock()
	defer a.cfgMu.Unlock()
	if a.cfg == nil {
		return NotificationSettings{}
	}
	return NotificationSettings{
		Enabled:          a.cfg.Telegram.Enabled,
		OnClose:          a.cfg.Telegram.OnClose,
		OnRuleTrigger:    a.cfg.Telegram.OnRuleTrigger,
		OnUnmatchedAlert: a.cfg.Telegram.OnUnmatchedAlert,
		DailySummary:     a.cfg.Telegram.DailySummary,
		Configured:       a.notifier == nil || !errors.Is(a.notifier.DisabledReason(), notify.ErrKeysMissing),
	}
}

// UpdateNotificationSettings 알림 설정 업데이트 및 config.yaml 저장.
// #S2 fix: cfgMu로 동시 호출 시 field tearing + SaveConfig race 방지.
func (a *App) UpdateNotificationSettings(settings NotificationSettings) error {
	a.cfgMu.Lock()
	defer a.cfgMu.Unlock()
	if a.cfg == nil {
		return fmt.Errorf("config not initialized")
	}
	a.cfg.Telegram.Enabled = settings.Enabled
	a.cfg.Telegram.OnClose = settings.OnClose
	a.cfg.Telegram.OnRuleTrigger = settings.OnRuleTrigger
	a.cfg.Telegram.OnUnmatchedAlert = settings.OnUnmatchedAlert
	a.cfg.Telegram.DailySummary = settings.DailySummary

	if a.notifier != nil {
		a.notifier.SetEnabled(settings.Enabled) // 키 존재 여부는 notifier 가 계속 요구
	}

	return config.SaveConfig("config.yaml", a.cfg)
}

// ========== 포트폴리오 대시보드 Wails 바인딩 ==========

// GetPortfolioSummary 포트폴리오 요약 조회
// ExchangeStatusItem 거래소 연결 상태
type ExchangeStatusItem struct {
	Name       string `json:"name"`
	Connected  bool   `json:"connected"`
	Configured bool   `json:"configured"`
}

// GetExchangeStatuses 거래소 연결 상태 조회
func (a *App) GetExchangeStatuses() []ExchangeStatusItem {
	exchanges := []string{"binance", "bybit", "okx", "gate", "bitget", "kucoin", "mexc", "htx", "hyperliquid", "lighter", "upbit", "bithumb"}
	var result []ExchangeStatusItem
	for _, name := range exchanges {
		configured := false
		connected := false
		if a.cfg != nil {
			configured = a.cfg.IsAPIConfigured(name)
		}
		if a.exchangeMgr != nil {
			connected = a.exchangeMgr.IsConnected(name)
		}
		if !configured && !connected {
			continue
		}
		result = append(result, ExchangeStatusItem{
			Name:       name,
			Connected:  connected,
			Configured: configured,
		})
	}
	return result
}

func (a *App) GetPortfolioSummary() (*services.PortfolioSummary, error) {
	if a.portfolioSvc == nil {
		return nil, fmt.Errorf("portfolio service not initialized")
	}
	return a.portfolioSvc.GetSummary(context.Background())
}

// GetPortfolioSnapshots 일별 스냅샷 조회 (balance_snapshots에서 일별 집계)
func (a *App) GetPortfolioSnapshots(days int) ([]services.DailySnapshot, error) {
	if a.snapshotSvc == nil {
		return nil, fmt.Errorf("snapshot service not initialized")
	}
	return a.snapshotSvc.GetDailySnapshots(days)
}

// ========== 잔고 스냅샷 Wails 바인딩 ==========

// GetBalanceHistory 잔고 히스토리 조회 (스무딩 적용)
func (a *App) GetBalanceHistory(period string) ([]services.BalanceHistoryPoint, error) {
	if a.snapshotSvc == nil {
		return nil, fmt.Errorf("snapshot service not initialized")
	}
	return a.snapshotSvc.GetHistory(period)
}

// GetChange24h 24시간 변동 정보 조회
func (a *App) GetChange24h() (*services.Change24h, error) {
	if a.snapshotSvc == nil {
		return nil, fmt.Errorf("snapshot service not initialized")
	}
	return a.snapshotSvc.GetChange24h(context.Background())
}

// GetCumulativeReturn 누적 수익률 조회
func (a *App) GetCumulativeReturn() (*services.CumulativeReturn, error) {
	if a.snapshotSvc == nil {
		return nil, fmt.Errorf("snapshot service not initialized")
	}
	return a.snapshotSvc.GetCumulativeReturn()
}

// TakeSnapshotNow 수동 스냅샷 저장
func (a *App) TakeSnapshotNow() error {
	if a.snapshotSvc == nil {
		return fmt.Errorf("snapshot service not initialized")
	}
	return a.snapshotSvc.TakeManualSnapshot(context.Background())
}

// ========== BTC 가격 + 자산 분배 Wails 바인딩 ==========

// GetBTCKlines BTC kline 데이터 조회
// interval: "15m", "1h", "4h", "1d", "1w" / limit: 0이면 interval별 기본값
func (a *App) GetBTCKlines(interval string, limit int) ([]services.KlinePoint, error) {
	if a.btcPriceSvc == nil {
		return nil, fmt.Errorf("btc price service not initialized")
	}
	return a.btcPriceSvc.GetKlines(interval, limit)
}

// GetBTCPrice BTC 현재가 조회
func (a *App) GetBTCPrice() (float64, error) {
	if a.btcPriceSvc == nil {
		return 0, fmt.Errorf("btc price service not initialized")
	}
	return a.btcPriceSvc.GetCurrentPrice()
}

// GetAssetDistribution 라이브 포트폴리오 기반 거래소별/자산별 분배 조회
func (a *App) GetAssetDistribution() ([]services.AssetDistributionItem, error) {
	if a.portfolioSvc == nil {
		return nil, fmt.Errorf("portfolio service not initialized")
	}
	summary, err := a.portfolioSvc.GetSummary(context.Background())
	if err != nil {
		return nil, err
	}
	var items []services.AssetDistributionItem
	totalUSD := summary.TotalAssetsUSD
	if totalUSD <= 0 {
		return items, nil
	}
	for _, ex := range summary.Exchanges {
		if ex.TotalUSD < 0.01 {
			continue
		}
		items = append(items, services.AssetDistributionItem{
			Asset:    ex.Exchange,
			Amount:   ex.TotalUSD,
			USDValue: ex.TotalUSD,
			Pct:      ex.TotalUSD / totalUSD * 100,
		})
	}
	return items, nil
}

// ========== 엑셀 내보내기 + Google Sheets Wails 바인딩 ==========

// ExportExcel 현재 포트폴리오 데이터를 xlsx 바이트로 반환 (프론트에서 Blob으로 다운로드)
func (a *App) ExportExcel() ([]byte, error) {
	if a.exportSvc == nil {
		return nil, fmt.Errorf("export service not initialized")
	}
	return a.exportSvc.ExportToExcel(context.Background())
}

// GetGoogleSheetsStatus Google Sheets 연동 활성화 여부
func (a *App) GetGoogleSheetsStatus() bool {
	if a.gsheetsSvc == nil {
		return false
	}
	return a.gsheetsSvc.IsEnabled()
}

// SyncToGoogleSheets 현재 포트폴리오 요약을 Google Sheets에 동기화
func (a *App) SyncToGoogleSheets() error {
	if a.gsheetsSvc == nil || !a.gsheetsSvc.IsEnabled() {
		return fmt.Errorf("google sheets not enabled")
	}
	if a.portfolioSvc == nil {
		return fmt.Errorf("portfolio service not initialized")
	}
	summary, err := a.portfolioSvc.GetSummary(context.Background())
	if err != nil {
		return fmt.Errorf("포트폴리오 요약 조회 실패: %w", err)
	}
	return a.gsheetsSvc.SyncSnapshot(summary)
}

// ========== 일일 리포트 Wails 바인딩 ==========

// SendDailyReportNow 일일 리포트를 텔레그램으로 수동 전송
func (a *App) SendDailyReportNow() error {
	if a.notifier == nil {
		return fmt.Errorf("notifier not initialized")
	}
	// 비활성이면 사유(마스터 OFF / 없는 TELEGRAM_* 키 이름)를 그대로 반환
	if err := a.notifier.DisabledReason(); err != nil {
		return err
	}

	ctx := context.Background()

	// 포트폴리오 요약 조회
	summary, err := a.portfolioSvc.GetSummary(ctx)
	if err != nil || summary == nil {
		return fmt.Errorf("포트폴리오 요약 조회 실패: %w", err)
	}

	// 24h 변동 조회
	var change24h, changePct float64
	if a.snapshotSvc != nil {
		if c, err := a.snapshotSvc.GetChange24h(ctx); err == nil && c != nil {
			change24h = c.ChangeUSD
			changePct = c.ChangePct
		}
	}

	// 누적 수익률 조회
	var cumulativeReturn float64
	if a.snapshotSvc != nil {
		if cr, err := a.snapshotSvc.GetCumulativeReturn(); err == nil && cr != nil {
			cumulativeReturn = cr.ReturnPct
		}
	}

	// 거래소별 현황 구성
	exchangeItems := make([]notify.ExchangeReportItem, 0, len(summary.Exchanges))
	for _, ex := range summary.Exchanges {
		pct := 0.0
		if summary.TotalAssetsUSD > 0 {
			pct = ex.TotalUSD / summary.TotalAssetsUSD * 100
		}
		exchangeItems = append(exchangeItems, notify.ExchangeReportItem{
			Name:     ex.Exchange,
			TotalUSD: ex.TotalUSD,
			Pct:      pct,
		})
	}

	// Top 선물 포지션 구성
	positions, _ := a.GetHedgedPositions()
	var topPositions []notify.PositionReportItem
	if positions != nil {
		for i, pair := range positions.Pairs {
			if i >= 3 {
				break
			}
			leg := pair.FuturesLeg
			if leg == nil {
				leg = pair.ShortLeg
			}
			if leg == nil {
				continue
			}
			topPositions = append(topPositions, notify.PositionReportItem{
				Symbol:   pair.Coin,
				Side:     leg.Side,
				PnL:      pair.FuturesPnL,
				Exchange: leg.Exchange,
			})
		}
	}

	msg := notify.FormatEnhancedDailyReport(
		summary.TotalAssetsUSD,
		change24h,
		changePct,
		exchangeItems,
		topPositions,
		summary.MatchRate,
		cumulativeReturn,
	)

	return a.notifier.SendHTML(msg)
}
