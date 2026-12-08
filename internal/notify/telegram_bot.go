package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// BotButton 은 인라인 키보드 버튼 하나. Data 는 눌렀을 때 핸들러로 전달되는 값 (Telegram 제한 64바이트).
type BotButton struct {
	Text string
	Data string
}

// BotReply 는 핸들러가 돌려주는 답장. Buttons 가 있으면 인라인 키보드로 붙는다.
type BotReply struct {
	HTML    string
	Buttons [][]BotButton
}

// BotHandler 는 설정된 채팅에서 온 입력(명령 텍스트 또는 버튼 callback data)을 답장으로 바꾼다.
// 빈 HTML 을 돌려주면 답장하지 않는다.
type BotHandler func(input string) BotReply

type tgUpdate struct {
	UpdateID int64 `json:"update_id"`
	Message  *struct {
		Text string `json:"text"`
		Chat struct {
			ID int64 `json:"id"`
		} `json:"chat"`
	} `json:"message"`
	CallbackQuery *struct {
		ID      string `json:"id"`
		Data    string `json:"data"`
		Message *struct {
			Chat struct {
				ID int64 `json:"id"`
			} `json:"chat"`
		} `json:"message"`
	} `json:"callback_query"`
}

// StartBot 은 getUpdates long-polling 으로 명령을 받는 고루틴을 시작한다.
// 설정된 chatID 에서 온 입력만 처리한다 (다른 채팅은 무시). 마스터 스위치 OFF / 키 없음이면 폴링을 쉬고 재시도.
func (t *TelegramNotifier) StartBot(ctx context.Context, handler BotHandler) {
	go func() {
		var offset int64
		// long-poll 타임아웃(30s)보다 긴 별도 클라이언트
		client := &http.Client{Timeout: 40 * time.Second}
		for ctx.Err() == nil {
			if t.DisabledReason() != nil {
				if !sleepCtx(ctx, 10*time.Second) {
					return
				}
				continue
			}
			updates, err := t.getUpdates(ctx, client, offset)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				t.logger.Warn().Err(sanitizeURLError(err)).Msg("[Telegram] getUpdates 실패")
				if !sleepCtx(ctx, 5*time.Second) {
					return
				}
				continue
			}
			for _, u := range updates {
				if u.UpdateID >= offset {
					offset = u.UpdateID + 1
				}
				t.handleUpdate(u, handler)
			}
		}
	}()
}

// SetBotCommands 는 텔레그램 입력창의 "/" 명령 메뉴를 등록한다 (setMyCommands). 알림이 꺼져 있으면 켜질 때까지 재시도한다.
func (t *TelegramNotifier) SetBotCommands(ctx context.Context, cmds [][2]string) {
	type cmd struct {
		Command     string `json:"command"`
		Description string `json:"description"`
	}
	list := make([]cmd, 0, len(cmds))
	for _, c := range cmds {
		list = append(list, cmd{c[0], c[1]})
	}
	body, _ := json.Marshal(map[string]any{"commands": list})
	go func() {
		for ctx.Err() == nil {
			if t.DisabledReason() == nil {
				resp, err := t.client.Post(fmt.Sprintf("https://api.telegram.org/bot%s/setMyCommands", t.botToken), "application/json", bytes.NewReader(body))
				if err == nil {
					ok := resp.StatusCode == http.StatusOK
					resp.Body.Close()
					if ok {
						return
					}
				} else {
					t.logger.Warn().Err(sanitizeURLError(err)).Msg("[Telegram] setMyCommands 실패")
				}
			}
			if !sleepCtx(ctx, 30*time.Second) {
				return
			}
		}
	}()
}

func (t *TelegramNotifier) handleUpdate(u tgUpdate, handler BotHandler) {
	var chat int64
	var input string
	switch {
	case u.CallbackQuery != nil && u.CallbackQuery.Message != nil:
		chat, input = u.CallbackQuery.Message.Chat.ID, u.CallbackQuery.Data
		t.answerCallback(u.CallbackQuery.ID) // 버튼 로딩 스피너 해제
	case u.Message != nil:
		chat, input = u.Message.Chat.ID, u.Message.Text
	default:
		return
	}
	if strconv.FormatInt(chat, 10) != t.chatID {
		t.logger.Warn().Int64("chat", chat).Msg("[Telegram] 허용되지 않은 채팅의 입력 무시")
		return
	}
	reply := handler(input)
	if reply.HTML == "" {
		return
	}
	if err := t.sendReply(reply); err != nil {
		t.logger.Error().Err(err).Msg("[Telegram] 답장 전송 실패")
	}
}

func (t *TelegramNotifier) getUpdates(ctx context.Context, client *http.Client, offset int64) ([]tgUpdate, error) {
	u := fmt.Sprintf("https://api.telegram.org/bot%s/getUpdates?timeout=30&offset=%d", t.botToken, offset)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var r struct {
		OK          bool       `json:"ok"`
		Description string     `json:"description"`
		Result      []tgUpdate `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return nil, fmt.Errorf("getUpdates 응답 파싱 실패 (status %d): %w", resp.StatusCode, err)
	}
	if !r.OK {
		return nil, fmt.Errorf("getUpdates status %d: %s", resp.StatusCode, r.Description)
	}
	return r.Result, nil
}

func (t *TelegramNotifier) answerCallback(id string) {
	body, _ := json.Marshal(map[string]string{"callback_query_id": id})
	resp, err := t.client.Post(fmt.Sprintf("https://api.telegram.org/bot%s/answerCallbackQuery", t.botToken), "application/json", bytes.NewReader(body))
	if err == nil {
		resp.Body.Close()
	}
}

func (t *TelegramNotifier) sendReply(r BotReply) error {
	payload := map[string]any{
		"chat_id":    t.chatID,
		"text":       r.HTML,
		"parse_mode": "HTML",
	}
	if len(r.Buttons) > 0 {
		rows := make([][]map[string]string, 0, len(r.Buttons))
		for _, row := range r.Buttons {
			var out []map[string]string
			for _, b := range row {
				out = append(out, map[string]string{"text": b.Text, "callback_data": b.Data})
			}
			rows = append(rows, out)
		}
		payload["reply_markup"] = map[string]any{"inline_keyboard": rows}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	resp, err := t.client.Post(fmt.Sprintf("https://api.telegram.org/bot%s/sendMessage", t.botToken), "application/json", bytes.NewReader(body))
	if err != nil {
		return sanitizeURLError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return &APIError{StatusCode: resp.StatusCode}
	}
	return nil
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}
