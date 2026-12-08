// ============================================================
// UnmatchedTable - 미매칭 포지션 테이블
// ============================================================

import React, { useState, useEffect } from 'react'
import type { HedgedPositionLeg, CloseModalTarget } from '../types'
import { usePositionStore } from '../stores/positionStore'
import { getExchangeColor } from './ExchangeBadge'
import { ALERT_ERROR_STYLE } from './HedgePairTable'
import PnLDisplay from './PnLDisplay'
import CloseModal from './CloseModal'
import { formatQty, formatNotional, positionNotional, legValueUsd, isSmallValue } from './positionDisplay'
import { GetExchangeStatuses } from '../../wailsjs/go/main/App'

type USortKey = 'exchange' | 'marketType' | 'symbol' | 'side' | 'size' | 'notional' | 'pnl'
type USortDir = 'asc' | 'desc'

function getUSortValue(u: HedgedPositionLeg, key: USortKey): string | number | null {
  switch (key) {
    case 'exchange': return u.exchange
    case 'marketType': return u.marketType
    case 'symbol': return u.symbol
    case 'side': return u.side
    case 'size': return u.size
    case 'notional': return u.marketType === 'futures' ? positionNotional(u) : null
    case 'pnl': return u.pnl ?? 0
    default: return 0
  }
}

interface Props {
  unmatched: HedgedPositionLeg[]
}

export default function UnmatchedTable({ unmatched }: Props) {
  const {
    hideSmallUnmatched,
    setHideSmallUnmatched,
    unmatchedTypeFilter,
    setUnmatchedTypeFilter,
    unmatchedExchangeFilter,
    setUnmatchedExchangeFilter,
    closeUnmatched,
    liqAlert,
    liqAlertError,
    setLiqAlert,
  } = usePositionStore()

  const [expanded, setExpanded] = useState(true)
  const [modal, setModal] = useState<CloseModalTarget | null>(null)
  const [closingKeys, setClosingKeys] = useState<Set<string>>(new Set())
  const [uSortKey, setUSortKey] = useState<USortKey>('size')
  const [uSortDir, setUSortDir] = useState<USortDir>('desc')
  const [connectedExchanges, setConnectedExchanges] = useState<string[]>([])
  const [alertToggleError, setAlertToggleError] = useState<string | null>(null)

  // 연결된 거래소 목록 (포지션 없어도 필터 버튼에 표시되도록)
  useEffect(() => {
    let mounted = true
    const fetchExchanges = async () => {
      try {
        const statuses = await GetExchangeStatuses()
        if (!mounted || !statuses) return
        const connected = statuses.filter(s => s.connected).map(s => s.name)
        setConnectedExchanges(connected)
      } catch {
        // 실패 시 빈 배열 유지 (기존 동작과 동일하게 fallback)
      }
    }
    fetchExchanges()
    const interval = setInterval(fetchExchanges, 30000) // 30초마다 재조회
    return () => { mounted = false; clearInterval(interval) }
  }, [])

  const handleUSort = (key: USortKey) => {
    if (uSortKey === key) {
      setUSortDir(uSortDir === 'asc' ? 'desc' : 'asc')
    } else {
      setUSortKey(key)
      setUSortDir(key === 'pnl' || key === 'size' || key === 'notional' ? 'desc' : 'asc')
    }
  }

  if (!unmatched || unmatched.length === 0) return null

  // 정렬 (동일 값일 때 symbol로 안정 정렬)
  const sorted = [...unmatched].sort((a, b) => {
    const va = getUSortValue(a, uSortKey)
    const vb = getUSortValue(b, uSortKey)
    // tiebreaker: exchange + symbol 고정
    const ta = `${a.exchange}_${a.symbol}`
    const tb = `${b.exchange}_${b.symbol}`
    // 규모 '—' (null) 는 방향과 무관하게 맨 뒤
    if (va === null || vb === null) return va === vb ? ta.localeCompare(tb) : va === null ? 1 : -1
    const cmp = typeof va === 'string' ? va.localeCompare(vb as string) : (va as number) - (vb as number)
    const result = uSortDir === 'asc' ? cmp : -cmp
    if (result !== 0) return result
    return ta.localeCompare(tb)
  })

  // 거래소 목록 (미매칭 리스트 ∪ 연결된 거래소) — 포지션 없어도 연결된 거래소는 버튼에 표시
  const exchanges = [...new Set([
    ...sorted.map(u => u.exchange),
    ...connectedExchanges,
  ])].sort()

  // 필터 적용
  let filtered = sorted
  if (unmatchedTypeFilter !== 'all') {
    filtered = filtered.filter(u => u.marketType === unmatchedTypeFilter)
  }
  if (unmatchedExchangeFilter !== 'all') {
    filtered = filtered.filter(u => u.exchange === unmatchedExchangeFilter)
  }
  const beforeSmall = filtered.length
  if (hideSmallUnmatched) {
    filtered = filtered.filter(u => !isSmallValue(legValueUsd(u)))
  }
  const hiddenCount = beforeSmall - filtered.length

  const handleGradualClick = (u: HedgedPositionLeg) => {
    setModal({
      type: 'gradual',
      exchange: u.exchange,
      marketType: u.marketType,
      symbol: u.symbol,
      side: u.side,
      size: u.size,
      coin: u.symbol.replace(/USDT$|BUSD$|USDC$/, ''),
    })
  }

  const handleModalConfirm = async (size: number, _thresholdPct: number) => {
    if (!modal?.exchange) return
    const { exchange, marketType, symbol, side } = modal
    const maxSize = modal.size ?? 0
    const fullClose = maxSize > 0 && size >= maxSize * 0.9999999
    const key = `${exchange}_${marketType}_${symbol}`
    setModal(null)
    setClosingKeys(prev => new Set(prev).add(key))
    try {
      await closeUnmatched(exchange!, marketType!, symbol!, side!, size, fullClose)
    } finally {
      setClosingKeys(prev => { const s = new Set(prev); s.delete(key); return s })
    }
  }

  // 알림 키 = 선물 거래소 + 원시 선물 심볼 (헷지 표와 같은 키·같은 토글)
  const watchByKey = new Map((liqAlert?.keys ?? []).map(k => [`${k.exchange} ${k.symbol}`, k.watch]))
  const toggleAlert = async (exchange: string, symbol: string, enabled: boolean) => {
    setAlertToggleError(null)
    try {
      await setLiqAlert(exchange, symbol, enabled)
    } catch (err) {
      setAlertToggleError(`알림 ${enabled ? 'ON' : 'OFF'} 실패 (${exchange} ${symbol}): ${err}`)
    }
  }

  const filterBtnStyle = (active: boolean) => ({
    backgroundColor: active ? '#1f3f6e' : '#21262d',
    color: active ? '#58a6ff' : '#768390',
    border: '1px solid #30363d',
  })

  return (
    <section className="mb-4">
      {/* 헤더 */}
      <div
        className="flex flex-wrap items-center gap-1.5 px-3 py-2 rounded-t text-xs"
        style={{ backgroundColor: '#161b22', borderBottom: '1px solid #30363d' }}
      >
        {/* 접기/펼치기 */}
        <button
          onClick={() => setExpanded(!expanded)}
          className="font-semibold flex items-center gap-1"
          style={{ color: '#e6edf3' }}
        >
          <span style={{ fontSize: 10 }}>{expanded ? '▼' : '▶'}</span>
          미매칭 ({filtered.length}건{hiddenCount > 0 ? `, ${hiddenCount}건 숨김` : ''})
        </button>

        {/* 타입 필터 */}
        <div className="flex gap-1 ml-2">
          {(['all', 'spot', 'futures'] as const).map(t => (
            <button
              key={t}
              onClick={() => setUnmatchedTypeFilter(t)}
              className="px-2 py-0.5 rounded text-xs"
              style={filterBtnStyle(unmatchedTypeFilter === t)}
            >
              {t === 'all' ? '전체' : t === 'spot' ? '현물' : '선물'}
            </button>
          ))}
        </div>

        {/* 거래소 필터 */}
        <div className="flex gap-1">
          {['all', ...exchanges].map(ex => (
            <button
              key={ex}
              onClick={() => setUnmatchedExchangeFilter(ex)}
              className="px-2 py-0.5 rounded text-xs"
              style={filterBtnStyle(unmatchedExchangeFilter === ex)}
            >
              {ex === 'all' ? '전체' : ex}
            </button>
          ))}
        </div>

        {/* 소액 가리기 */}
        <button
          onClick={() => setHideSmallUnmatched(!hideSmallUnmatched)}
          className="px-2 py-0.5 rounded text-xs ml-auto"
          style={filterBtnStyle(hideSmallUnmatched)}
        >
          {hideSmallUnmatched ? '소액 표시' : '소액 가리기'}
        </button>
      </div>

      {/* 청산/변동 알림: 조회 실패, 토글 실패, 전달 불가 */}
      {liqAlertError && (
        <div className="px-3 py-1.5 text-xs" style={ALERT_ERROR_STYLE}>알림 상태 조회 실패: {liqAlertError}</div>
      )}
      {alertToggleError && (
        <div className="px-3 py-1.5 text-xs" style={ALERT_ERROR_STYLE}>{alertToggleError}</div>
      )}
      {liqAlert && !liqAlert.deliverable && liqAlert.keys.length > 0 && (
        <div className="px-3 py-1.5 text-xs font-semibold" style={ALERT_ERROR_STYLE}>알림 미전송: {liqAlert.reason}</div>
      )}

      {/* 테이블 (접기 가능) */}
      {expanded && (
        <div className="overflow-x-auto rounded-b" style={{ border: '1px solid #30363d', borderTop: 'none' }}>
          <table className="w-full text-xs" style={{ backgroundColor: '#0d1117' }}>
            <thead>
              <tr style={{ backgroundColor: '#161b22', color: '#768390' }}>
                {([
                  ['exchange', '거래소', 'text-left'],
                  ['marketType', '타입', 'text-left'],
                  ['symbol', '심볼', 'text-left'],
                  ['side', '방향', 'text-center'],
                  ['size', '수량', 'text-right'],
                  ['notional', '포지션 규모 (USDT)', 'text-right'],
                  ['pnl', 'PnL', 'text-right'],
                ] as [USortKey, string, string][]).map(([key, label, align]) => (
                  <th
                    key={key}
                    className={`px-3 py-2 ${align} font-medium cursor-pointer select-none hover:text-white transition-colors`}
                    onClick={() => handleUSort(key)}
                  >
                    {label}
                    {uSortKey === key && (
                      <span className="ml-0.5 text-[10px]">{uSortDir === 'asc' ? '▲' : '▼'}</span>
                    )}
                  </th>
                ))}
                <th className="px-3 py-2 text-left font-medium">알림</th>
                <th className="px-3 py-2 text-right font-medium"></th>
              </tr>
            </thead>
            <tbody>
              {filtered.map((u, i) => {
                const typeLabel = u.marketType === 'spot' ? '현물' : '선물'
                const sideLabel = u.side === 'holding' ? '보유' : u.side === 'long' ? 'LONG' : 'SHORT'
                const sideColor = u.side === 'long' ? '#3fb950' : u.side === 'short' ? '#f85149' : '#adbac7'
                const key = `${u.exchange}_${u.marketType}_${u.symbol}`
                const isClosing = closingKeys.has(key)
                const hasPnl = u.marketType === 'futures' && u.pnl != null
                const rowBg = i % 2 === 0 ? '#0d1117' : '#0d1420'
                const alertWatch = watchByKey.get(`${u.exchange} ${u.symbol}`) // undefined = OFF
                const alertOn = alertWatch !== undefined
                const alertSupported = !!liqAlert?.supportedExchanges.includes(u.exchange)

                return (
                  <tr
                    key={key}
                    style={{ backgroundColor: rowBg, borderBottom: '1px solid #21262d' }}
                    className="hover:brightness-110 transition-all"
                  >
                    <td className="px-3 py-2">
                      <span style={{ color: getExchangeColor(u.exchange), fontWeight: 600 }}>
                        {u.exchange}
                      </span>
                    </td>
                    <td className="px-3 py-2" style={{ color: '#768390' }}>
                      {typeLabel}
                    </td>
                    <td className="px-3 py-2 font-semibold" style={{ color: '#e6edf3' }}>
                      {u.symbol}
                      {u.tradFi && (
                        <span
                          className="ml-1.5 px-1 py-px rounded text-[10px] font-medium whitespace-nowrap"
                          style={{ backgroundColor: '#3d2e00', color: '#d29922' }}
                          title="주식·원자재·외환 등 비암호 선물 — 같은 이름 코인과 짝짓지 않음"
                        >
                          주식
                        </span>
                      )}
                    </td>
                    <td className="px-3 py-2 text-center font-semibold" style={{ color: sideColor }}>
                      {sideLabel}
                    </td>
                    <td className="px-3 py-2 text-right font-mono" style={{ color: '#adbac7' }}>
                      <div>{formatQty(u.size)}</div>
                      {u.markPrice > 0 && (
                        <div className="text-[10px]" style={{ color: '#484f58' }}>
                          ${(u.size * u.markPrice).toLocaleString(undefined, { maximumFractionDigits: 0 })}
                        </div>
                      )}
                    </td>
                    <td className="px-3 py-2 text-right font-mono whitespace-nowrap" style={{ color: '#adbac7' }}>
                      {formatNotional(u.marketType === 'futures' ? positionNotional(u) : null)}
                    </td>
                    <td className="px-3 py-2 text-right">
                      {hasPnl ? <PnLDisplay value={u.pnl} /> : <span style={{ color: '#484f58' }}>-</span>}
                    </td>
                    <td className="px-3 py-2 whitespace-nowrap">
                      {u.marketType === 'futures' && (
                        <>
                          <button
                            disabled={!alertSupported}
                            onClick={() => toggleAlert(u.exchange, u.symbol, !alertOn)}
                            className="px-2 py-0.5 rounded text-xs disabled:opacity-40"
                            style={{
                              backgroundColor: alertOn ? '#1f3f6e' : '#21262d',
                              color: alertOn ? '#58a6ff' : '#768390',
                              border: '1px solid #30363d',
                            }}
                          >
                            {!liqAlert ? '-' : !alertSupported ? '알림 미지원' : alertOn ? '알림 ON' : '알림 OFF'}
                          </button>
                          {liqAlert?.deliverable && alertWatch && alertWatch !== 'ok' && alertWatch !== '확인 중' && (
                            <span className="ml-1.5" style={{ color: '#d29922' }}>{alertWatch}</span>
                          )}
                        </>
                      )}
                    </td>
                    <td className="px-3 py-2 text-right">
                      <button
                        disabled={isClosing}
                        onClick={() => handleGradualClick(u)}
                        className="px-2 py-0.5 rounded text-xs font-semibold disabled:opacity-40"
                        style={{ backgroundColor: '#b91c1c', color: '#fff' }}
                      >
                        {isClosing ? '...' : '청산'}
                      </button>
                    </td>
                  </tr>
                )
              })}
              {filtered.length === 0 && (
                <tr>
                  <td colSpan={9} className="px-3 py-4 text-center" style={{ color: '#768390' }}>
                    표시할 항목이 없습니다
                  </td>
                </tr>
              )}
            </tbody>
          </table>
        </div>
      )}

      <CloseModal
        target={modal}
        onConfirm={handleModalConfirm}
        onCancel={() => setModal(null)}
      />
    </section>
  )
}
