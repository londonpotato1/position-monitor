// ============================================================
// ActiveTasks - 진행 중인 분할청산 작업 패널
// ============================================================

import React, { useState } from 'react'
import { usePositionStore } from '../stores/positionStore'
import { PauseTask, ResumeTask, CancelTask } from '../../wailsjs/go/main/App'

const stateColors: Record<string, string> = {
  running: '#3fb950',
  paused: '#d18a1a',
  completed: '#58a6ff',
  cancelled: '#768390',
  failed: '#f85149',
  idle: '#768390',
}

export default function ActiveTasks() {
  const { activeTasks, taskLogs } = usePositionStore()
  const [expandedId, setExpandedId] = useState<string | null>(null)

  if (activeTasks.length === 0) return null

  return (
    <section className="mb-4">
      <div
        className="px-3 py-2 text-xs font-semibold rounded-t"
        style={{ backgroundColor: '#161b22', color: '#e6edf3', borderBottom: '1px solid #30363d' }}
      >
        진행 중인 작업 ({activeTasks.length})
      </div>
      <div className="overflow-x-auto rounded-b" style={{ border: '1px solid #30363d', borderTop: 'none' }}>
        <table className="w-full text-xs" style={{ backgroundColor: '#0d1117' }}>
          <thead>
            <tr style={{ backgroundColor: '#161b22', color: '#768390' }}>
              <th className="px-2 py-1.5 text-left">ID</th>
              <th className="px-2 py-1.5 text-left">타입</th>
              <th className="px-2 py-1.5 text-left">심볼</th>
              <th className="px-2 py-1.5 text-left">거래소</th>
              <th className="px-2 py-1.5 text-right">조건</th>
              <th className="px-2 py-1.5 text-right">총목표</th>
              <th className="px-2 py-1.5 text-center">상태</th>
              <th className="px-2 py-1.5 text-right">진행률</th>
              <th className="px-2 py-1.5 text-right">실제갭</th>
              <th className="px-2 py-1.5 text-left">메시지</th>
              <th className="px-2 py-1.5 text-right">작업</th>
            </tr>
          </thead>
          <tbody>
            {activeTasks.map(task => {
              const shortID = task.id.length > 20 ? '...' + task.id.slice(-12) : task.id
              const progress = task.targetQty > 0 ? (task.filledQty / task.targetQty * 100) : 0
              const stateColor = stateColors[task.state] || '#768390'
              const exchange = task.futExchange ? `${task.spotExchange}-${task.futExchange}` : task.spotExchange
              const isExpanded = expandedId === task.id

              return (
                <React.Fragment key={task.id}>
                  <tr style={{ borderTop: '1px solid #21262d' }}>
                    <td className="px-2 py-1.5 font-mono" style={{ color: '#adbac7' }}>{shortID}</td>
                    <td className="px-2 py-1.5" style={{ color: '#adbac7' }}>{task.type}</td>
                    <td className="px-2 py-1.5 font-semibold" style={{ color: '#f0b90b' }}>{task.coin}</td>
                    <td className="px-2 py-1.5" style={{ color: '#adbac7' }}>{exchange}</td>
                    <td className="px-2 py-1.5 text-right font-mono" style={{ color: '#adbac7' }}>
                      {task.threshold > 0 ? `${task.threshold.toFixed(2)}% 이상` : '즉시'}
                    </td>
                    <td className="px-2 py-1.5 text-right font-mono" style={{ color: '#adbac7' }}>
                      {task.targetQty.toLocaleString()}
                    </td>
                    <td className="px-2 py-1.5 text-center">
                      <span style={{ color: stateColor, fontWeight: 600 }}>{task.state}</span>
                    </td>
                    <td className="px-2 py-1.5 text-right font-mono" style={{ color: '#3fb950' }}>
                      {progress.toFixed(1)}% ({task.chunkCount})
                    </td>
                    <td
                      className="px-2 py-1.5 text-right font-mono"
                      style={{ color: task.currentGap >= task.threshold ? '#3fb950' : '#f85149' }}
                    >
                      {task.currentGap.toFixed(3)}%
                    </td>
                    <td className="px-2 py-1.5 text-xs" style={{ color: '#768390', maxWidth: 280 }}>
                      {task.message || '-'}
                    </td>
                    <td className="px-2 py-1.5 text-right">
                      <button
                        onClick={() => setExpandedId(isExpanded ? null : task.id)}
                        className="text-xs px-1.5 py-0.5 rounded mr-1"
                        style={{ color: '#58a6ff' }}
                      >
                        {isExpanded ? '▲' : '▼'} 로그
                      </button>
                      {task.state === 'running' && (
                        <button
                          onClick={() => PauseTask(task.id)}
                          className="text-xs px-2 py-0.5 rounded mr-1 font-semibold"
                          style={{ backgroundColor: '#d18a1a', color: '#fff' }}
                        >
                          일시정지
                        </button>
                      )}
                      {task.state === 'paused' && (
                        <button
                          onClick={() => ResumeTask(task.id)}
                          className="text-xs px-2 py-0.5 rounded mr-1 font-semibold"
                          style={{ backgroundColor: '#3fb950', color: '#fff' }}
                        >
                          재시작
                        </button>
                      )}
                      {(task.state === 'running' || task.state === 'paused') && (
                        <button
                          onClick={() => CancelTask(task.id)}
                          className="text-xs px-2 py-0.5 rounded font-semibold"
                          style={{ backgroundColor: '#b91c1c', color: '#fff' }}
                        >
                          해제
                        </button>
                      )}
                    </td>
                  </tr>
                  {isExpanded && (
                    <tr>
                      <td colSpan={11} className="px-2 py-2" style={{ backgroundColor: '#161b22' }}>
                        <div className="font-mono text-xs max-h-40 overflow-y-auto" style={{ color: '#768390' }}>
                          {(taskLogs[task.id] || []).map((line, i) => (
                            <div key={i}>{line}</div>
                          ))}
                        </div>
                      </td>
                    </tr>
                  )}
                </React.Fragment>
              )
            })}
          </tbody>
        </table>
      </div>
    </section>
  )
}
