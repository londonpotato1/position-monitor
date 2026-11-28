// Package services - HistoryService: 청산 히스토리 저장/조회
package services

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/londonpotato1/position-monitor/internal/db"

	"github.com/rs/zerolog"
)

const createHistorySchema = `
CREATE TABLE IF NOT EXISTS close_history (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    timestamp        TEXT NOT NULL,
    pair_id          TEXT,
    coin             TEXT NOT NULL,
    spot_exchange    TEXT,
    futures_exchange TEXT,
    market_type      TEXT,
    side             TEXT,
    size             REAL NOT NULL,
    spot_price       REAL,
    futures_price    REAL,
    pnl              REAL,
    close_type       TEXT NOT NULL,
    status           TEXT NOT NULL,
    error_message    TEXT,
    created_at       TEXT DEFAULT (datetime('now'))
);
CREATE INDEX IF NOT EXISTS idx_close_history_coin      ON close_history(coin);
CREATE INDEX IF NOT EXISTS idx_close_history_timestamp ON close_history(timestamp);
`

// CloseRecord 청산 히스토리 단건
type CloseRecord struct {
	ID              int64   `json:"id"`
	Timestamp       string  `json:"timestamp"`
	PairID          string  `json:"pairId"`
	Coin            string  `json:"coin"`
	SpotExchange    string  `json:"spotExchange"`
	FuturesExchange string  `json:"futuresExchange"`
	MarketType      string  `json:"marketType"`
	Side            string  `json:"side"`
	Size            float64 `json:"size"`
	SpotPrice       float64 `json:"spotPrice"`
	FuturesPrice    float64 `json:"futuresPrice"`
	PnL             float64 `json:"pnl"`
	CloseType       string  `json:"closeType"`
	Status          string  `json:"status"`
	ErrorMessage    string  `json:"errorMessage"`
}

// HistoryFilter 조회 필터
type HistoryFilter struct {
	Coin      string `json:"coin"`
	Exchange  string `json:"exchange"`
	Status    string `json:"status"`
	CloseType string `json:"closeType"`
	FromDate  string `json:"fromDate"`
	ToDate    string `json:"toDate"`
	Limit     int    `json:"limit"`
	Offset    int    `json:"offset"`
}

// CloseStats 통계
type CloseStats struct {
	TotalCount   int64   `json:"totalCount"`
	SuccessCount int64   `json:"successCount"`
	FailedCount  int64   `json:"failedCount"`
	TotalPnL     float64 `json:"totalPnl"`
	TotalSize    float64 `json:"totalSize"`
}

// DailyPnL 일별 PnL 집계
type DailyPnL struct {
	Date  string  `json:"date"`
	PnL   float64 `json:"pnl"`
	Count int64   `json:"count"`
}

// HistoryService 청산 히스토리 서비스
type HistoryService struct {
	db     *sql.DB
	logger zerolog.Logger
}

// NewHistoryService DB 열기 + 스키마 생성
func NewHistoryService(dbPath string, logger zerolog.Logger) (*HistoryService, error) {
	dir := filepath.Dir(dbPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, fmt.Errorf("DB 디렉토리 생성 실패: %w", err)
	}

	d, err := db.Open(dbPath)
	if err != nil {
		return nil, fmt.Errorf("DB 열기 실패: %w", err)
	}

	if _, err := d.Exec(createHistorySchema); err != nil {
		d.Close()
		return nil, fmt.Errorf("스키마 생성 실패: %w", err)
	}

	return &HistoryService{
		db:     d,
		logger: logger.With().Str("component", "history_service").Logger(),
	}, nil
}

// RecordClose 청산 기록 삽입
func (h *HistoryService) RecordClose(record *CloseRecord) error {
	if record.Timestamp == "" {
		record.Timestamp = time.Now().UTC().Format(time.RFC3339)
	}

	_, err := h.db.Exec(`
		INSERT INTO close_history
			(timestamp, pair_id, coin, spot_exchange, futures_exchange,
			 market_type, side, size, spot_price, futures_price,
			 pnl, close_type, status, error_message)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		record.Timestamp,
		record.PairID,
		record.Coin,
		record.SpotExchange,
		record.FuturesExchange,
		record.MarketType,
		record.Side,
		record.Size,
		record.SpotPrice,
		record.FuturesPrice,
		record.PnL,
		record.CloseType,
		record.Status,
		record.ErrorMessage,
	)
	if err != nil {
		h.logger.Error().Err(err).Str("coin", record.Coin).Msg("히스토리 저장 실패")
		return fmt.Errorf("히스토리 저장 실패: %w", err)
	}

	h.logger.Debug().Str("coin", record.Coin).Str("status", record.Status).Msg("히스토리 저장 완료")
	return nil
}

// GetHistory 필터링 조회
func (h *HistoryService) GetHistory(filter HistoryFilter) ([]CloseRecord, error) {
	query := `SELECT id, timestamp, pair_id, coin, spot_exchange, futures_exchange,
		market_type, side, size, spot_price, futures_price, pnl, close_type, status, error_message
		FROM close_history WHERE 1=1`
	args := []interface{}{}

	if filter.Coin != "" {
		query += " AND coin = ?"
		args = append(args, filter.Coin)
	}
	if filter.Exchange != "" {
		query += " AND (spot_exchange = ? OR futures_exchange = ?)"
		args = append(args, filter.Exchange, filter.Exchange)
	}
	if filter.Status != "" {
		query += " AND status = ?"
		args = append(args, filter.Status)
	}
	if filter.CloseType != "" {
		query += " AND close_type = ?"
		args = append(args, filter.CloseType)
	}
	if filter.FromDate != "" {
		query += " AND timestamp >= ?"
		args = append(args, filter.FromDate)
	}
	if filter.ToDate != "" {
		query += " AND timestamp <= ?"
		args = append(args, filter.ToDate)
	}

	query += " ORDER BY timestamp DESC"

	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	query += " LIMIT ? OFFSET ?"
	args = append(args, limit, filter.Offset)

	rows, err := h.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("히스토리 조회 실패: %w", err)
	}
	defer rows.Close()

	var records []CloseRecord
	for rows.Next() {
		var r CloseRecord
		if err := rows.Scan(
			&r.ID, &r.Timestamp, &r.PairID, &r.Coin,
			&r.SpotExchange, &r.FuturesExchange, &r.MarketType, &r.Side,
			&r.Size, &r.SpotPrice, &r.FuturesPrice, &r.PnL,
			&r.CloseType, &r.Status, &r.ErrorMessage,
		); err != nil {
			return nil, fmt.Errorf("행 스캔 실패: %w", err)
		}
		records = append(records, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows 반복 오류: %w", err)
	}

	return records, nil
}

// GetStats 통계 조회
func (h *HistoryService) GetStats() (*CloseStats, error) {
	row := h.db.QueryRow(`
		SELECT
			COUNT(*),
			SUM(CASE WHEN status = 'success' THEN 1 ELSE 0 END),
			SUM(CASE WHEN status = 'failed'  THEN 1 ELSE 0 END),
			COALESCE(SUM(pnl), 0),
			COALESCE(SUM(size), 0)
		FROM close_history`)

	var s CloseStats
	if err := row.Scan(&s.TotalCount, &s.SuccessCount, &s.FailedCount, &s.TotalPnL, &s.TotalSize); err != nil {
		return nil, fmt.Errorf("통계 조회 실패: %w", err)
	}
	return &s, nil
}

// GetDailyPnL 일별 PnL 집계
func (h *HistoryService) GetDailyPnL(days int) ([]DailyPnL, error) {
	if days <= 0 {
		days = 30
	}

	rows, err := h.db.Query(`
		SELECT
			DATE(timestamp) AS date,
			COALESCE(SUM(pnl), 0),
			COUNT(*)
		FROM close_history
		WHERE timestamp >= datetime('now', ?)
		GROUP BY DATE(timestamp)
		ORDER BY date DESC`,
		fmt.Sprintf("-%d days", min(days, 365)),
	)
	if err != nil {
		return nil, fmt.Errorf("일별 PnL 조회 실패: %w", err)
	}
	defer rows.Close()

	var result []DailyPnL
	for rows.Next() {
		var d DailyPnL
		if err := rows.Scan(&d.Date, &d.PnL, &d.Count); err != nil {
			return nil, fmt.Errorf("일별 PnL 행 스캔 실패: %w", err)
		}
		result = append(result, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows 반복 오류: %w", err)
	}

	return result, nil
}

// FilterOptions 히스토리 필터에서 선택 가능한 옵션 목록
type FilterOptions struct {
	Coins     []string `json:"coins"`
	Exchanges []string `json:"exchanges"`
}

// GetFilterOptions 청산 기록에서 사용된 코인/거래소 고유 목록 반환
func (h *HistoryService) GetFilterOptions() (*FilterOptions, error) {
	opts := &FilterOptions{}

	// 코인 목록
	rows, err := h.db.Query(`SELECT DISTINCT coin FROM close_history WHERE coin != '' ORDER BY coin`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var c string
			if rows.Scan(&c) == nil {
				opts.Coins = append(opts.Coins, c)
			}
		}
	}

	// 거래소 목록 (spot + futures 합쳐서)
	exSet := make(map[string]bool)
	rows2, err := h.db.Query(`SELECT DISTINCT spot_exchange FROM close_history WHERE spot_exchange != ''`)
	if err == nil {
		defer rows2.Close()
		for rows2.Next() {
			var e string
			if rows2.Scan(&e) == nil {
				exSet[e] = true
			}
		}
	}
	rows3, err := h.db.Query(`SELECT DISTINCT futures_exchange FROM close_history WHERE futures_exchange != ''`)
	if err == nil {
		defer rows3.Close()
		for rows3.Next() {
			var e string
			if rows3.Scan(&e) == nil {
				exSet[e] = true
			}
		}
	}
	for e := range exSet {
		opts.Exchanges = append(opts.Exchanges, e)
	}

	if opts.Coins == nil {
		opts.Coins = []string{}
	}
	if opts.Exchanges == nil {
		opts.Exchanges = []string{}
	}
	return opts, nil
}

// Close DB 연결 종료
func (h *HistoryService) Close() error {
	return h.db.Close()
}
