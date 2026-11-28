// ============================================================
// Settings - 설정
// ============================================================

import React, { useEffect, useState, useCallback } from 'react'
import type { NotificationSettings } from '../types'
import {
  GetNotificationSettings,
  UpdateNotificationSettings,
  TestTelegramNotification,
  TakeSnapshotNow,
  ExportExcel,
  SendDailyReportNow,
  GetGoogleSheetsStatus,
  GetExchangeStatuses,
  GetVoiceAlertEnabled,
  SetVoiceAlertEnabled,
} from '../../wailsjs/go/main/App'

// ============================================================
// Toggle 컴포넌트
// ============================================================

interface ToggleProps {
  checked: boolean
  onChange: (v: boolean) => void
  disabled?: boolean
  label: string
}

function Toggle({ checked, onChange, disabled, label }: ToggleProps) {
  return (
    <button
      role="switch"
      aria-checked={checked}
      aria-label={label}
      onClick={() => !disabled && onChange(!checked)}
      disabled={disabled}
      className="relative inline-flex items-center rounded-full transition-colors disabled:opacity-40 shrink-0"
      style={{
        width: '36px',
        height: '20px',
        backgroundColor: checked ? '#238636' : '#30363d',
      }}
    >
      <span
        className="inline-block rounded-full transition-transform"
        style={{
          width: '14px',
          height: '14px',
          backgroundColor: '#fff',
          transform: checked ? 'translateX(18px)' : 'translateX(3px)',
        }}
      />
    </button>
  )
}

// ============================================================
// 거래소 연결 상태
// ============================================================

interface ExchangeStatus {
  name: string
  connected: boolean
  configured: boolean
}

const KNOWN_EXCHANGES: ExchangeStatus[] = [
  { name: 'Binance', connected: false, configured: false },
  { name: 'Bybit', connected: false, configured: false },
  { name: 'OKX', connected: false, configured: false },
  { name: 'Bitget', connected: false, configured: false },
  { name: 'Upbit', connected: false, configured: false },
  { name: 'Bithumb', connected: false, configured: false },
]

const EXCHANGE_COLORS: Record<string, string> = {
  binance: '#F0B90B',
  bybit: '#F7A600',
  okx: '#ffffff',
  bitget: '#00C0C0',
  upbit: '#0070E0',
  bithumb: '#e84141',
}

function exchangeColor(name: string): string {
  return EXCHANGE_COLORS[name.toLowerCase()] ?? '#8b949e'
}

// ============================================================
// Settings 페이지
// ============================================================

const DEFAULT_NOTIFICATIONS: NotificationSettings = {
  enabled: false,
  onClose: false,
  onRuleTrigger: false,
  onUnmatchedAlert: false,
  dailySummary: false,
  configured: true, // 조회 전에는 경고를 띄우지 않음
}

export default function Settings() {
  const [notif, setNotif] = useState<NotificationSettings>(DEFAULT_NOTIFICATIONS)
  const [exchanges, setExchanges] = useState<ExchangeStatus[]>(KNOWN_EXCHANGES)
  const [loading, setLoading] = useState(false)
  const [saving, setSaving] = useState(false)
  const [testSending, setTestSending] = useState(false)
  const [testResult, setTestResult] = useState<string | null>(null)
  const [saveMsg, setSaveMsg] = useState<string | null>(null)

  // 음성 안내 (텔레그램 스위치와 별개)
  const [voiceOn, setVoiceOn] = useState(true)
  const [voiceMsg, setVoiceMsg] = useState<string | null>(null)

  // 잔고 스냅샷
  const [snapshotAuto, setSnapshotAuto] = useState(true)
  const [snapshotting, setSnapshotting] = useState(false)
  const [snapshotMsg, setSnapshotMsg] = useState<string | null>(null)

  // 내보내기
  const [excelExporting, setExcelExporting] = useState(false)
  const [reportSending, setReportSending] = useState(false)
  const [reportMsg, setReportMsg] = useState<string | null>(null)
  const [sheetsStatus, setSheetsStatus] = useState<boolean | null>(null)

  const fetchSettings = useCallback(async () => {
    setLoading(true)
    try {
      const data = await GetNotificationSettings()
      if (data) setNotif(data as NotificationSettings)

      // 거래소 연결 상태
      const exData = await GetExchangeStatuses()
      if (exData && exData.length > 0) {
        setExchanges(exData.map((ex: { name: string; connected: boolean; configured: boolean }) => ({
          name: ex.name.charAt(0).toUpperCase() + ex.name.slice(1),
          connected: ex.connected,
          configured: ex.configured,
        })))
      }

      // Google Sheets 상태
      const shData = await GetGoogleSheetsStatus()
      setSheetsStatus(shData)
    } finally {
      setLoading(false)
    }
  }, [])

  useEffect(() => {
    fetchSettings()
    GetVoiceAlertEnabled().then(setVoiceOn).catch(e => setVoiceMsg(`실패: ${e}`))
  }, [fetchSettings])

  const handleVoiceChange = async (v: boolean) => {
    setVoiceOn(v)
    setVoiceMsg(null)
    try {
      await SetVoiceAlertEnabled(v)
    } catch (e) {
      setVoiceOn(!v)
      setVoiceMsg(`실패: ${e}`)
    }
  }

  const handleNotifChange = async (updated: NotificationSettings) => {
    setNotif(updated)
    setSaving(true)
    setSaveMsg(null)
    try {
      await UpdateNotificationSettings(updated)
      setSaveMsg('저장됨')
      setTimeout(() => setSaveMsg(null), 2000)
    } finally {
      setSaving(false)
    }
  }

  const handleTestTelegram = async () => {
    if (testSending) return
    setTestSending(true)
    setTestResult(null)
    try {
      await TestTelegramNotification()
      setTestResult('전송 성공')
    } catch (e) {
      setTestResult(`오류: ${e}`)
    } finally {
      setTestSending(false)
      setTimeout(() => setTestResult(null), 3000)
    }
  }

  const handleSnapshotNow = async () => {
    if (snapshotting) return
    setSnapshotting(true)
    setSnapshotMsg(null)
    try {
      await TakeSnapshotNow()
      setSnapshotMsg('스냅샷 저장됨')
    } catch (e) {
      setSnapshotMsg(`실패: ${e}`)
    } finally {
      setSnapshotting(false)
      setTimeout(() => setSnapshotMsg(null), 3000)
    }
  }

  const handleExcelExport = async () => {
    if (excelExporting) return
    setExcelExporting(true)
    try {
      const bytes = await ExportExcel()
      if (bytes) {
        const blob = new Blob([new Uint8Array(bytes)], {
          type: 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet',
        })
        const url = URL.createObjectURL(blob)
        const a = document.createElement('a')
        a.href = url
        a.download = `position_manager_${new Date().toISOString().split('T')[0]}.xlsx`
        a.click()
        URL.revokeObjectURL(url)
      }
    } catch (e) {
      console.error('Excel export failed:', e)
    } finally {
      setExcelExporting(false)
    }
  }

  const handleSendReport = async () => {
    if (reportSending) return
    setReportSending(true)
    setReportMsg(null)
    try {
      await SendDailyReportNow()
      setReportMsg('전송 완료')
    } catch (e) {
      setReportMsg(`실패: ${e}`)
    } finally {
      setReportSending(false)
      setTimeout(() => setReportMsg(null), 3000)
    }
  }

  return (
    <div className="min-h-screen p-4" style={{ backgroundColor: '#0d1117', color: '#e6edf3' }}>
      {/* 헤더 */}
      <div className="flex items-center justify-between mb-4">
        <h1 className="text-sm font-semibold tracking-wide" style={{ color: '#adbac7' }}>
          설정
        </h1>
        <div className="flex items-center gap-2">
          {loading && <span className="text-xs" style={{ color: '#58a6ff' }}>로딩 중...</span>}
          {saving && <span className="text-xs" style={{ color: '#58a6ff' }}>저장 중...</span>}
          {saveMsg && <span className="text-xs" style={{ color: '#3fb950' }}>{saveMsg}</span>}
        </div>
      </div>

      {/* 텔레그램 알림 설정 */}
      <section className="mb-4">
        <div
          className="flex items-center px-3 py-2 rounded-t text-xs font-semibold"
          style={{ backgroundColor: '#161b22', borderBottom: '1px solid #30363d', color: '#e6edf3' }}
        >
          텔레그램 알림
        </div>
        <div
          className="rounded-b"
          style={{ border: '1px solid #30363d', borderTop: 'none', backgroundColor: '#0d1117' }}
        >
          {!notif.configured && (
            <div
              className="px-3 py-2 text-xs"
              style={{ backgroundColor: '#3d1a1a', color: '#f85149', borderBottom: '1px solid #6b1f1f' }}
            >
              채널 미설정 (TELEGRAM_BOT_TOKEN / TELEGRAM_CHAT_ID 없음)
            </div>
          )}

          {/* 알림 활성화 */}
          <div
            className="flex items-center justify-between px-3 py-3"
            style={{ borderBottom: '1px solid #21262d' }}
          >
            <div>
              <p className="text-xs font-semibold" style={{ color: '#e6edf3' }}>알림 활성화</p>
              <p className="text-xs mt-0.5" style={{ color: '#768390' }}>모든 텔레그램 알림 마스터 스위치</p>
            </div>
            <Toggle
              checked={notif.enabled}
              onChange={v => handleNotifChange({ ...notif, enabled: v })}
              label="알림 활성화"
            />
          </div>

          {/* 하위 알림 토글들 */}
          {[
            {
              key: 'onClose' as const,
              label: '청산 완료 알림',
              desc: '포지션이 청산되면 알림 발송',
            },
            {
              key: 'onRuleTrigger' as const,
              label: '규칙 트리거 알림',
              desc: '자동 청산 규칙이 실행되면 알림 발송',
            },
            {
              key: 'onUnmatchedAlert' as const,
              label: '미매칭 경고 알림',
              desc: '미매칭 포지션 발생 시 알림 발송',
            },
            {
              key: 'dailySummary' as const,
              label: '일일 요약 알림',
              desc: '매일 포트폴리오 요약을 알림으로 발송',
            },
          ].map(item => (
            <div
              key={item.key}
              className="flex items-center justify-between px-3 py-2.5"
              style={{ borderBottom: '1px solid #21262d' }}
            >
              <div>
                <p
                  className="text-xs"
                  style={{ color: notif.enabled ? '#adbac7' : '#484f58' }}
                >
                  {item.label}
                </p>
                <p className="text-xs mt-0.5" style={{ color: '#484f58' }}>{item.desc}</p>
              </div>
              <Toggle
                checked={notif[item.key]}
                onChange={v => handleNotifChange({ ...notif, [item.key]: v })}
                disabled={!notif.enabled}
                label={item.label}
              />
            </div>
          ))}

          {/* 음성 안내 — 텔레그램 마스터 스위치로 막지 않음 */}
          <div
            className="flex items-center justify-between px-3 py-2.5"
            style={{ borderBottom: '1px solid #21262d' }}
          >
            <div>
              <p className="text-xs" style={{ color: '#adbac7' }}>음성 안내</p>
              <p className="text-xs mt-0.5" style={{ color: '#484f58' }}>
                알림 켠 포지션이 청산가에 가까워지면 이 맥에서 음성으로 알립니다. 텔레그램 알림이 전송 가능한 동안에만 동작합니다.
              </p>
              {voiceMsg && <p className="text-xs mt-0.5" style={{ color: '#f85149' }}>{voiceMsg}</p>}
            </div>
            <Toggle checked={voiceOn} onChange={handleVoiceChange} label="음성 안내" />
          </div>

          {/* 테스트 메시지 */}
          <div className="px-3 py-3 flex items-center gap-3">
            <button
              onClick={handleTestTelegram}
              disabled={testSending || !notif.enabled}
              className="text-xs px-3 py-1.5 rounded font-medium disabled:opacity-40"
              style={{ backgroundColor: '#1f3f6e', color: '#58a6ff', border: '1px solid #30363d' }}
            >
              {testSending ? '전송 중...' : '테스트 메시지 전송'}
            </button>
            {testResult && (
              <span
                className="text-xs"
                style={{ color: testResult.includes('성공') ? '#3fb950' : '#f85149' }}
              >
                {testResult}
              </span>
            )}
          </div>
        </div>
      </section>

      {/* 잔고 스냅샷 */}
      <section className="mb-4">
        <div
          className="flex items-center px-3 py-2 rounded-t text-xs font-semibold"
          style={{ backgroundColor: '#161b22', borderBottom: '1px solid #30363d', color: '#e6edf3' }}
        >
          잔고 스냅샷
        </div>
        <div
          className="rounded-b"
          style={{ border: '1px solid #30363d', borderTop: 'none', backgroundColor: '#0d1117' }}
        >
          {/* 자동 스냅샷 토글 */}
          <div
            className="flex items-center justify-between px-3 py-3"
            style={{ borderBottom: '1px solid #21262d' }}
          >
            <div>
              <p className="text-xs font-semibold" style={{ color: '#e6edf3' }}>5분 간격 자동 스냅샷</p>
              <p className="text-xs mt-0.5" style={{ color: '#768390' }}>잔고 히스토리 자동 기록</p>
            </div>
            <Toggle
              checked={snapshotAuto}
              onChange={setSnapshotAuto}
              label="자동 스냅샷"
            />
          </div>
          {/* 수동 스냅샷 */}
          <div className="px-3 py-3 flex items-center gap-3">
            <button
              onClick={handleSnapshotNow}
              disabled={snapshotting}
              className="text-xs px-3 py-1.5 rounded font-medium disabled:opacity-40"
              style={{ backgroundColor: '#21262d', color: '#adbac7', border: '1px solid #30363d' }}
            >
              {snapshotting ? '저장 중...' : '수동 스냅샷'}
            </button>
            {snapshotMsg && (
              <span
                className="text-xs"
                style={{ color: snapshotMsg.includes('실패') ? '#f85149' : '#3fb950' }}
              >
                {snapshotMsg}
              </span>
            )}
          </div>
        </div>
      </section>

      {/* 데이터 내보내기 */}
      <section className="mb-4">
        <div
          className="flex items-center px-3 py-2 rounded-t text-xs font-semibold"
          style={{ backgroundColor: '#161b22', borderBottom: '1px solid #30363d', color: '#e6edf3' }}
        >
          데이터 내보내기
        </div>
        <div
          className="rounded-b"
          style={{ border: '1px solid #30363d', borderTop: 'none', backgroundColor: '#0d1117' }}
        >
          {/* 엑셀 내보내기 */}
          <div
            className="flex items-center justify-between px-3 py-2.5"
            style={{ borderBottom: '1px solid #21262d' }}
          >
            <div>
              <p className="text-xs font-semibold" style={{ color: '#e6edf3' }}>엑셀 내보내기</p>
              <p className="text-xs mt-0.5" style={{ color: '#768390' }}>포지션/히스토리 .xlsx 다운로드</p>
            </div>
            <button
              onClick={handleExcelExport}
              disabled={excelExporting}
              className="text-xs px-3 py-1.5 rounded font-medium disabled:opacity-40"
              style={{ backgroundColor: '#21262d', color: '#adbac7', border: '1px solid #30363d' }}
            >
              {excelExporting ? '내보내는 중...' : '다운로드'}
            </button>
          </div>
          {/* Google Sheets */}
          <div
            className="flex items-center justify-between px-3 py-2.5"
            style={{ borderBottom: '1px solid #21262d' }}
          >
            <div>
              <p className="text-xs font-semibold" style={{ color: '#e6edf3' }}>Google Sheets</p>
              <p className="text-xs mt-0.5" style={{ color: '#768390' }}>자동 동기화 연동</p>
            </div>
            <div className="flex items-center gap-2">
              <span
                className="inline-block rounded-full"
                style={{
                  width: '7px',
                  height: '7px',
                  backgroundColor: sheetsStatus === true ? '#3fb950' : '#484f58',
                }}
              />
              <span className="text-xs" style={{ color: '#768390' }}>
                {sheetsStatus === true ? '연결됨' : '미설정'}
              </span>
            </div>
          </div>
          {/* 일일 리포트 수동 전송 */}
          <div className="px-3 py-3 flex items-center gap-3">
            <button
              onClick={handleSendReport}
              disabled={reportSending || !notif.enabled}
              className="text-xs px-3 py-1.5 rounded font-medium disabled:opacity-40"
              style={{ backgroundColor: '#1f3f6e', color: '#58a6ff', border: '1px solid #30363d' }}
            >
              {reportSending ? '전송 중...' : '일일 리포트 전송'}
            </button>
            {reportMsg && (
              <span
                className="text-xs"
                style={{ color: reportMsg.includes('실패') ? '#f85149' : '#3fb950' }}
              >
                {reportMsg}
              </span>
            )}
          </div>
        </div>
      </section>

      {/* 거래소 연결 상태 */}
      <section>
        <div
          className="flex items-center px-3 py-2 rounded-t text-xs font-semibold"
          style={{ backgroundColor: '#161b22', borderBottom: '1px solid #30363d', color: '#e6edf3' }}
        >
          거래소 연결 상태
        </div>
        <div
          className="rounded-b"
          style={{ border: '1px solid #30363d', borderTop: 'none', backgroundColor: '#0d1117' }}
        >
          {exchanges.map((ex, i) => {
            const isLast = i === exchanges.length - 1
            const color = exchangeColor(ex.name)

            return (
              <div
                key={ex.name}
                className="flex items-center justify-between px-3 py-2.5"
                style={{ borderBottom: isLast ? 'none' : '1px solid #21262d' }}
              >
                <span className="text-xs font-semibold" style={{ color }}>
                  {ex.name}
                </span>
                <div className="flex items-center gap-2">
                  <span
                    className="inline-block rounded-full"
                    style={{
                      width: '7px',
                      height: '7px',
                      backgroundColor: ex.connected ? '#3fb950' : ex.configured ? '#d29922' : '#484f58',
                    }}
                  />
                  <span className="text-xs" style={{ color: '#768390' }}>
                    {ex.connected ? '연결됨' : ex.configured ? 'API 설정됨' : '미설정'}
                  </span>
                </div>
              </div>
            )
          })}
        </div>
      </section>
    </div>
  )
}
