import { useEffect, useMemo, useState } from 'react'
import { GetArbitrageOpportunities } from '../../wailsjs/go/main/App'

const REFRESH_INTERVAL_MS = 2000

interface Opp {
  coin: string
  spotExchange: string
  futuresExchange: string
  kimchi: boolean
  direction: string
  gapPct: number
  spotBid: number
  spotAsk: number
  futBid: number
  futAsk: number
  rate: number
  l1Usdt: number
  confirmed: number
  stale?: boolean
  at: string
}

type SortKey = 'gapPct' | 'coin' | 'l1Usdt' | 'confirmed'

function fmtPrice(v: number): string {
  if (!v) return '-'
  if (v >= 1000) return v.toLocaleString('en-US', { maximumFractionDigits: 2 })
  if (v >= 1) return v.toFixed(4)
  return v.toPrecision(4)
}

function typeLabel(o: Opp): string {
  const spotRich = o.direction === 'spot_rich'
  if (o.kimchi) return spotRich ? '김프' : '역프'
  return spotRich ? '현물 고평가' : '선물 고평가'
}

function actionLabel(o: Opp): string {
  return o.direction === 'spot_rich' ? '현물 매도 + 선물 매수' : '현물 매수 + 선물 매도'
}

const cell: React.CSSProperties = { padding: '6px 10px', borderBottom: '1px solid #21262d', whiteSpace: 'nowrap' }
const card: React.CSSProperties = { backgroundColor: '#161b22', border: '1px solid #30363d', borderRadius: 4, padding: '10px 14px' }

export default function Arbitrage() {
  const [opps, setOpps] = useState<Opp[]>([])
  const [error, setError] = useState<string | null>(null)
  const [updatedAt, setUpdatedAt] = useState<Date | null>(null)
  const [kind, setKind] = useState('all')
  const [sortKey, setSortKey] = useState<SortKey>('gapPct')

  useEffect(() => {
    let alive = true
    const load = async () => {
      try {
        const r = ((await GetArbitrageOpportunities()) as unknown as Opp[] | null) ?? []
        if (!alive) return
        setOpps(r)
        setUpdatedAt(new Date())
        setError(null)
      } catch (err) {
        if (alive) setError(String(err))
      }
    }
    load()
    const id = setInterval(load, REFRESH_INTERVAL_MS)
    return () => { alive = false; clearInterval(id) }
  }, [])

  const shown = useMemo(() => {
    const list = opps.filter(o => kind === 'all' || (kind === 'kimchi' ? o.kimchi : !o.kimchi))
    return [...list].sort((a, b) =>
      sortKey === 'coin' ? a.coin.localeCompare(b.coin) : (b[sortKey] as number) - (a[sortKey] as number),
    )
  }, [opps, kind, sortKey])

  const stats = useMemo(() => {
    const top = opps.reduce<Opp | null>((m, o) => (!m || o.gapPct > m.gapPct ? o : m), null)
    return {
      total: opps.length,
      kimchi: opps.filter(o => o.kimchi).length,
      coins: new Set(opps.map(o => o.coin)).size,
      top,
    }
  }, [opps])

  const selectStyle: React.CSSProperties = { backgroundColor: '#21262d', color: '#e6edf3', border: '1px solid #30363d', borderRadius: 4, fontSize: 12, padding: '4px 8px' }

  return (
    <div className="min-h-screen p-4" style={{ backgroundColor: '#0d1117', color: '#e6edf3' }}>
      <div className="flex items-center justify-between mb-3">
        <h1 className="text-sm font-semibold tracking-wide" style={{ color: '#adbac7' }}>
          차익 현황 <span style={{ color: '#484f58', fontWeight: 400 }}>
            {updatedAt ? `· ${updatedAt.toLocaleTimeString('ko-KR', { hour12: false })} 갱신` : ''}
          </span>
        </h1>
        <div className="flex items-center gap-2">
          <select value={kind} onChange={e => setKind(e.target.value)} style={selectStyle}>
            <option value="all">전체</option>
            <option value="kimchi">국내 현물 (김프/역프)</option>
            <option value="overseas">해외 현물</option>
          </select>
          <select value={sortKey} onChange={e => setSortKey(e.target.value as SortKey)} style={selectStyle}>
            <option value="gapPct">갭 큰 순</option>
            <option value="l1Usdt">체결 규모 순</option>
            <option value="confirmed">연속 관측 순</option>
            <option value="coin">코인 이름 순</option>
          </select>
        </div>
      </div>

      <div className="grid gap-3 mb-3" style={{ gridTemplateColumns: 'repeat(4, minmax(0, 1fr))' }}>
        <div style={card}>
          <div className="text-xs" style={{ color: '#768390' }}>감지된 갭</div>
          <div className="text-lg font-semibold">{stats.total}</div>
        </div>
        <div style={card}>
          <div className="text-xs" style={{ color: '#768390' }}>대상 코인</div>
          <div className="text-lg font-semibold">{stats.coins}</div>
        </div>
        <div style={card}>
          <div className="text-xs" style={{ color: '#768390' }}>국내 현물 갭</div>
          <div className="text-lg font-semibold">{stats.kimchi}</div>
        </div>
        <div style={card}>
          <div className="text-xs" style={{ color: '#768390' }}>최대 갭</div>
          <div className="text-lg font-semibold" style={{ color: '#3fb950' }}>
            {stats.top ? `${stats.top.gapPct.toFixed(2)}%` : '-'}
            {stats.top && <span className="text-xs" style={{ color: '#768390', fontWeight: 400 }}> {stats.top.coin}</span>}
          </div>
        </div>
      </div>

      {error && (
        <div className="text-xs px-3 py-2 rounded mb-3" style={{ backgroundColor: '#3d1a1a', color: '#f85149', border: '1px solid #6b1f1f' }}>
          오류: {error}
        </div>
      )}

      {shown.length === 0 ? (
        <div className="flex flex-col items-center justify-center py-16 rounded" style={{ ...card, color: '#768390' }}>
          <p className="text-xs">
            {opps.length === 0
              ? '임계값 이상의 갭이 없습니다 (스캐너가 꺼져 있으면 config.yaml 의 arbitrage.enabled 를 확인하세요)'
              : '조건에 맞는 갭이 없습니다'}
          </p>
        </div>
      ) : (
        <div className="rounded overflow-x-auto" style={{ backgroundColor: '#161b22', border: '1px solid #30363d' }}>
          <table className="w-full text-xs" style={{ borderCollapse: 'collapse' }}>
            <thead>
              <tr style={{ color: '#768390', textAlign: 'left' }}>
                {['코인', '유형', '현물', '선물', '갭', '현물 bid/ask', '선물 bid/ask', '환율', '체결 규모', '연속', '권장'].map(h => (
                  <th key={h} style={{ ...cell, fontWeight: 500 }}>{h}</th>
                ))}
              </tr>
            </thead>
            <tbody>
              {shown.map(o => (
                <tr key={`${o.coin}-${o.spotExchange}-${o.futuresExchange}-${o.direction}`} style={o.stale ? { opacity: 0.45 } : undefined} title={o.stale ? '임계값 아래로 내려감 (30초간 유지 표시)' : undefined}>
                  <td style={{ ...cell, fontWeight: 600 }}>{o.coin}</td>
                  <td style={{ ...cell, color: o.kimchi ? '#d29922' : '#adbac7' }}>{typeLabel(o)}</td>
                  <td style={cell}>{o.spotExchange}</td>
                  <td style={cell}>{o.futuresExchange}</td>
                  <td style={{ ...cell, color: '#3fb950', fontWeight: 600 }}>{o.gapPct >= 0 ? '+' : ''}{o.gapPct.toFixed(2)}%</td>
                  <td style={cell}>{fmtPrice(o.spotBid)} / {fmtPrice(o.spotAsk)} <span style={{ color: '#484f58' }}>{o.kimchi ? 'KRW' : 'USDT'}</span></td>
                  <td style={cell}>{fmtPrice(o.futBid)} / {fmtPrice(o.futAsk)} <span style={{ color: '#484f58' }}>USDT</span></td>
                  <td style={cell}>{o.kimchi ? o.rate.toFixed(1) : '-'}</td>
                  <td style={cell}>{o.l1Usdt > 0 ? `$${Math.round(o.l1Usdt).toLocaleString('en-US')}` : '-'}</td>
                  <td style={cell}>{o.confirmed}</td>
                  <td style={{ ...cell, color: '#768390' }}>{actionLabel(o)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}
