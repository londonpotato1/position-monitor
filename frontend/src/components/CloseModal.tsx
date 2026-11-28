// ============================================================
// CloseModal - 청산 / 분할청산 확인 모달
// ============================================================

import React, { useState, useEffect, useCallback } from 'react'
import type { CloseModalTarget } from '../types'

interface Props {
  target: CloseModalTarget | null
  onConfirm: (size: number, thresholdPct: number) => void
  onCancel: () => void
}

const PCT_BUTTONS = [25, 50, 75, 100]

export default function CloseModal({ target, onConfirm, onCancel }: Props) {
  const [inputVal, setInputVal] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [thresholdInput, setThresholdInput] = useState('')

  const maxSize = target?.matchedSize ?? target?.size ?? 0

  useEffect(() => {
    if (target) {
      setInputVal(String(maxSize))
      setError(null)
      setThresholdInput('')
    }
  }, [target, maxSize])

  const handlePct = useCallback((pct: number) => {
    const val = (maxSize * pct / 100)
    // 소수점 최대 8자리 (BTC 등 고정밀 코인 수량 보존)
    setInputVal(parseFloat(val.toFixed(8)).toString())
    setError(null)
  }, [maxSize])

  const handleConfirm = () => {
    const val = parseFloat(inputVal)
    if (isNaN(val) || val <= 0) {
      setError('수량을 입력하세요')
      return
    }
    // 부동소수점 오차 허용 (1ppm) -- 100% 버튼 누른 경우 maxSize 일치 통과
    if (val > maxSize * 1.0000001) {
      setError(`최대 수량 초과: ${maxSize.toLocaleString()}`)
      return
    }
    setError(null)
    const thresholdPct = parseFloat(thresholdInput) || 0
    onConfirm(val, thresholdPct)
  }

  const handleKeyDown = (e: React.KeyboardEvent) => {
    if (e.key === 'Enter') handleConfirm()
    if (e.key === 'Escape') onCancel()
  }

  if (!target) return null

  const isGradual = target.type === 'gradual'
  const coin = target.coin ?? target.symbol ?? ''
  const titlePrefix = isGradual ? '분할 청산' : '시장가 청산'

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center"
      style={{ backgroundColor: 'rgba(0,0,0,0.6)' }}
      onClick={(e) => { if (e.target === e.currentTarget) onCancel() }}
    >
      <div
        className="rounded-lg p-5 shadow-2xl w-80"
        style={{ backgroundColor: '#161b22', border: '1px solid #30363d' }}
        onKeyDown={handleKeyDown}
      >
        {/* 제목 */}
        <div className="flex items-center justify-between mb-4">
          <h3 className="text-sm font-semibold" style={{ color: '#e6edf3' }}>
            <span style={{ color: '#f0b90b' }}>{coin}</span>
            {' '}{titlePrefix}
          </h3>
          <button
            onClick={onCancel}
            className="text-xs rounded px-1"
            style={{ color: '#768390' }}
          >
            ✕
          </button>
        </div>

        {/* 정보 */}
        <div className="text-xs space-y-1 mb-4" style={{ color: '#768390' }}>
          {target.spotExchange && (
            <div className="flex justify-between">
              <span>현물</span>
              <span style={{ color: '#adbac7' }}>{target.spotExchange}</span>
            </div>
          )}
          {target.futuresExchange && (
            <div className="flex justify-between">
              <span>선물</span>
              <span style={{ color: '#adbac7' }}>{target.futuresExchange}</span>
            </div>
          )}
          {target.exchange && !target.spotExchange && (
            <div className="flex justify-between">
              <span>거래소</span>
              <span style={{ color: '#adbac7' }}>{target.exchange}</span>
            </div>
          )}
          {target.direction && (
            <div className="flex justify-between">
              <span>방향</span>
              <span style={{ color: target.direction === 'normal' ? '#f85149' : '#3fb950' }}>
                {target.direction === 'normal' ? 'SHORT' : 'LONG'}
              </span>
            </div>
          )}
          <div className="flex justify-between">
            <span>최대 수량</span>
            <span style={{ color: '#adbac7' }}>{maxSize.toLocaleString()}</span>
          </div>
        </div>

        {/* 퍼센트 버튼 */}
        <div className="flex gap-1.5 mb-3">
          {PCT_BUTTONS.map(pct => (
            <button
              key={pct}
              onClick={() => handlePct(pct)}
              className="flex-1 text-xs py-1 rounded font-medium transition-colors"
              style={{
                backgroundColor: '#21262d',
                color: '#adbac7',
                border: '1px solid #30363d',
              }}
            >
              {pct}%
            </button>
          ))}
        </div>

        {/* 수량 입력 */}
        <input
          type="number"
          value={inputVal}
          onChange={(e) => { setInputVal(e.target.value); setError(null) }}
          className="w-full text-sm px-3 py-2 rounded font-mono"
          style={{
            backgroundColor: '#0d1117',
            border: error ? '1px solid #f85149' : '1px solid #30363d',
            color: '#e6edf3',
            outline: 'none',
          }}
          placeholder="수량 입력"
          autoFocus
        />

        {/* 에러 메시지 */}
        <div className="text-xs mt-1 mb-3 h-4" style={{ color: '#f85149' }}>
          {error ?? ''}
        </div>

        {/* 임계값 필드 (헷지쌍 분할 청산 전용 — 미매칭에는 갭 개념 없음) */}
        {isGradual && target.spotExchange && target.futuresExchange && (
          <div className="mb-3">
            <label className="block text-xs mb-1" style={{ color: '#adbac7' }}>
              임계값 (%) — 0 = 즉시 시작
            </label>
            <input
              type="number"
              step="0.01"
              min="0"
              value={thresholdInput}
              onChange={(e) => setThresholdInput(e.target.value)}
              className="w-full text-sm px-3 py-2 rounded font-mono"
              style={{
                backgroundColor: '#0d1117',
                border: '1px solid #30363d',
                color: '#e6edf3',
                outline: 'none',
              }}
              placeholder="0 또는 목표 갭 %"
            />
            {/* 갭 설명 박스 */}
            <div
              className="mt-2 p-2 rounded text-[10px] leading-relaxed"
              style={{
                backgroundColor: '#0d1117',
                border: '1px dashed #30363d',
                color: '#768390',
              }}
            >
              <div style={{ color: '#adbac7', marginBottom: '3px' }}>
                📊 <span style={{ fontWeight: 600 }}>갭</span> = (현물가 − 선물가) / 선물가 × 100
              </div>
              <div>· 현재 갭이 <span style={{ color: '#3fb950' }}>임계값 이상</span>일 때만 주문, 미달 시 대기</div>
              <div>· 오더북의 갭 충족 물량 × <span style={{ color: '#f0b90b' }}>40%</span> 씩 체결 (경쟁자 대비 방어)</div>
              <div>· <span style={{ color: '#f0b90b' }}>예</span>: 임계값 1% 설정 → 현물 101 / 선물 99 (갭 +2%) 도달 시 체결</div>
              <div>· 진행 중 작업은 상단 "진행 중인 작업" 패널에서 확인/정지/취소</div>
            </div>
          </div>
        )}

        {/* 버튼 */}
        <div className="flex gap-2">
          <button
            onClick={onCancel}
            className="flex-1 text-xs py-2 rounded font-medium"
            style={{
              backgroundColor: '#21262d',
              color: '#768390',
              border: '1px solid #30363d',
            }}
          >
            취소
          </button>
          <button
            onClick={handleConfirm}
            className="flex-1 text-xs py-2 rounded font-semibold"
            style={{
              backgroundColor: isGradual ? '#d18a1a' : '#b91c1c',
              color: '#fff',
            }}
          >
            {isGradual ? '분할 청산' : '청산'}
          </button>
        </div>
      </div>
    </div>
  )
}
