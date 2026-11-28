// ============================================================
// Position Store - Zustand 상태 관리
// ============================================================

import { create } from 'zustand'
import type { HedgedPositionPair, HedgedPositionLeg, FailedExchange } from '../types'
import {
  GetHedgedPositions,
  RefreshHedgedPositions,
  GradualCloseHedgedPair,
  GradualCloseUnmatched,
  CloseAllPairs,
  GetActiveTasks,
  GetLiqAlertStatus,
  SetLiqAlertEnabled,
} from '../../wailsjs/go/main/App'
import { EventsOn } from '../../wailsjs/runtime/runtime'
import type { services } from '../../wailsjs/go/models'

export interface CloseResult {
  success: boolean
  manualAction: boolean  // [MANUAL] 프리픽스 감지 시 true
  message: string
}

interface PositionState {
  pairs: HedgedPositionPair[]
  unmatched: HedgedPositionLeg[]
  updatedAt: string
  failedExchanges: FailedExchange[]
  loading: boolean
  error: string | null
  lastCloseResult: CloseResult | null

  // 필터 상태
  hideSmallPairs: boolean
  hideSmallUnmatched: boolean
  unmatchedTypeFilter: 'all' | 'spot' | 'futures'
  unmatchedExchangeFilter: string

  // task 상태
  activeTasks: services.TaskInfo[]
  taskLogs: Record<string, string[]>  // taskID -> 최근 200줄

  // 청산 근접/상승 알림 상태 (null = 조회 전 또는 조회 실패 → liqAlertError)
  liqAlert: services.LiqAlertStatus | null
  liqAlertError: string | null

  // 액션
  fetchPositions: () => Promise<void>
  fetchLiqAlert: () => Promise<void>
  setLiqAlert: (exchange: string, symbol: string, enabled: boolean) => Promise<void>  // 실패 시 throw
  refreshPositions: () => Promise<void>
  closePair: (pairId: string, qty: number, fullClose: boolean, thresholdPct?: number) => Promise<void>
  closeUnmatched: (exchange: string, marketType: string, symbol: string, side: string, qty: number, fullClose: boolean) => Promise<void>
  closeAll: () => Promise<void>
  clearCloseResult: () => void
  setHideSmallPairs: (v: boolean) => void
  setHideSmallUnmatched: (v: boolean) => void
  setUnmatchedTypeFilter: (v: 'all' | 'spot' | 'futures') => void
  setUnmatchedExchangeFilter: (v: string) => void
  initTaskEvents: () => Promise<void>
  removeTask: (taskID: string) => void
}

interface RawResponse {
  pairs?: HedgedPositionPair[]
  unmatched?: HedgedPositionLeg[]
  updatedAt?: string
  failedExchanges?: FailedExchange[]
}

let _taskEventsInitialized = false

export const usePositionStore = create<PositionState>((set, get) => ({
  pairs: [],
  unmatched: [],
  updatedAt: '',
  failedExchanges: [],
  loading: false,
  error: null,
  lastCloseResult: null,

  hideSmallPairs: true,
  hideSmallUnmatched: true,
  unmatchedTypeFilter: 'all',
  unmatchedExchangeFilter: 'all',

  activeTasks: [],
  taskLogs: {},

  liqAlert: null,
  liqAlertError: null,

  fetchPositions: async () => {
    set({ loading: true, error: null })
    try {
      const data = await GetHedgedPositions() as RawResponse | null
      if (data) {
        set({
          pairs: data.pairs ?? [],
          unmatched: data.unmatched ?? [],
          updatedAt: data.updatedAt ?? '',
          failedExchanges: data.failedExchanges ?? [],
          loading: false,
        })
      } else {
        // 바인딩 없음 → 빈 데이터로 폴백
        set({ pairs: [], unmatched: [], loading: false })
      }
    } catch (err) {
      set({ error: String(err), loading: false })
    }
    await get().fetchLiqAlert() // 기존 폴링에 편승 (별도 루프 없음)
  },

  fetchLiqAlert: async () => {
    try {
      set({ liqAlert: await GetLiqAlertStatus(), liqAlertError: null })
    } catch (err) {
      set({ liqAlert: null, liqAlertError: String(err) })
    }
  },

  setLiqAlert: async (exchange: string, symbol: string, enabled: boolean) => {
    await SetLiqAlertEnabled(exchange, symbol, enabled) // 오류는 호출자(UI)가 표시
    await get().fetchLiqAlert()
  },

  refreshPositions: async () => {
    set({ loading: true, error: null })
    try {
      await RefreshHedgedPositions()
      await get().fetchPositions()
    } catch (err) {
      set({ error: String(err), loading: false })
    }
  },

  closePair: async (pairId: string, qty: number, fullClose: boolean, thresholdPct: number = 0) => {
    try {
      const msg = await GradualCloseHedgedPair(pairId, qty, fullClose, thresholdPct)
      const isManual = typeof msg === 'string' && msg.startsWith('[MANUAL]')
      set({
        lastCloseResult: {
          success: !isManual,
          manualAction: isManual,
          message: msg ?? '',
        },
      })
      await get().fetchPositions()
    } catch (err) {
      const s = String(err)
      const isManual = s.includes('[MANUAL]')
      if (isManual) {
        set({
          lastCloseResult: {
            success: false,
            manualAction: true,
            message: s,
          },
        })
      } else {
        set({ error: s })
      }
    }
  },

  closeUnmatched: async (exchange: string, marketType: string, symbol: string, side: string, qty: number, fullClose: boolean) => {
    try {
      const msg = await GradualCloseUnmatched(exchange, marketType, symbol, side, qty, fullClose)
      const isManual = typeof msg === 'string' && msg.startsWith('[MANUAL]')
      set({
        lastCloseResult: {
          success: !isManual,
          manualAction: isManual,
          message: msg ?? '',
        },
      })
      await get().fetchPositions()
    } catch (err) {
      const s = String(err)
      const isManual = s.includes('[MANUAL]')
      const isSlippage = s.includes('슬리피지')
      if (isManual || isSlippage) {
        set({
          lastCloseResult: {
            success: false,
            manualAction: isManual,
            message: s,
          },
        })
      } else {
        set({ error: s })
      }
    }
  },

  closeAll: async () => {
    try {
      await CloseAllPairs()
      await get().fetchPositions()
    } catch (err) {
      set({ error: String(err) })
    }
  },

  clearCloseResult: () => set({ lastCloseResult: null }),

  setHideSmallPairs: (v) => set({ hideSmallPairs: v }),
  setHideSmallUnmatched: (v) => set({ hideSmallUnmatched: v }),
  setUnmatchedTypeFilter: (v) => set({ unmatchedTypeFilter: v }),
  setUnmatchedExchangeFilter: (v) => set({ unmatchedExchangeFilter: v }),

  initTaskEvents: async () => {
    // 중복 등록 방지
    if (_taskEventsInitialized) return
    _taskEventsInitialized = true

    try {
      const tasks = await GetActiveTasks()
      set({ activeTasks: tasks || [] })
    } catch (e) {
      console.error('GetActiveTasks failed', e)
    }

    EventsOn('task:status', (task: services.TaskInfo) => {
      set((state) => {
        const idx = state.activeTasks.findIndex(t => t.id === task.id)
        const isTerminal = task.state === 'completed' || task.state === 'cancelled' || task.state === 'failed'
        if (isTerminal) {
          if (idx >= 0) {
            const updated = [...state.activeTasks]
            updated[idx] = task
            setTimeout(() => usePositionStore.getState().removeTask(task.id), 60_000)
            return { activeTasks: updated }
          }
          return state
        }
        if (idx >= 0) {
          const updated = [...state.activeTasks]
          updated[idx] = task
          return { activeTasks: updated }
        }
        return { activeTasks: [...state.activeTasks, task] }
      })
    })

    EventsOn('task:log', (entry: { taskId: string; line: string; timestamp: string }) => {
      set((state) => {
        const prev = state.taskLogs[entry.taskId] || []
        const formatted = `[${new Date(entry.timestamp).toLocaleTimeString('ko-KR')}] ${entry.line}`
        const next = [...prev, formatted]
        if (next.length > 200) next.splice(0, next.length - 200)
        return { taskLogs: { ...state.taskLogs, [entry.taskId]: next } }
      })
    })
  },

  removeTask: (taskID: string) => set((state) => {
    const { [taskID]: _, ...restLogs } = state.taskLogs
    return {
      activeTasks: state.activeTasks.filter(t => t.id !== taskID),
      taskLogs: restLogs,
    }
  }),
}))
