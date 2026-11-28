// ============================================================
// History - 청산 히스토리
// ============================================================

import React, { useEffect, useState, useCallback } from 'react'
import type { CloseRecord, CloseStats, DailyPnL, HistoryFilter } from '../types'
import { GetCloseHistory, GetCloseStats, GetDailyPnL, GetCloseFilterOptions } from '../../wailsjs/go/main/App'

function fmtPnL(val: number): string {
  const prefix = val >= 0 ? '+' : ''
  if (Math.abs(val) >= 1000) {
    return prefix + '$' + val.toLocaleString(undefined, { maximumFractionDigits: 0 })
  }
  return prefix + '$' + val.toLocaleString(undefined, { minimumFractionDigits: 2, maximumFractionDigits: 2 })
}

function pnlColor(val: number): string {
  if (val > 0) return '#3fb950'
  if (val < 0) return '#f85149'
  return '#8b949e'
}

function statusBadge(status: string) {
  const map: Record<string, { bg: string; color: string; label: string }> = {
    success: { bg: '#0d2d1a', color: '#3fb950', label: '성공' },
    partial: { bg: '#2d2200', color: '#d29922', label: '부분' },
    failed: { bg: '#3d1a1a', color: '#f85149', label: '실패' },
  }
  const s = map[status] ?? { bg: '#21262d', color: '#8b949e', label: status }
  return (
    <span
      className="px-1.5 py-0.5 rounded text-xs font-semibold"
      style={{ backgroundColor: s.bg, color: s.color }}
    >
      {s.label}
    </span>
  )
}

function closeTypeBadge(closeType: string) {
  const map: Record<string, string> = {
    full: '전체',
    gradual: '분할',
    unmatched: '미매칭',
  }
  return (
    <span className="text-xs" style={{ color: '#8b949e' }}>
      {map[closeType] ?? closeType}
    </span>
  )
}

function fmtDate(ts: string): string {
  if (!ts) return '-'
  return ts.slice(0, 16).replace('T', ' ')
}

const DEFAULT_FILTER: HistoryFilter = {
  coin: '',
  exchange: '',
  status: '',
  closeType: '',
  fromDate: '',
  toDate: '',
  limit: 50,
  offset: 0,
}

export default function History() {
  const [records, setRecords] = useState<CloseRecord[]>([])
  const [stats, setStats] = useState<CloseStats | null>(null)
  const [dailyPnl, setDailyPnl] = useState<DailyPnL[]>([])
  const [filter, setFilter] = useState<HistoryFilter>(DEFAULT_FILTER)
  const [draftFilter, setDraftFilter] = useState<HistoryFilter>(DEFAULT_FILTER)
  const [loading, setLoading] = useState(false)
  const [coinOptions, setCoinOptions] = useState<string[]>([])
  const [exchangeOptions, setExchangeOptions] = useState<string[]>([])

  const fetchAll = useCallback(async (f: HistoryFilter) => {
    setLoading(true)
    try {
      const [recData, statsData, dailyData, filterOpts] = await Promise.allSettled([
        GetCloseHistory(f),
        GetCloseStats(),
        GetDailyPnL(30),
        GetCloseFilterOptions(),
      ])
      if (recData.status === 'fulfilled' && recData.value) setRecords(recData.value as unknown as CloseRecord[])
      if (statsData.status === 'fulfilled' && statsData.value) setStats(statsData.value as unknown as CloseStats)
      else setStats({ totalCount: 0, successCount: 0, failedCount: 0, totalPnl: 0, totalSize: 0 })
      if (dailyData.status === 'fulfilled' && dailyData.value) setDailyPnl(dailyData.value as unknown as DailyPnL[])
      if (filterOpts.status === 'fulfilled' && filterOpts.value) {
        const opts = filterOpts.value as unknown as { coins: string[]; exchanges: string[] }
        setCoinOptions(opts.coins ?? [])
        setExchangeOptions(opts.exchanges ?? [])
      }
    } finally {
      setLoading(false)
    }
  }, [])

  useEffect(() => {
    fetchAll(filter)
  }, [fetchAll, filter])

  const handleSearch = () => {
    setFilter({ ...draftFilter, offset: 0 })
  }

  const handleReset = () => {
    setDraftFilter(DEFAULT_FILTER)
    setFilter(DEFAULT_FILTER)
  }

  return (
    <div className="min-h-screen p-4" style={{ backgroundColor: '#0d1117', color: '#e6edf3' }}>
      {/* 헤더 */}
      <div className="flex items-center justify-between mb-4">
        <h1 className="text-sm font-semibold tracking-wide" style={{ color: '#adbac7' }}>
          청산 히스토리
        </h1>
        {loading && (
          <span className="text-xs" style={{ color: '#58a6ff' }}>로딩 중...</span>
        )}
      </div>

      {/* 통계 카드 */}
      <div className="grid grid-cols-4 gap-2 mb-4">
        {[
          { label: '총 건수', value: stats ? `${stats.totalCount}건` : '-', color: '#e6edf3' },
          { label: '성공', value: stats ? `${stats.successCount}건` : '-', color: '#3fb950' },
          { label: '실패', value: stats ? `${stats.failedCount}건` : '-', color: '#f85149' },
          { label: '총 PnL', value: stats ? fmtPnL(stats.totalPnl) : '-', color: stats ? pnlColor(stats.totalPnl) : '#8b949e' },
        ].map(card => (
          <div
            key={card.label}
            className="rounded px-3 py-3 flex flex-col gap-1"
            style={{ backgroundColor: '#161b22', border: '1px solid #30363d' }}
          >
            <span className="text-xs" style={{ color: '#768390' }}>{card.label}</span>
            <span className="text-sm font-semibold font-mono" style={{ color: card.color }}>
              {card.value}
            </span>
          </div>
        ))}
      </div>

      {/* 필터 */}
      <div
        className="rounded px-3 py-3 mb-4 grid grid-cols-2 gap-2"
        style={{ backgroundColor: '#161b22', border: '1px solid #30363d' }}
      >
        <div className="flex gap-2 items-center">
          <label className="text-xs shrink-0" style={{ color: '#768390' }}>코인</label>
          <select
            value={draftFilter.coin}
            onChange={e => setDraftFilter(f => ({ ...f, coin: e.target.value }))}
            className="flex-1 text-xs px-2 py-1 rounded"
            style={{
              backgroundColor: '#0d1117',
              border: '1px solid #30363d',
              color: '#e6edf3',
              outline: 'none',
            }}
          >
            <option value="">전체</option>
            {coinOptions.map(c => <option key={c} value={c}>{c}</option>)}
          </select>
        </div>
        <div className="flex gap-2 items-center">
          <label className="text-xs shrink-0" style={{ color: '#768390' }}>거래소</label>
          <select
            value={draftFilter.exchange}
            onChange={e => setDraftFilter(f => ({ ...f, exchange: e.target.value }))}
            className="flex-1 text-xs px-2 py-1 rounded"
            style={{
              backgroundColor: '#0d1117',
              border: '1px solid #30363d',
              color: '#e6edf3',
              outline: 'none',
            }}
          >
            <option value="">전체</option>
            {exchangeOptions.map(e => <option key={e} value={e}>{e}</option>)}
          </select>
        </div>
        <div className="flex gap-2 items-center">
          <label className="text-xs shrink-0" style={{ color: '#768390' }}>상태</label>
          <select
            value={draftFilter.status}
            onChange={e => setDraftFilter(f => ({ ...f, status: e.target.value }))}
            className="flex-1 text-xs px-2 py-1 rounded"
            style={{
              backgroundColor: '#0d1117',
              border: '1px solid #30363d',
              color: '#e6edf3',
              outline: 'none',
            }}
          >
            <option value="">전체</option>
            <option value="success">성공</option>
            <option value="partial">부분</option>
            <option value="failed">실패</option>
          </select>
        </div>
        <div className="flex gap-2 items-center">
          <label className="text-xs shrink-0" style={{ color: '#768390' }}>타입</label>
          <select
            value={draftFilter.closeType}
            onChange={e => setDraftFilter(f => ({ ...f, closeType: e.target.value }))}
            className="flex-1 text-xs px-2 py-1 rounded"
            style={{
              backgroundColor: '#0d1117',
              border: '1px solid #30363d',
              color: '#e6edf3',
              outline: 'none',
            }}
          >
            <option value="">전체</option>
            <option value="full">전체 청산</option>
            <option value="gradual">분할 청산</option>
            <option value="unmatched">미매칭</option>
          </select>
        </div>
        <div className="flex gap-2 items-center">
          <label className="text-xs shrink-0" style={{ color: '#768390' }}>시작일</label>
          <input
            type="date"
            value={draftFilter.fromDate}
            onChange={e => setDraftFilter(f => ({ ...f, fromDate: e.target.value }))}
            className="flex-1 text-xs px-2 py-1 rounded"
            style={{
              backgroundColor: '#0d1117',
              border: '1px solid #30363d',
              color: '#e6edf3',
              outline: 'none',
            }}
          />
        </div>
        <div className="flex gap-2 items-center">
          <label className="text-xs shrink-0" style={{ color: '#768390' }}>종료일</label>
          <input
            type="date"
            value={draftFilter.toDate}
            onChange={e => setDraftFilter(f => ({ ...f, toDate: e.target.value }))}
            className="flex-1 text-xs px-2 py-1 rounded"
            style={{
              backgroundColor: '#0d1117',
              border: '1px solid #30363d',
              color: '#e6edf3',
              outline: 'none',
            }}
          />
        </div>
        <div className="col-span-2 flex justify-end gap-2 pt-1">
          <button
            onClick={handleReset}
            className="text-xs px-3 py-1.5 rounded"
            style={{ backgroundColor: '#21262d', color: '#768390', border: '1px solid #30363d' }}
          >
            초기화
          </button>
          <button
            onClick={handleSearch}
            disabled={loading}
            className="text-xs px-4 py-1.5 rounded font-semibold disabled:opacity-40"
            style={{ backgroundColor: '#1f3f6e', color: '#58a6ff', border: '1px solid #30363d' }}
          >
            검색
          </button>
        </div>
      </div>

      {/* 청산 기록 테이블 */}
      <section className="mb-4">
        <div
          className="flex items-center px-3 py-2 rounded-t text-xs font-semibold"
          style={{ backgroundColor: '#161b22', borderBottom: '1px solid #30363d', color: '#e6edf3' }}
        >
          청산 기록 ({records.length}건)
        </div>
        <div
          className="rounded-b overflow-x-auto"
          style={{ border: '1px solid #30363d', borderTop: 'none' }}
        >
          {records.length === 0 ? (
            <p className="text-xs text-center py-6" style={{ color: '#484f58' }}>
              청산 기록이 없습니다
            </p>
          ) : (
            <table className="w-full text-xs" style={{ backgroundColor: '#0d1117' }}>
              <thead>
                <tr style={{ backgroundColor: '#161b22', color: '#768390' }}>
                  <th className="px-3 py-2 text-left font-medium">날짜</th>
                  <th className="px-3 py-2 text-left font-medium">코인</th>
                  <th className="px-3 py-2 text-left font-medium">거래소</th>
                  <th className="px-3 py-2 text-right font-medium">수량</th>
                  <th className="px-3 py-2 text-right font-medium">PnL</th>
                  <th className="px-3 py-2 text-center font-medium">타입</th>
                  <th className="px-3 py-2 text-center font-medium">상태</th>
                </tr>
              </thead>
              <tbody>
                {records.map((r, i) => (
                  <tr
                    key={r.id}
                    style={{
                      backgroundColor: i % 2 === 0 ? '#0d1117' : '#0d1420',
                      borderBottom: '1px solid #21262d',
                    }}
                    title={r.errorMessage ? `오류: ${r.errorMessage}` : undefined}
                  >
                    <td className="px-3 py-1.5" style={{ color: '#8b949e' }}>{fmtDate(r.timestamp)}</td>
                    <td className="px-3 py-1.5 font-semibold" style={{ color: '#e6edf3' }}>{r.coin}</td>
                    <td className="px-3 py-1.5" style={{ color: '#adbac7' }}>
                      {r.spotExchange && r.futuresExchange
                        ? `${r.spotExchange} / ${r.futuresExchange}`
                        : r.spotExchange || r.futuresExchange || '-'}
                    </td>
                    <td className="px-3 py-1.5 text-right font-mono" style={{ color: '#adbac7' }}>
                      {r.size.toLocaleString(undefined, { maximumFractionDigits: 6 })}
                    </td>
                    <td className="px-3 py-1.5 text-right font-mono" style={{ color: pnlColor(r.pnl) }}>
                      {fmtPnL(r.pnl)}
                    </td>
                    <td className="px-3 py-1.5 text-center">{closeTypeBadge(r.closeType)}</td>
                    <td className="px-3 py-1.5 text-center">{statusBadge(r.status)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </div>
      </section>

      {/* 일별 PnL 요약 */}
      <section>
        <div
          className="flex items-center px-3 py-2 rounded-t text-xs font-semibold"
          style={{ backgroundColor: '#161b22', borderBottom: '1px solid #30363d', color: '#e6edf3' }}
        >
          일별 PnL 요약 (최근 30일)
        </div>
        <div
          className="rounded-b overflow-x-auto"
          style={{ border: '1px solid #30363d', borderTop: 'none' }}
        >
          {dailyPnl.length === 0 ? (
            <p className="text-xs text-center py-4" style={{ color: '#484f58' }}>데이터 없음</p>
          ) : (
            <table className="w-full text-xs" style={{ backgroundColor: '#0d1117' }}>
              <thead>
                <tr style={{ backgroundColor: '#161b22', color: '#768390' }}>
                  <th className="px-3 py-2 text-left font-medium">날짜</th>
                  <th className="px-3 py-2 text-right font-medium">건수</th>
                  <th className="px-3 py-2 text-right font-medium">PnL</th>
                </tr>
              </thead>
              <tbody>
                {dailyPnl
                  .slice()
                  .sort((a, b) => b.date.localeCompare(a.date))
                  .map((d, i) => (
                    <tr
                      key={d.date}
                      style={{
                        backgroundColor: i % 2 === 0 ? '#0d1117' : '#0d1420',
                        borderBottom: '1px solid #21262d',
                      }}
                    >
                      <td className="px-3 py-1.5" style={{ color: '#8b949e' }}>{d.date}</td>
                      <td className="px-3 py-1.5 text-right font-mono" style={{ color: '#768390' }}>
                        {d.count}건
                      </td>
                      <td className="px-3 py-1.5 text-right font-mono" style={{ color: pnlColor(d.pnl) }}>
                        {fmtPnL(d.pnl)}
                      </td>
                    </tr>
                  ))}
              </tbody>
            </table>
          )}
        </div>
      </section>
    </div>
  )
}
