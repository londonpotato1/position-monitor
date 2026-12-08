package logger

import (
	"errors"
	"testing"

	"github.com/rs/zerolog"
)

func TestFailureWriterCollectsWarnAndAbove(t *testing.T) {
	ClearFailures()
	zl := zerolog.New(failureWriter{}).With().Timestamp().Str("component", "position_cache").Logger()

	zl.Info().Msg("정상 로그는 모으지 않는다")
	zl.Debug().Msg("디버그도 마찬가지")
	for i := 0; i < 3; i++ {
		zl.Warn().Str("exchange", "bithumb").Str("coin", "BTC").Err(errors.New("HTTP 429")).Msg("국내 잔고 조회 실패")
	}
	zl.Error().Str("exchange", "bybit").Msg("해외 포지션 조회 실패")

	got := GetFailures()
	if len(got) != 2 {
		t.Fatalf("WARN 이상 2종만 모여야 한다, got %d: %+v", len(got), got)
	}
	var warn *FailureEntry
	for i := range got {
		if got[i].Exchange == "bithumb" {
			warn = &got[i]
		}
	}
	if warn == nil {
		t.Fatalf("bithumb 항목이 없다: %+v", got)
	}
	if warn.Count != 3 || warn.Level != "WARN" || warn.Component != "position_cache" ||
		warn.Message != "국내 잔고 조회 실패" || warn.Error != "HTTP 429" || warn.Details != "coin=BTC" {
		t.Errorf("항목 내용이 다르다: %+v", *warn)
	}

	ClearFailures()
	if n := len(GetFailures()); n != 0 {
		t.Errorf("Clear 뒤에는 비어야 한다, got %d", n)
	}
}

func TestFailureStoreCapsEntries(t *testing.T) {
	ClearFailures()
	zl := zerolog.New(failureWriter{})
	for i := 0; i < maxFailureEntries+50; i++ {
		zl.Warn().Int("n", i).Msg("서로 다른 실패")
	}
	if n := len(GetFailures()); n != maxFailureEntries {
		t.Errorf("최대 %d 줄이어야 한다, got %d", maxFailureEntries, n)
	}
	ClearFailures()
}
