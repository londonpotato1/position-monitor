package services

// 청산 근접 음성 안내 — 미리 녹음한 ~/voice-alert/clips_liq 의 wav 를 맥 기본 장치로 /usr/bin/afplay 재생한다.
// 판정은 judge 가 텔레그램과 같은 평가에서 하고 (전송 성공과 무관), evaluate 는 묶음을 넘기기만 한다 (막지 않음).
// 재생 고루틴 하나가 Start 세대와 함께 돈다: 비상 → 주의 → 안내 순, 안내 여러 건은 가장 위험한 1건 + "외 N 건",
// 비상이 오면 재생 중인 안내·주의를 바로 끊는다 (나머지는 버림). 재생 오류·panic 은 로그만 — 알림·청산 경로와 무관.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

const voicePlayTimeout = 30 * time.Second

var (
	voiceBeep  = []string{"/System/Library/Sounds/Ping.aiff"}
	voiceSiren = []string{"/System/Library/Sounds/Sosumi.aiff", "/System/Library/Sounds/Sosumi.aiff", "/System/Library/Sounds/Sosumi.aiff"}
)

// 음성 단계 (텔레그램 liqTiers 와 별개): 거리 ≤ pct, 얕은→깊은 순. tone = 등급 (info 안내 / warn 주의 / crit 비상).
// 도달/초과 (거리 ≤ 0) 는 최심 단계에서 tier_0, 사이렌 + 10회, 반복은 5% 단계 주기.
var voiceTiers = []struct {
	pct    float64
	repeat time.Duration
	tone   string
	plays  int
	lead   []string
}{
	{70, 0, "info", 1, nil}, {60, 0, "info", 1, nil},
	{50, 0, "warn", 2, nil}, {40, 4 * time.Hour, "warn", 2, nil},
	{30, 10 * time.Minute, "crit", 3, voiceBeep}, {15, 5 * time.Minute, "crit", 5, voiceSiren}, {5, 2 * time.Minute, "crit", 7, voiceSiren},
}

// voiceItem 음성 안내 1건: 앞소리 1번, 그다음 (이름, 문장) × plays.
type voiceItem struct {
	tone, side, coin string   // 이름 녹음 <tone>_<side>_<coin>.wav (coin "" 또는 녹음 없음 → <tone>_<side>.wav)
	sentence         string   // 문장 녹음 이름 (tier_30, rise_20 …)
	plays            int      // (이름, 문장) 반복 횟수
	lead             []string // 앞소리 (비프 1회 / 사이렌 3회)
	depth            int      // 음성 단계 index — 안내 묶음에서 가장 깊은 것을 고른다
}

// VoiceEnabled 음성 안내 켜짐 여부. 파일이 꺼짐이라고 할 때만 false — 없거나 읽을 수 없으면 켜짐.
func (s *LiqAlertService) VoiceEnabled() bool {
	saved := struct {
		Enabled bool `json:"enabled"`
	}{Enabled: true}
	if data, err := os.ReadFile(s.voiceFlag); err == nil {
		_ = json.Unmarshal(data, &saved)
	}
	return saved.Enabled
}

// SetVoiceEnabled 음성 안내 켜기·끄기 저장 (임시 파일 → rename, 쓰다 죽어도 반쪽 파일 없음).
func (s *LiqAlertService) SetVoiceEnabled(enabled bool) error {
	data, err := json.Marshal(map[string]bool{"enabled": enabled})
	if err != nil {
		return err
	}
	tmp := s.voiceFlag + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("음성 안내 설정 저장 실패: %w", err)
	}
	if err := os.Rename(tmp, s.voiceFlag); err != nil {
		return fmt.Errorf("음성 안내 설정 저장 실패: %w", err)
	}
	s.logger.Info().Bool("enabled", enabled).Msg("음성 안내 설정 변경")
	return nil
}

// runVoice 재생 고루틴 (Start 세대 하나에 하나). 고를 때마다 대기열을 비운다.
func (s *LiqAlertService) runVoice(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil { // 음성 오류가 알림을 건드리지 않게 — 이후 넘김은 대기열에서 버려진다
			s.logger.Error().Str("panic", fmt.Sprint(r)).Msg("음성 안내 panic — 재시작 전까지 끔")
		}
	}()
	exists := func(clip string) bool { _, err := os.Stat(filepath.Join(s.voiceDir, clip+".wav")); return err == nil }
	var pending []voiceItem
	for ctx.Err() == nil {
		for range len(s.voice) {
			pending = append(pending, <-s.voice...)
		}
		if len(pending) == 0 {
			select {
			case <-ctx.Done():
			case b := <-s.voice:
				pending = append(pending, b...)
			}
			continue
		}

		// 비상 → 주의 (도착 순, 1건씩) → 안내 (전부를 가장 깊은 1건 + "외 N 건" 으로)
		i := slices.IndexFunc(pending, func(a voiceItem) bool { return a.tone == "crit" })
		if i < 0 {
			i = slices.IndexFunc(pending, func(a voiceItem) bool { return a.tone == "warn" })
		}
		var a voiceItem
		more := 0
		if i >= 0 {
			a = pending[i]
			pending = slices.Delete(pending, i, i+1)
		} else {
			a = slices.MaxFunc(pending, func(x, y voiceItem) int { return cmp.Compare(x.depth, y.depth) })
			more, pending = len(pending)-1, nil
		}
		if !s.VoiceEnabled() {
			continue
		}

		name := a.tone + "_" + a.side
		if a.coin != "" && exists(name+"_"+a.coin) {
			name += "_" + a.coin
		}
		if !exists(name) || !exists(a.sentence) {
			s.logger.Warn().Str("name", name).Str("sentence", a.sentence).Msg("음성 녹음 없음 — 건너뜀")
			continue
		}
		clips := slices.Clone(a.lead)
		for range a.plays {
			clips = append(clips, filepath.Join(s.voiceDir, name+".wav"), filepath.Join(s.voiceDir, a.sentence+".wav"))
		}
		if count := fmt.Sprintf("more_%d", more); more > 0 && exists(count) { // 녹음은 more_49 까지
			clips = append(clips, filepath.Join(s.voiceDir, count+".wav"))
		}

		in := s.voice // 안내·주의 재생 중 들어온 비상은 바로 끊는다
		if a.tone == "crit" {
			in = nil // 비상은 다른 비상이 끊지 않는다
		}
		for n, clip := range clips {
			pctx, cancel := context.WithTimeout(ctx, voicePlayTimeout)
			done, crashed := make(chan error, 1), make(chan any, 1)
			go func() {
				defer func() {
					if r := recover(); r != nil {
						crashed <- r
					}
				}()
				done <- s.play(pctx, clip)
			}()
			var err error
		wait:
			for {
				select {
				case err = <-done:
					break wait
				case r := <-crashed:
					cancel()
					panic(r)
				case b := <-in:
					pending = append(pending, b...)
					if slices.ContainsFunc(b, func(v voiceItem) bool { return v.tone == "crit" }) {
						cancel()
						in = nil
					}
				}
			}
			cut := pctx.Err() != nil // 비상 끼어듦 · Stop · 30초 초과
			cancel()
			if err != nil && !cut && n < len(a.lead) { // 앞소리(맥 효과음)만 실패 — 말은 그대로 한다
				s.logger.Warn().Err(err).Str("clip", filepath.Base(clip)).Msg("앞소리 재생 실패 — 음성은 계속")
				continue
			}
			if err != nil || cut {
				s.logger.Warn().Err(err).Str("clip", filepath.Base(clip)).Bool("cut", cut).Msg("음성 재생 중단 — 이 안내 나머지 생략")
				break
			}
		}
	}
}
