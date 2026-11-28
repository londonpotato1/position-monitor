// ============================================================
// FuturesPairTable - 선물-선물 헷지 페어 테이블
// ============================================================

import React, { useState } from 'react'
import type { HedgedPositionPair, CloseModalTarget } from '../types'
import { usePositionStore } from '../stores/positionStore'
import { getExchangeColor } from './ExchangeBadge'
import PnLDisplay from './PnLDisplay'
import CloseModal from './CloseModal'
import { formatQty } from './positionDisplay'

interface Props {
  pairs: HedgedPositionPair[]
}

export default function FuturesPairTable({ pairs }: Props) {
  const { closePair } = usePositionStore()
  const [modal, setModal] = useState<CloseModalTarget | null>(null)
  const [closingIds, setClosingIds] = useState<Set<string>>(new Set())

  const ffPairs = pairs.filter(p => p.pairType === 'futures_futures')
  if (ffPairs.length === 0) return null

  const totalPnl = ffPairs.reduce((sum, p) => sum + (p.futuresPnl ?? 0), 0)

  const handleCloseClick = (p: HedgedPositionPair) => {
    setModal({
      type: 'gradual',
      pairId: p.pairId,
      coin: p.coin,
      matchedSize: p.matchedSize,
      spotExchange: (p.longLeg ?? p.spotLeg)?.exchange,
      futuresExchange: (p.shortLeg ?? p.futuresLeg)?.exchange,
      direction: p.direction,
    })
  }

  const handleModalConfirm = async (size: number, thresholdPct: number) => {
    if (!modal?.pairId) return
    const id = modal.pairId
    const maxSize = modal.matchedSize ?? modal.size ?? 0
    const fullClose = maxSize > 0 && size >= maxSize * 0.9999999
    setModal(null)
    setClosingIds(prev => new Set(prev).add(id))
    try {
      await closePair(id, size, fullClose, thresholdPct)
    } finally {
      setClosingIds(prev => { const s = new Set(prev); s.delete(id); return s })
    }
  }

  return (
    <section className="mb-4">
      {/* 헤더 */}
      <div
        className="flex items-center gap-2 px-3 py-2 rounded-t text-xs"
        style={{ backgroundColor: '#161b22', borderBottom: '1px solid #30363d' }}
      >
        <span className="font-semibold" style={{ color: '#e6edf3' }}>
          선선 헷지 쌍 ({ffPairs.length})
        </span>
        <span className="ml-auto font-mono text-xs" style={{ color: '#768390' }}>
          합산 PnL: <PnLDisplay value={totalPnl} />
        </span>
      </div>

      {/* 테이블 */}
      <div className="overflow-x-auto rounded-b" style={{ border: '1px solid #30363d', borderTop: 'none' }}>
        <table className="w-full text-xs" style={{ backgroundColor: '#0d1117' }}>
          <thead>
            <tr style={{ backgroundColor: '#161b22', color: '#768390' }}>
              <th className="px-3 py-2 text-left font-medium">코인</th>
              <th className="px-3 py-2 text-left font-medium">롱거래소</th>
              <th className="px-3 py-2 text-right font-medium">롱수량</th>
              <th className="px-3 py-2 text-left font-medium">숏거래소</th>
              <th className="px-3 py-2 text-right font-medium">숏수량</th>
              <th className="px-3 py-2 text-right font-medium">매칭수량</th>
              <th className="px-3 py-2 text-right font-medium">합산PnL</th>
              <th className="px-3 py-2 text-right font-medium"></th>
            </tr>
          </thead>
          <tbody>
            {ffPairs.map((p, i) => {
              const longLeg = p.longLeg ?? p.spotLeg
              const shortLeg = p.shortLeg ?? p.futuresLeg
              const isClosing = closingIds.has(p.pairId)
              const rowBg = i % 2 === 0 ? '#0d1117' : '#0d1420'

              return (
                <tr
                  key={p.pairId}
                  style={{ backgroundColor: rowBg, borderBottom: '1px solid #21262d' }}
                  className="hover:brightness-110 transition-all"
                >
                  <td className="px-3 py-2 font-semibold" style={{ color: '#e6edf3' }}>
                    {p.coin}
                    {longLeg?.tradFi && (
                      <span
                        className="ml-1.5 px-1 py-px rounded text-[10px] font-medium whitespace-nowrap"
                        style={{ backgroundColor: '#3d2e00', color: '#d29922' }}
                        title="주식·원자재·외환 등 비암호 선물 — 같은 이름 코인과 짝짓지 않음"
                      >
                        주식
                      </span>
                    )}
                  </td>
                  <td className="px-3 py-2">
                    <span style={{ color: getExchangeColor(longLeg?.exchange ?? ''), fontWeight: 600 }}>
                      {longLeg?.exchange ?? '-'}
                    </span>
                  </td>
                  <td className="px-3 py-2 text-right font-mono" style={{ color: '#3fb950' }}>
                    {formatQty(longLeg?.size ?? 0)}
                  </td>
                  <td className="px-3 py-2">
                    <span style={{ color: getExchangeColor(shortLeg?.exchange ?? ''), fontWeight: 600 }}>
                      {shortLeg?.exchange ?? '-'}
                    </span>
                  </td>
                  <td className="px-3 py-2 text-right font-mono" style={{ color: '#f85149' }}>
                    {formatQty(shortLeg?.size ?? 0)}
                  </td>
                  <td className="px-3 py-2 text-right font-mono" style={{ color: '#adbac7' }}>
                    {formatQty(p.matchedSize)}
                  </td>
                  <td className="px-3 py-2 text-right">
                    <PnLDisplay value={p.futuresPnl ?? 0} />
                  </td>
                  <td className="px-3 py-2 text-right">
                    <button
                      disabled={isClosing}
                      onClick={() => handleCloseClick(p)}
                      className="px-2 py-0.5 rounded text-xs font-semibold disabled:opacity-40"
                      style={{ backgroundColor: '#b91c1c', color: '#fff' }}
                    >
                      {isClosing ? '...' : '청산'}
                    </button>
                  </td>
                </tr>
              )
            })}
          </tbody>
        </table>
      </div>

      <CloseModal
        target={modal}
        onConfirm={handleModalConfirm}
        onCancel={() => setModal(null)}
      />
    </section>
  )
}
