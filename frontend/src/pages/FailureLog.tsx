import { useEffect, useMemo, useState } from 'react'
import { GetFailureLogs, ClearFailureLogs } from '../../wailsjs/go/main/App'

const REFRESH_INTERVAL_MS = 5000

interface FailureEntry {
  level: string
  component: string
  exchange: string
  message: string
  error: string
  details: string
  count: number
  firstAt: string
  lastAt: string
}

function fmtTime(iso: string): string {
  const d = new Date(iso)
  return Number.isNaN(d.getTime()) ? '-' : d.toLocaleTimeString('ko-KR', { hour12: false })
}

const cell: React.CSSProperties = { padding: '6px 10px', verticalAlign: 'top', borderBottom: '1px solid #21262d' }

export default function FailureLog() {
  const [entries, setEntries] = useState<FailureEntry[]>([])
  const [error, setError] = useState<string | null>(null)
  const [exchange, setExchange] = useState('all')
  const [query, setQuery] = useState('')

  const load = async () => {
    try {
      setEntries(((await GetFailureLogs()) as unknown as FailureEntry[] | null) ?? [])
      setError(null)
    } catch (err) {
      setError(String(err))
    }
  }

  useEffect(() => {
    load()
    const id = setInterval(load, REFRESH_INTERVAL_MS)
    return () => clearInterval(id)
  }, [])

  const exchanges = useMemo(
    () => [...new Set(entries.map(e => e.exchange).filter(Boolean))].sort(),
    [entries],
  )

  const q = query.trim().toLowerCase()
  const shown = entries.filter(e =>
    (exchange === 'all' || e.exchange === exchange) &&
    (!q || `${e.message} ${e.error} ${e.details} ${e.component}`.toLowerCase().includes(q)),
  )

  const clear = async () => {
    await ClearFailureLogs()
    await load()
  }

  return (
    <div className="min-h-screen p-4" style={{ backgroundColor: '#0d1117', color: '#e6edf3' }}>
      <div className="flex items-center justify-between mb-3">
        <h1 className="text-sm font-semibold tracking-wide" style={{ color: '#adbac7' }}>
          실패 로그 <span style={{ color: '#484f58', fontWeight: 400 }}>({shown.length}/{entries.length})</span>
        </h1>
        <div className="flex items-center gap-2">
          <select
            value={exchange}
            onChange={e => setExchange(e.target.value)}
            style={{ backgroundColor: '#21262d', color: '#e6edf3', border: '1px solid #30363d', borderRadius: 4, fontSize: 12, padding: '4px 8px' }}
          >
            <option value="all">전체 거래소</option>
            {exchanges.map(x => <option key={x} value={x}>{x}</option>)}
          </select>
          <input
            value={query}
            onChange={e => setQuery(e.target.value)}
            placeholder="검색"
            style={{ backgroundColor: '#0d1117', color: '#e6edf3', border: '1px solid #30363d', borderRadius: 4, fontSize: 12, padding: '4px 8px', width: 160 }}
          />
          <button
            onClick={clear}
            style={{ backgroundColor: '#21262d', color: '#768390', border: '1px solid #30363d', borderRadius: 4, fontSize: 12, padding: '4px 12px', cursor: 'pointer' }}
          >
            비우기
          </button>
        </div>
      </div>

      <p className="text-xs mb-3" style={{ color: '#484f58' }}>
        API 호출 실패 등 경고(WARN)·오류(ERROR) 로그입니다. 같은 실패는 한 줄로 묶고 횟수를 셉니다. 앱을 끄면 사라집니다.
      </p>

      {error && (
        <div className="text-xs px-3 py-2 rounded mb-3" style={{ backgroundColor: '#3d1a1a', color: '#f85149', border: '1px solid #6b1f1f' }}>
          오류: {error}
        </div>
      )}

      {shown.length === 0 ? (
        <div className="flex flex-col items-center justify-center py-16 rounded" style={{ backgroundColor: '#161b22', border: '1px solid #30363d', color: '#768390' }}>
          <p className="text-xs">{entries.length === 0 ? '기록된 실패가 없습니다' : '조건에 맞는 로그가 없습니다'}</p>
        </div>
      ) : (
        <div className="rounded overflow-x-auto" style={{ backgroundColor: '#161b22', border: '1px solid #30363d' }}>
          <table className="w-full text-xs" style={{ borderCollapse: 'collapse' }}>
            <thead>
              <tr style={{ color: '#768390', textAlign: 'left' }}>
                {['마지막', '레벨', '거래소', '내용', '횟수'].map(h => (
                  <th key={h} style={{ ...cell, fontWeight: 500 }}>{h}</th>
                ))}
              </tr>
            </thead>
            <tbody>
              {shown.map((e, i) => (
                <tr key={`${e.lastAt}-${i}`}>
                  <td style={{ ...cell, whiteSpace: 'nowrap', color: '#adbac7' }} title={`처음 ${fmtTime(e.firstAt)}`}>{fmtTime(e.lastAt)}</td>
                  <td style={{ ...cell, color: e.level === 'WARN' ? '#d29922' : '#f85149', fontWeight: 600 }}>{e.level}</td>
                  <td style={{ ...cell, whiteSpace: 'nowrap' }}>{e.exchange || '-'}</td>
                  <td style={{ ...cell, wordBreak: 'break-all' }}>
                    <div>{e.message}</div>
                    {e.error && <div style={{ color: '#f85149' }}>{e.error}</div>}
                    {(e.details || e.component) && (
                      <div style={{ color: '#484f58' }}>{[e.component, e.details].filter(Boolean).join(' · ')}</div>
                    )}
                  </td>
                  <td style={{ ...cell, textAlign: 'right' }}>{e.count}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}
