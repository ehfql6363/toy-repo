package ai

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestTimeWindow(t *testing.T) {
	now := time.Date(2026, 12, 14, 9, 30, 0, 0, time.UTC) // Monday
	for _, c := range []struct{ q, from, to string }{
		{"어제 밤 11시쯤 결제가 실패했어요", "2026-12-13T22:30:00", "2026-12-13T23:30:00"},
		{"그저께 오후 3시 반쯤 로그인이 안 됐어요", "2026-12-12T15:20:00", "2026-12-12T15:40:00"},
		{"12월 10일 오전 9시쯤 주문 오류", "2026-12-10T08:30:00", "2026-12-10T09:30:00"},
		{"12월 10일 9시 5분에 끊김", "2026-12-10T08:55:00", "2026-12-10T09:15:00"},
		{"어제 메모리 부족으로 앱이 죽었어", "2026-12-13T00:00:00", "2026-12-13T23:59:59"},
		{"10분 전에 서버가 죽었어", "2026-12-14T09:15:00", "2026-12-14T09:30:00"},
		{"2시간 전에 느려졌어", "2026-12-14T07:00:00", "2026-12-14T08:00:00"},
		{"방금 오류", "2026-12-14T09:15:00", "2026-12-14T09:30:00"},
		{"세시 반에 결제 실패", "2026-12-14T03:20:00", "2026-12-14T03:40:00"},
		{"15시 반에 결제 실패", "2026-12-14T15:20:00", "2026-12-14T15:40:00"},
		{"새벽 2시에 배치가 멈췄어", "2026-12-14T01:30:00", "2026-12-14T02:30:00"},
		{"어제 밤 12시 배치", "2026-12-13T23:30:00", "2026-12-14T00:30:00"},
		{"3일 전 오전 10시", "2026-12-11T09:30:00", "2026-12-11T10:30:00"},
		{"12월 30일 장애", "2025-12-30T00:00:00", "2025-12-30T23:59:59"},
		{"한 시간 전에 서버가 죽었어", "2026-12-14T08:00:00", "2026-12-14T09:00:00"},
		{"두 시간째 느려요", "2026-12-14T07:25:00", "2026-12-14T09:30:00"},
		{"30분 동안 접속이 안 돼", "2026-12-14T08:55:00", "2026-12-14T09:30:00"},
		{"9시 5분 전에 끊겼어", "2026-12-14T08:45:00", "2026-12-14T09:05:00"},
		{"오늘 세시에 결제 실패", "2026-12-14T02:30:00", "2026-12-14T03:30:00"},
		{"시스템이 오후 3시부터 느려", "2026-12-14T14:30:00", "2026-12-14T15:30:00"},
	} {
		from, to, ok := timeWindow(c.q, now)
		if !ok || from.Format(TimeLayout) != c.from || to.Format(TimeLayout) != c.to {
			t.Errorf("%s: got %v %s ~ %s, want %s ~ %s", c.q, ok, from.Format(TimeLayout), to.Format(TimeLayout), c.from, c.to)
		}
	}
	for _, q := range []string{"DB 타임아웃 에러", "주문 API가 느려요", "13월 40일", "99시",
		"네 시스템이 느려", "한시적으로 막힘", "다시 시작하면 돼"} {
		if _, _, ok := timeWindow(q, now); ok {
			t.Errorf("%s: want no window", q)
		}
	}
}

func TestFilterDropsMadeUpTimeAndGenericWords(t *testing.T) {
	fake := &fakeServer{replies: []string{`{"from":"2026-12-13T07:40:00","to":"2026-12-13T08:00:00","levels":["ERROR"],"keywords":["order","Error","오류","api"]}`}}
	got, err := fake.start(t).Filter(context.Background(), "주문 API가 느려요", now, nil)
	if err != nil || got.From != "" || got.To != "" || strings.Join(got.Keywords, ",") != "order,api" {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestTimeWords(t *testing.T) {
	for q, want := range map[string]bool{
		"시스템이 느려요": false, "분석 서버가 죽었어": false, "전에 잘 되던 로그인이 안 돼": false,
		"지난주 금요일 장애": true, "점심때 느렸어": true, "3번 서버": false, "12/10 장애": true, "14:20에 끊김": true, "5일 전": true,
	} {
		if got := reTimeWords.MatchString(q); got != want {
			t.Errorf("%s: %v, want %v", q, got, want)
		}
	}
}
