import { useEffect, useRef, useState } from 'react'
import { EventsOn } from '../../wailsjs/runtime/runtime'

interface LogEntry {
  time: string
  message: string
}

export default function LogMonitor() {
  const [logs, setLogs] = useState<LogEntry[]>([])
  const [expanded, setExpanded] = useState(true)
  const bottomRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    const cancelLog = EventsOn('gradual:log', (data: { key: string; message: string }) => {
      const entry: LogEntry = {
        time: new Date().toLocaleTimeString('ko-KR', { hour12: false }),
        message: data.message,
      }
      setLogs(prev => {
        const next = [...prev, entry]
        return next.length > 200 ? next.slice(-200) : next
      })
    })

    const cancelProgress = EventsOn('gradual:progress', (data: { key: string; remaining: number; total: number; progress: number }) => {
      const entry: LogEntry = {
        time: new Date().toLocaleTimeString('ko-KR', { hour12: false }),
        message: '[진행] ' + data.progress.toFixed(1) + '% (잔여: ' + data.remaining.toLocaleString() + ')',
      }
      setLogs(prev => {
        const next = [...prev, entry]
        return next.length > 200 ? next.slice(-200) : next
      })
    })

    return () => {
      cancelLog()
      cancelProgress()
    }
  }, [])

  useEffect(() => {
    if (bottomRef.current && expanded) {
      bottomRef.current.scrollIntoView({ behavior: 'smooth' })
    }
  }, [logs, expanded])

  return (
    <section
      style={{
        position: 'fixed',
        bottom: 0,
        left: 220,
        right: 0,
        zIndex: 50,
        backgroundColor: '#0d1117',
        borderTop: '1px solid #30363d',
      }}
    >
      <div
        className="flex items-center justify-between px-3 py-1.5 cursor-pointer select-none"
        style={{ backgroundColor: '#161b22' }}
        onClick={() => setExpanded(!expanded)}
      >
        <div className="flex items-center gap-2">
          <span className="text-[10px]" style={{ color: '#768390' }}>
            {expanded ? '▼' : '▲'}
          </span>
          <span className="text-xs font-semibold" style={{ color: '#adbac7' }}>
            실행 로그
          </span>
          {logs.length > 0 && (
            <span className="text-[10px] px-1.5 py-0.5 rounded" style={{ backgroundColor: '#21262d', color: '#768390' }}>
              {logs.length}
            </span>
          )}
        </div>
        {logs.length > 0 && (
          <button
            onClick={(e) => { e.stopPropagation(); setLogs([]) }}
            className="text-[10px] px-1.5 py-0.5 rounded"
            style={{ color: '#768390', backgroundColor: '#21262d' }}
          >
            지우기
          </button>
        )}
      </div>

      {expanded && (
        <div
          style={{
            maxHeight: 160,
            overflowY: 'auto',
            padding: '4px 12px',
            fontFamily: 'monospace',
            fontSize: 11,
            lineHeight: 1.6,
          }}
        >
          {logs.length === 0 ? (
            <div style={{ color: '#484f58', padding: '8px 0' }}>
              청산 실행 시 로그가 여기에 표시됩니다
            </div>
          ) : (
            logs.map((entry, i) => {
              const isErr = entry.message.includes('실패') || entry.message.includes('MANUAL')
              const isDone = entry.message.includes('완료') || entry.message.includes('검증')
              const isProg = entry.message.includes('[진행]')
              const color = isErr ? '#f85149' : isDone ? '#3fb950' : isProg ? '#58a6ff' : '#8b949e'
              return (
                <div key={i} style={{ color }}>
                  <span style={{ color: '#484f58', marginRight: 8 }}>{entry.time}</span>
                  {entry.message}
                </div>
              )
            })
          )}
          <div ref={bottomRef} />
        </div>
      )}
    </section>
  )
}
