package binance

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

const (
	spotHost    = "api.binance.com"
	futuresHost = "fapi.binance.com"
)

// rateLimitStub 호스트별 전송 횟수를 세고, status 에 적힌 호스트는 그 코드(+Retry-After)로, 나머지는 200 [] 로 응답한다.
func rateLimitStub(sent, status map[string]int, retryAfter string) displayTransport {
	return func(r *http.Request) (*http.Response, error) {
		sent[r.URL.Host]++
		code, h := http.StatusOK, make(http.Header)
		if s := status[r.URL.Host]; s != 0 {
			code = s
			if retryAfter != "" {
				h.Set("Retry-After", retryAfter)
			}
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(`[]`)), Header: h}, nil
	}
}

// T4.1 AC-4: 429/418 + Retry-After 뒤에는 같은 호스트로 보내지 않고 에러를 돌려준다.
func TestRateLimitBackoffBlocksHost(t *testing.T) {
	for _, code := range []int{http.StatusTooManyRequests, http.StatusTeapot} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			backoffUntil = map[string]time.Time{}
			t.Cleanup(func() { backoffUntil = map[string]time.Time{} })
			sent, status := map[string]int{}, map[string]int{futuresHost: code}
			c := NewClient("fixture", "fixture")
			c.client.Transport = rateLimitStub(sent, status, "30")

			if _, err := c.GetAllPositions(context.Background()); err == nil {
				t.Fatalf("%d 응답인데 에러 없음", code)
			}
			delete(status, futuresHost)
			_, err := c.GetAllPositions(context.Background())
			if err == nil || !strings.Contains(err.Error(), "back-off") {
				t.Fatalf("back-off 중 err=%v, want back-off 에러", err)
			}
			if sent[futuresHost] != 1 {
				t.Fatalf("futures 전송 %d회, want 1", sent[futuresHost])
			}
		})
	}
}

// T4.2 AC-4 D-4f: spot 호스트 429 는 futures 호스트 요청을 막지 않는다.
func TestRateLimitBackoffPerHost(t *testing.T) {
	backoffUntil = map[string]time.Time{}
	t.Cleanup(func() { backoffUntil = map[string]time.Time{} })
	sent := map[string]int{}
	c := NewClient("fixture", "fixture")
	c.client.Transport = rateLimitStub(sent, map[string]int{spotHost: http.StatusTooManyRequests}, "30")

	if _, err := c.GetAllBalances(context.Background()); err == nil {
		t.Fatal("spot 429 인데 에러 없음")
	}
	if _, err := c.GetAllPositions(context.Background()); err != nil {
		t.Fatalf("spot back-off 중 futures 요청 실패: %v", err)
	}
	if sent[futuresHost] != 1 {
		t.Fatalf("futures 전송 %d회, want 1", sent[futuresHost])
	}
}

// T4.3 AC-4: 기한이 지나면 다시 보낸다.
func TestRateLimitBackoffExpires(t *testing.T) {
	backoffUntil = map[string]time.Time{futuresHost: time.Now().Add(-time.Second)}
	t.Cleanup(func() { backoffUntil = map[string]time.Time{} })
	sent := map[string]int{}
	c := NewClient("fixture", "fixture")
	c.client.Transport = rateLimitStub(sent, map[string]int{}, "")

	if _, err := c.GetAllPositions(context.Background()); err != nil {
		t.Fatalf("기한 지난 뒤 요청 실패: %v", err)
	}
	if sent[futuresHost] != 1 {
		t.Fatalf("futures 전송 %d회, want 1", sent[futuresHost])
	}
}

// T4.4 AC-4 D-4d/D-4a: Retry-After 없는 429 는 대기를 만들지 않고, back-off 중 listenKey 발급도 보내지 않는다.
func TestRateLimitBackoffBoundary(t *testing.T) {
	t.Run("no Retry-After", func(t *testing.T) {
		backoffUntil = map[string]time.Time{}
		t.Cleanup(func() { backoffUntil = map[string]time.Time{} })
		sent, status := map[string]int{}, map[string]int{futuresHost: http.StatusTooManyRequests}
		c := NewClient("fixture", "fixture")
		c.client.Transport = rateLimitStub(sent, status, "")

		_, _ = c.GetAllPositions(context.Background())
		delete(status, futuresHost)
		if _, err := c.GetAllPositions(context.Background()); err != nil {
			t.Fatalf("Retry-After 없는 429 뒤 요청 실패: %v", err)
		}
		if sent[futuresHost] != 2 {
			t.Fatalf("futures 전송 %d회, want 2", sent[futuresHost])
		}
	})
	t.Run("user stream gated", func(t *testing.T) {
		backoffUntil = map[string]time.Time{futuresHost: time.Now().Add(30 * time.Second)}
		t.Cleanup(func() { backoffUntil = map[string]time.Time{} })
		sent := map[string]int{}
		c := NewClient("fixture", "fixture")
		c.client.Transport = rateLimitStub(sent, map[string]int{}, "")

		if _, err := c.StartUserDataStream(context.Background()); err == nil {
			t.Fatal("back-off 중 StartUserDataStream 에러 없음")
		}
		if sent[futuresHost] != 0 {
			t.Fatalf("futures 전송 %d회, want 0", sent[futuresHost])
		}
	})
}

// T4.5 AC-4 D-4b: Client #1 이 받은 429 기한을 새로 만든 Client #2 와 그 Connect 도 지킨다.
func TestRateLimitBackoffSharedAcrossClients(t *testing.T) {
	backoffUntil = map[string]time.Time{}
	t.Cleanup(func() { backoffUntil = map[string]time.Time{} })
	sent := map[string]int{}
	c1 := NewClient("fixture", "fixture")
	c1.client.Transport = rateLimitStub(sent, map[string]int{futuresHost: http.StatusTooManyRequests}, "30")
	_, _ = c1.GetAllPositions(context.Background())

	c2 := NewClient("fixture", "fixture")
	c2.client.Transport = rateLimitStub(sent, map[string]int{}, "")
	if err := c2.Connect(context.Background()); err == nil {
		t.Fatal("back-off 중 Connect 성공")
	}
	if _, err := c2.GetAllPositions(context.Background()); err == nil {
		t.Fatal("back-off 중 Client #2 GetAllPositions 에러 없음")
	}
	if sent[futuresHost] != 1 {
		t.Fatalf("futures 전송 %d회, want 1", sent[futuresHost])
	}
}
