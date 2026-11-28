// ============================================================
// PnLDisplay - PnL 값 색상 표시
// ============================================================

import React, { useEffect } from 'react'
import type { FailedExchange } from '../types'
import type { CloseResult } from '../stores/positionStore'

interface Props {
  value: number
  className?: string
  showZero?: boolean
}

export default function PnLDisplay({ value, className = '', showZero = true }: Props) {
  if (!showZero && value === 0) return null

  const isPositive = value > 0
  const isNegative = value < 0

  const color = isPositive
    ? '#3fb950'
    : isNegative
    ? '#f85149'
    : '#768390'

  const sign = isPositive ? '+' : ''
  const formatted = `${sign}${value.toFixed(2)} U`

  return (
    <span
      className={`font-mono tabular-nums ${className}`}
      style={{ color }}
    >
      {formatted}
    </span>
  )
}

// ============================================================
// FailedExchangesBanner - 조회 실패 거래소 배너
// Positions, Hedged, Unmatched 3곳에서 공통 사용
// ============================================================

interface BannerProps {
  exchanges: FailedExchange[]
}

export function FailedExchangesBanner({ exchanges }: BannerProps) {
  if (!exchanges || exchanges.length === 0) return null
  const tooltip = exchanges.map(f => `${f.exchange} (${f.scope}): ${f.error}`).join('\n')
  const names = exchanges.map(f => f.exchange).join(', ')
  return (
    <div
      className="px-3 py-2 mb-3 rounded text-xs"
      style={{
        backgroundColor: '#3d1a1a',
        border: '1px solid #f85149',
        color: '#f85149',
      }}
      title={tooltip}
    >
      &#9888; 조회 실패 거래소: {names}
    </div>
  )
}

// ============================================================
// CloseResultBanner - 청산 결과 배너 (Layout 전역 배치)
// manualAction=true: 빨간 배너 (수동 확인 필요)
// success=true: 녹색 토스트 (3초 자동 사라짐)
// ============================================================

interface CloseResultBannerProps {
  result: CloseResult | null
  onDismiss: () => void
}

export function CloseResultBanner({ result, onDismiss }: CloseResultBannerProps) {
  useEffect(() => {
    if (!result) return
    if (result.success && !result.manualAction) {
      const t = setTimeout(onDismiss, 3000)
      return () => clearTimeout(t)
    }
  }, [result, onDismiss])

  if (!result) return null

  if (result.manualAction) {
    return (
      <div
        className="flex items-start gap-2 px-3 py-2 mb-3 rounded text-xs"
        style={{
          backgroundColor: '#3d1a1a',
          border: '1px solid #b91c1c',
          color: '#fca5a5',
        }}
      >
        <span style={{ flexShrink: 0, fontWeight: 700 }}>수동 확인 필요</span>
        <span style={{ flex: 1, wordBreak: 'break-all' }}>{result.message}</span>
        <button
          onClick={onDismiss}
          style={{ flexShrink: 0, color: '#f87171', fontWeight: 700, lineHeight: 1 }}
          aria-label="닫기"
        >
          ✕
        </button>
      </div>
    )
  }

  return (
    <div
      className="flex items-center gap-2 px-3 py-2 mb-3 rounded text-xs"
      style={{
        backgroundColor: '#0f2a1a',
        border: '1px solid #3fb950',
        color: '#3fb950',
      }}
    >
      <span style={{ flex: 1 }}>&#10003; 청산 완료</span>
      <button
        onClick={onDismiss}
        style={{ flexShrink: 0, color: '#3fb950', fontWeight: 700, lineHeight: 1 }}
        aria-label="닫기"
      >
        ✕
      </button>
    </div>
  )
}
