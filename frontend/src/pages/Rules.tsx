// ============================================================
// Rules - 자동 청산 규칙 관리
// ============================================================

import React, { useEffect, useState, useCallback } from 'react'
import type { AutoRule } from '../types'
import {
  GetAutoRules,
  ToggleAutoRule,
  DeleteAutoRule,
  UpdateAutoRule,
  CreateAutoRule,
} from '../../wailsjs/go/main/App'

// ============================================================
// 상수 옵션
// ============================================================

const CONDITION_TYPES = [
  { value: 'pnl_percent', label: 'PnL (%)', unit: '%', desc: '미실현 손익률' },
  { value: 'pnl_usd', label: 'PnL (USD)', unit: '$', desc: '미실현 손익 (달러)' },
  { value: 'funding_rate', label: '펀딩비 (%)', unit: '%', desc: 'Binance/Bybit 현재 펀딩비' },
  { value: 'hold_time', label: '보유 시간 (h)', unit: 'h', desc: '포지션 보유 시간 (시간 단위)' },
  { value: 'trailing_stop', label: '트레일링 스탑 (%)', unit: '%', desc: '최고 PnL에서 하락한 비율' },
]

const OPERATORS = [
  { value: 'gte', label: '≥ 이상' },
  { value: 'lte', label: '≤ 이하' },
]

const ACTIONS = [
  { value: 'close', label: '청산' },
  { value: 'alert', label: '알림' },
  { value: 'close_and_alert', label: '청산+알림' },
]

// ============================================================
// 빈 규칙 초기값
// ============================================================

function emptyRule(): Omit<AutoRule, 'id' | 'createdAt' | 'lastTriggered' | 'triggerCount'> {
  return {
    name: '',
    coin: '',
    conditionType: 'pnl_usd',
    operator: 'lte',
    threshold: 0,
    action: 'close_and_alert',
    enabled: true,
  }
}

// ============================================================
// 규칙 카드
// ============================================================

interface RuleCardProps {
  rule: AutoRule
  onToggle: (id: number, enabled: boolean) => void
  onEdit: (rule: AutoRule) => void
  onDelete: (id: number) => void
}

function conditionLabel(rule: AutoRule): string {
  const condType = CONDITION_TYPES.find(c => c.value === rule.conditionType)
  const cond = condType?.label ?? rule.conditionType
  const op = OPERATORS.find(o => o.value === rule.operator)?.label ?? rule.operator
  const unit = condType?.unit ?? ''
  const prefix = unit === '$' ? '$' : ''
  const suffix = unit !== '$' ? unit : ''
  return `${cond} ${op} ${prefix}${rule.threshold.toLocaleString(undefined, { maximumFractionDigits: 2 })}${suffix}`
}

function actionLabel(action: string): string {
  return ACTIONS.find(a => a.value === action)?.label ?? action
}

function actionColor(action: string): string {
  if (action === 'close') return '#f85149'
  if (action === 'alert') return '#58a6ff'
  return '#d29922'
}

function fmtDate(ts: string): string {
  if (!ts) return '-'
  return ts.slice(0, 10)
}

function RuleCard({ rule, onToggle, onEdit, onDelete }: RuleCardProps) {
  const [toggling, setToggling] = useState(false)

  const handleToggle = async () => {
    if (toggling) return
    setToggling(true)
    try {
      await onToggle(rule.id, !rule.enabled)
    } finally {
      setToggling(false)
    }
  }

  return (
    <div
      className="rounded px-3 py-3"
      style={{
        backgroundColor: '#161b22',
        border: `1px solid ${rule.enabled ? '#30363d' : '#21262d'}`,
        opacity: rule.enabled ? 1 : 0.65,
      }}
    >
      <div className="flex items-start justify-between gap-2">
        {/* 제목 + 상태 */}
        <div className="flex items-center gap-2 min-w-0">
          <span className="text-xs font-semibold truncate" style={{ color: '#e6edf3' }}>
            {rule.name || `규칙 #${rule.id}`}
          </span>
          <span
            className="text-xs px-1.5 py-0.5 rounded shrink-0"
            style={{
              backgroundColor: rule.enabled ? '#0d2d1a' : '#21262d',
              color: rule.enabled ? '#3fb950' : '#768390',
            }}
          >
            {rule.enabled ? '활성' : '비활성'}
          </span>
        </div>

        {/* 액션 버튼들 */}
        <div className="flex items-center gap-1.5 shrink-0">
          {/* 토글 스위치 */}
          <button
            onClick={handleToggle}
            disabled={toggling}
            aria-label={rule.enabled ? '비활성화' : '활성화'}
            className="relative inline-flex items-center rounded-full transition-colors disabled:opacity-40"
            style={{
              width: '32px',
              height: '18px',
              backgroundColor: rule.enabled ? '#238636' : '#30363d',
            }}
          >
            <span
              className="inline-block rounded-full transition-transform"
              style={{
                width: '12px',
                height: '12px',
                backgroundColor: '#fff',
                transform: rule.enabled ? 'translateX(16px)' : 'translateX(3px)',
              }}
            />
          </button>

          <button
            onClick={() => onEdit(rule)}
            className="text-xs px-2 py-1 rounded"
            style={{ backgroundColor: '#21262d', color: '#8b949e', border: '1px solid #30363d' }}
          >
            수정
          </button>
          <button
            onClick={() => onDelete(rule.id)}
            className="text-xs px-2 py-1 rounded"
            style={{ backgroundColor: '#3d1a1a', color: '#f85149', border: '1px solid #6b1f1f' }}
          >
            삭제
          </button>
        </div>
      </div>

      {/* 조건 정보 */}
      <div className="mt-2 space-y-1 text-xs" style={{ color: '#768390' }}>
        <div className="flex gap-4">
          <span>
            조건:{' '}
            <span style={{ color: '#adbac7' }}>{conditionLabel(rule)}</span>
          </span>
          <span>
            대상:{' '}
            <span style={{ color: '#adbac7' }}>{rule.coin || '* (전체)'}</span>
          </span>
          <span>
            액션:{' '}
            <span style={{ color: actionColor(rule.action) }}>{actionLabel(rule.action)}</span>
          </span>
        </div>
        <div className="flex gap-4" style={{ color: '#484f58' }}>
          <span>트리거: {rule.triggerCount}회</span>
          {rule.lastTriggered && <span>마지막: {fmtDate(rule.lastTriggered)}</span>}
          {rule.createdAt && <span>생성: {fmtDate(rule.createdAt)}</span>}
        </div>
      </div>
    </div>
  )
}

// ============================================================
// 규칙 모달 (생성/수정)
// ============================================================

interface RuleModalProps {
  initial: Partial<AutoRule>
  onSave: (data: Omit<AutoRule, 'id' | 'createdAt' | 'lastTriggered' | 'triggerCount'>) => void
  onCancel: () => void
}

function RuleModal({ initial, onSave, onCancel }: RuleModalProps) {
  const [form, setForm] = useState(() => ({
    ...emptyRule(),
    ...initial,
  }))

  const handleSubmit = () => {
    if (!form.name.trim()) {
      alert('규칙 이름을 입력하세요.')
      return
    }
    onSave(form)
  }

  const handleKeyDown = (e: React.KeyboardEvent) => {
    if (e.key === 'Escape') onCancel()
  }

  const inputStyle: React.CSSProperties = {
    backgroundColor: '#0d1117',
    border: '1px solid #30363d',
    color: '#e6edf3',
    outline: 'none',
  }

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center"
      style={{ backgroundColor: 'rgba(0,0,0,0.6)' }}
      onClick={e => { if (e.target === e.currentTarget) onCancel() }}
    >
      <div
        className="rounded-lg p-5 shadow-2xl w-80 space-y-3"
        style={{ backgroundColor: '#161b22', border: '1px solid #30363d' }}
        onKeyDown={handleKeyDown}
      >
        {/* 제목 */}
        <div className="flex items-center justify-between">
          <h3 className="text-sm font-semibold" style={{ color: '#e6edf3' }}>
            {initial.id ? '규칙 수정' : '새 규칙'}
          </h3>
          <button onClick={onCancel} className="text-xs px-1" style={{ color: '#768390' }}>✕</button>
        </div>

        {/* 이름 */}
        <div className="space-y-1">
          <label className="text-xs" style={{ color: '#768390' }}>이름</label>
          <input
            type="text"
            value={form.name}
            onChange={e => setForm(f => ({ ...f, name: e.target.value }))}
            placeholder="규칙 이름"
            autoFocus
            className="w-full text-xs px-2 py-1.5 rounded"
            style={inputStyle}
          />
        </div>

        {/* 대상 코인 */}
        <div className="space-y-1">
          <label className="text-xs" style={{ color: '#768390' }}>대상 코인 (비워두면 전체)</label>
          <input
            type="text"
            value={form.coin}
            onChange={e => setForm(f => ({ ...f, coin: e.target.value.toUpperCase() }))}
            placeholder="BTC  (비워두면 전체)"
            className="w-full text-xs px-2 py-1.5 rounded"
            style={inputStyle}
          />
        </div>

        {/* 조건 */}
        <div className="space-y-1">
          <label className="text-xs" style={{ color: '#768390' }}>조건</label>
          <div className="flex gap-1.5">
            <select
              value={form.conditionType}
              onChange={e => setForm(f => ({ ...f, conditionType: e.target.value }))}
              className="flex-1 text-xs px-2 py-1.5 rounded"
              style={inputStyle}
            >
              {CONDITION_TYPES.map(c => (
                <option key={c.value} value={c.value}>{c.label}</option>
              ))}
            </select>
            <select
              value={form.operator}
              onChange={e => setForm(f => ({ ...f, operator: e.target.value }))}
              className="text-xs px-2 py-1.5 rounded w-20"
              style={inputStyle}
            >
              {OPERATORS.map(o => (
                <option key={o.value} value={o.value}>{o.label}</option>
              ))}
            </select>
            <input
              type="number"
              value={form.threshold}
              onChange={e => setForm(f => ({ ...f, threshold: parseFloat(e.target.value) || 0 }))}
              placeholder="0"
              className="w-20 text-xs px-2 py-1.5 rounded font-mono"
              style={inputStyle}
            />
          </div>
          {(() => {
            const desc = CONDITION_TYPES.find(c => c.value === form.conditionType)?.desc
            return desc ? (
              <p className="text-xs" style={{ color: '#484f58' }}>{desc}</p>
            ) : null
          })()}
        </div>

        {/* 액션 */}
        <div className="space-y-1">
          <label className="text-xs" style={{ color: '#768390' }}>액션</label>
          <select
            value={form.action}
            onChange={e => setForm(f => ({ ...f, action: e.target.value }))}
            className="w-full text-xs px-2 py-1.5 rounded"
            style={inputStyle}
          >
            {ACTIONS.map(a => (
              <option key={a.value} value={a.value}>{a.label}</option>
            ))}
          </select>
        </div>

        {/* 활성 토글 */}
        <div className="flex items-center gap-2">
          <button
            onClick={() => setForm(f => ({ ...f, enabled: !f.enabled }))}
            aria-label="활성화 토글"
            className="relative inline-flex items-center rounded-full transition-colors"
            style={{
              width: '32px',
              height: '18px',
              backgroundColor: form.enabled ? '#238636' : '#30363d',
            }}
          >
            <span
              className="inline-block rounded-full transition-transform"
              style={{
                width: '12px',
                height: '12px',
                backgroundColor: '#fff',
                transform: form.enabled ? 'translateX(16px)' : 'translateX(3px)',
              }}
            />
          </button>
          <span className="text-xs" style={{ color: '#8b949e' }}>
            {form.enabled ? '활성화됨' : '비활성화됨'}
          </span>
        </div>

        {/* 저장/취소 */}
        <div className="flex gap-2 pt-1">
          <button
            onClick={onCancel}
            className="flex-1 text-xs py-2 rounded font-medium"
            style={{ backgroundColor: '#21262d', color: '#768390', border: '1px solid #30363d' }}
          >
            취소
          </button>
          <button
            onClick={handleSubmit}
            className="flex-1 text-xs py-2 rounded font-semibold"
            style={{ backgroundColor: '#238636', color: '#fff' }}
          >
            저장
          </button>
        </div>
      </div>
    </div>
  )
}

// ============================================================
// Rules 페이지
// ============================================================

export default function Rules() {
  const [rules, setRules] = useState<AutoRule[]>([])
  const [loading, setLoading] = useState(false)
  const [modal, setModal] = useState<Partial<AutoRule> | null>(null)
  const [error, setError] = useState<string | null>(null)

  const fetchRules = useCallback(async () => {
    setLoading(true)
    setError(null)
    try {
      const data = await GetAutoRules()
      if (data) setRules(data as AutoRule[])
    } catch (err) {
      setError(String(err))
    } finally {
      setLoading(false)
    }
  }, [])

  useEffect(() => {
    fetchRules()
  }, [fetchRules])

  const handleToggle = async (id: number, enabled: boolean) => {
    await ToggleAutoRule(id, enabled)
    await fetchRules()
  }

  const handleDelete = async (id: number) => {
    const confirmed = window.confirm('이 규칙을 삭제하시겠습니까?')
    if (!confirmed) return
    await DeleteAutoRule(id)
    await fetchRules()
  }

  const handleSave = async (data: Omit<AutoRule, 'id' | 'createdAt' | 'lastTriggered' | 'triggerCount'>) => {
    if (modal && 'id' in modal && modal.id) {
      await UpdateAutoRule({ ...modal, ...data } as AutoRule)
    } else {
      await CreateAutoRule(data as AutoRule)
    }
    setModal(null)
    await fetchRules()
  }

  return (
    <div className="min-h-screen p-4" style={{ backgroundColor: '#0d1117', color: '#e6edf3' }}>
      {/* 헤더 */}
      <div className="flex items-center justify-between mb-4">
        <h1 className="text-sm font-semibold tracking-wide" style={{ color: '#adbac7' }}>
          자동 청산 규칙
        </h1>
        <div className="flex items-center gap-2">
          {loading && <span className="text-xs" style={{ color: '#58a6ff' }}>로딩 중...</span>}
          <button
            onClick={() => setModal({})}
            className="text-xs px-3 py-1.5 rounded font-semibold"
            style={{ backgroundColor: '#238636', color: '#fff' }}
          >
            + 새 규칙
          </button>
        </div>
      </div>

      {/* 에러 배너 */}
      {error && (
        <div
          className="text-xs px-3 py-2 rounded mb-3"
          style={{ backgroundColor: '#3d1a1a', color: '#f85149', border: '1px solid #6b1f1f' }}
        >
          오류: {error}
        </div>
      )}

      {/* 규칙 목록 */}
      {rules.length === 0 && !loading ? (
        <div
          className="flex flex-col items-center justify-center py-16 rounded"
          style={{ backgroundColor: '#161b22', border: '1px solid #30363d', color: '#768390' }}
        >
          <p className="text-xs mb-3">설정된 규칙이 없습니다</p>
          <button
            onClick={() => setModal({})}
            className="text-xs px-3 py-1.5 rounded"
            style={{ backgroundColor: '#21262d', color: '#58a6ff', border: '1px solid #30363d' }}
          >
            첫 규칙 만들기
          </button>
        </div>
      ) : (
        <div className="space-y-2">
          {rules.map(rule => (
            <RuleCard
              key={rule.id}
              rule={rule}
              onToggle={handleToggle}
              onEdit={r => setModal(r)}
              onDelete={handleDelete}
            />
          ))}
        </div>
      )}

      {/* 모달 */}
      {modal !== null && (
        <RuleModal
          initial={modal}
          onSave={handleSave}
          onCancel={() => setModal(null)}
        />
      )}
    </div>
  )
}
