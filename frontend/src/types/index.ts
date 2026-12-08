// ============================================================
// Position Manager - 타입 정의
// Go 백엔드 Wails 바인딩과 1:1 대응
// ============================================================

export interface HedgedPositionLeg {
  exchange: string
  marketType: 'spot' | 'futures'
  symbol: string
  side: 'holding' | 'long' | 'short'
  size: number
  entryPrice: number
  markPrice: number
  liquidationPrice?: number | null
  priceScaleFactor?: number
  pnl: number
  leverage: number
  tradFi?: boolean
  valueUsd?: number // 현물 레그의 달러 가치. 없거나 0 = 가격을 모름
  spotPnlUsd?: number | null // 국내 현물 레그의 미실현 손익(USD). 없음 = 평균 매수가 등을 몰라 계산 불가
}

export interface HedgedPositionPair {
  pairId: string
  coin: string
  spotLeg?: HedgedPositionLeg
  futuresLeg?: HedgedPositionLeg
  longLeg?: HedgedPositionLeg
  shortLeg?: HedgedPositionLeg
  matchedSize: number
  direction: string
  pairType: 'spot_futures' | 'futures_futures'
  futuresPnl: number
}

export interface FailedExchange {
  exchange: string
  scope: string   // "spot" | "futures"
  error: string
}

export interface HedgedPositionsResponse {
  pairs: HedgedPositionPair[]
  unmatched: HedgedPositionLeg[]
  updatedAt: string
  failedExchanges?: FailedExchange[]
}

// ============================================================
// History 타입
// ============================================================

export interface CloseRecord {
  id: number
  timestamp: string
  pairId: string
  coin: string
  spotExchange: string
  futuresExchange: string
  marketType: string
  side: string
  size: number
  spotPrice: number
  futuresPrice: number
  pnl: number
  closeType: string   // 'full', 'gradual', 'unmatched'
  status: string      // 'success', 'partial', 'failed'
  errorMessage: string
}

export interface HistoryFilter {
  coin: string
  exchange: string
  status: string
  closeType: string
  fromDate: string
  toDate: string
  limit: number
  offset: number
}

export interface CloseStats {
  totalCount: number
  successCount: number
  failedCount: number
  totalPnl: number
  totalSize: number
}

export interface DailyPnL {
  date: string
  pnl: number
  count: number
}

// ============================================================
// Rules 타입
// ============================================================

export interface AutoRule {
  id: number
  name: string
  coin: string
  conditionType: string  // 'pnl_percent' | 'pnl_usd' | 'funding_rate' | 'hold_time' | 'trailing_stop'
  operator: string       // 'gte', 'lte'
  threshold: number
  action: string         // 'close', 'alert', 'close_and_alert'
  enabled: boolean
  createdAt: string
  lastTriggered: string
  triggerCount: number
}

// ============================================================
// Portfolio / Dashboard 타입
// ============================================================

export interface ExchangeSummary {
  exchange: string
  spotValueUSD: number
  futuresMargin: number
  additionalUSD: number
  unrealizedPnl: number
  totalUSD: number
}

export interface PortfolioSummary {
  totalAssetsUSD: number
  totalSpotUSD: number
  totalFuturesUSD: number
  totalAdditionalUSD: number
  totalUnrealizedPnl: number
  matchRate: number
  hedgedPairCount: number
  unmatchedCount: number
  exchanges: ExchangeSummary[]
  updatedAt: string
}

export interface DailySnapshot {
  date: string
  totalAssetsUSD: number
  totalPnl: number
}

// 스냅샷 히스토리
export interface BalanceHistoryPoint {
  timestamp: string
  totalUSD: number
  totalKRW: number
  btcPrice: number
}

// 24h 변동
export interface Change24h {
  changeUSD: number
  changePct: number
  prevTotal: number
  currTotal: number
}

// 누적 수익률
export interface CumulativeReturn {
  returnUSD: number
  returnPct: number
  firstSnapshotDate: string
  firstSnapshotUSD: number
}

// ============================================================
// Settings 타입
// ============================================================

export interface NotificationSettings {
  enabled: boolean
  onClose: boolean
  onRuleTrigger: boolean
  onUnmatchedAlert: boolean
  dailySummary: boolean
  configured: boolean  // 읽기 전용: TELEGRAM_* 텔레그램 키 존재 (저장 시 백엔드가 무시)
}

// ============================================================
// Chart 타입
// ============================================================

export interface KlinePoint {
  timestamp: number  // Unix ms
  open: number
  high: number
  low: number
  close: number
  volume: number
}

export interface AssetDistributionItem {
  asset: string
  amount: number
  usdValue: number
  pct: number
}

// 모달 타입
export type CloseModalType = 'close' | 'gradual'

export interface CloseModalTarget {
  type: CloseModalType
  // 페어 청산
  pairId?: string
  coin?: string
  matchedSize?: number
  spotExchange?: string
  futuresExchange?: string
  direction?: string
  // 미매칭 청산
  exchange?: string
  marketType?: string
  symbol?: string
  side?: string
  size?: number
}
