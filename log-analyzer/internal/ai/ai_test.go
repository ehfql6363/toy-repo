package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

// fakeServer answers chat requests with the given replies in order and
// records the requests. A reply that starts with "HTTP " sets the status.
type fakeServer struct {
	replies  []string
	requests []map[string]any
	auth     []string
}

func (f *fakeServer) start(t *testing.T) *Client {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %s", r.URL.Path)
		}
		var req map[string]any
		json.NewDecoder(r.Body).Decode(&req)
		f.requests = append(f.requests, req)
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		reply := f.replies[0]
		f.replies = f.replies[1:]
		if code, ok := strings.CutPrefix(reply, "HTTP "); ok {
			w.WriteHeader(map[string]int{"400": 400, "500": 500}[code])
			w.Write([]byte(`{"error":"response_format not supported"}`))
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"role": "assistant", "content": reply}}}})
	}))
	t.Cleanup(srv.Close)
	return &Client{BaseURL: srv.URL + "/v1/", Model: "m"}
}

var now = time.Date(2026, 12, 14, 9, 30, 0, 0, time.UTC)

const good = `{"from":"2026-12-13T22:50:00","to":"2026-12-13T23:10:00","levels":["ERROR","FATAL"],"keywords":["결제","payment"]}`

var goodFilter = Filter{From: "2026-12-13T22:50:00", To: "2026-12-13T23:10:00", Levels: []string{"ERROR", "FATAL", "WARN"}, Keywords: []string{"결제", "payment"}}

func TestFilter(t *testing.T) {
	tests := []struct {
		name     string
		replies  []string
		want     Filter
		wantErr  error
		requests int
	}{
		{name: "valid json", replies: []string{good}, want: goodFilter, requests: 1},
		{name: "json wrapped in a code fence and prose", replies: []string{"Sure:\n```json\n" + good + "\n```\nHope it helps."}, want: goodFilter, requests: 1},
		{name: "invalid then valid on retry", replies: []string{"I think it was yesterday", good}, want: goodFilter, requests: 2},
		{name: "bad time then valid", replies: []string{`{"from":"yesterday","to":"","levels":[],"keywords":["x"]}`, good}, want: goodFilter, requests: 2},
		{name: "invalid twice", replies: []string{"no", "still no"}, wantErr: ErrNotUnderstood, requests: 2},
		{name: "server error is not retried as a parse failure", replies: []string{"HTTP 500"}, wantErr: errors.New("any"), requests: 1},
		{
			name:    "unknown levels and blank keywords are dropped",
			replies: []string{`{"from":"","to":"","levels":["error","CRITICAL"],"keywords":[" timeout ",""]}`},
			want:    Filter{Levels: []string{"ERROR", "WARN", "FATAL"}, Keywords: []string{"timeout"}}, requests: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeServer{replies: tt.replies}
			got, err := fake.start(t).Filter(context.Background(), "지난 주말 결제가 실패해요", now, []FileRange{{"app.log", "2026-12-13 00:00:00.000", "2026-12-14 09:00:00.000"}})
			if tt.wantErr != nil {
				if err == nil || (errors.Is(tt.wantErr, ErrNotUnderstood) && !errors.Is(err, ErrNotUnderstood)) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatal(err)
			} else if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
			if len(fake.requests) != tt.requests {
				t.Errorf("requests = %d, want %d", len(fake.requests), tt.requests)
			}
		})
	}
}

func TestFilterRequest(t *testing.T) {
	fake := &fakeServer{replies: []string{good}}
	c := fake.start(t)
	c.APIKey = "k-123"
	if _, err := c.Filter(context.Background(), "q", now, []FileRange{{"app.log", "a", "b"}}); err != nil {
		t.Fatal(err)
	}
	req := fake.requests[0]
	if fake.auth[0] != "Bearer k-123" || req["model"] != "m" || req["temperature"] != float64(0) || req["max_tokens"] != float64(300) || req["reasoning_effort"] != "none" || req["response_format"] == nil {
		t.Errorf("request = %v, auth %q", req, fake.auth[0])
	}
	system := req["messages"].([]any)[0].(map[string]any)["content"].(string)
	if !strings.Contains(system, "Now: 2026-12-14T09:30:00 (Monday)") || !strings.Contains(system, "- app.log: a ~ b") {
		t.Errorf("system prompt lacks context:\n%s", system)
	}
}

func TestFilterWithoutOptionalFields(t *testing.T) {
	// The server refuses the optional fields: retry without them, then never send them again.
	fake := &fakeServer{replies: []string{"HTTP 400", good, good}}
	c := fake.start(t)
	for i := 0; i < 2; i++ {
		if _, err := c.Filter(context.Background(), "q", now, nil); err != nil {
			t.Fatal(err)
		}
	}
	has := func(i int) bool {
		r := fake.requests[i]
		return r["response_format"] != nil || r["max_tokens"] != nil || r["reasoning_effort"] != nil
	}
	if len(fake.requests) != 3 || !has(0) || has(1) || has(2) {
		t.Errorf("optional fields sent: %v %v %v", has(0), has(1), has(2))
	}
	if fake.auth[0] != "" {
		t.Errorf("auth header sent without a key: %q", fake.auth[0])
	}
}

func TestParseFilterRejectsReversedRange(t *testing.T) {
	if _, err := parseFilter(`{"from":"2026-12-14T10:00:00","to":"2026-12-14T09:00:00","levels":[],"keywords":[]}`); err == nil {
		t.Error("want error for from after to")
	}
	if _, err := parseFilter(`{"from":"","to":"","levels":[],"keywords":[]}`); err == nil {
		t.Error("want error for an empty filter")
	}
}

func TestParseFilterWidensNarrowWindow(t *testing.T) {
	f, err := parseFilter(`{"from":"2026-12-10T09:00:00","to":"2026-12-10T09:01:00","levels":[],"keywords":[]}`)
	if err != nil || f.From != "2026-12-10T08:50:30" || f.To != "2026-12-10T09:10:30" {
		t.Errorf("got %+v, %v", f, err)
	}
}

func TestSystemPromptCalendar(t *testing.T) {
	p := systemPrompt(now, nil)
	for _, want := range []string{"Now: 2026-12-14T09:30:00 (Monday)", "yesterday (어제) 2026-12-13 (Sunday)", "(그저께) 2026-12-12 (Saturday)"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
}

func TestFilterRulesOverrideModelTime(t *testing.T) {
	// The model says 22:50-23:10 for 2026-12-13; the question names 12월 10일.
	fake := &fakeServer{replies: []string{good}}
	got, err := fake.start(t).Filter(context.Background(), "12월 10일 오전 9시쯤 결제 실패", now, nil)
	if err != nil || got.From != "2026-12-10T08:30:00" || got.To != "2026-12-10T09:30:00" || got.Keywords[1] != "payment" {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestCheck(t *testing.T) {
	for _, c := range []struct {
		name, body string
		code       int
		want       error
	}{
		{"listed", `{"data":[{"id":"m:latest"}]}`, 200, nil},
		{"missing", `{"data":[{"id":"other"}]}`, 200, ErrModelMissing},
		{"no list", `not found`, 404, nil},
		{"bad key", `denied`, 401, &StatusError{}},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.code)
			w.Write([]byte(c.body))
		}))
		err := (&Client{BaseURL: srv.URL, Model: "m"}).Check(context.Background())
		var se *StatusError
		if ok := (c.want == nil && err == nil) || (c.want == ErrModelMissing && errors.Is(err, ErrModelMissing)) ||
			(c.code == 401 && errors.As(err, &se) && se.Code == 401); !ok {
			t.Errorf("%s: err = %v", c.name, err)
		}
		srv.Close()
		if err := (&Client{BaseURL: srv.URL, Model: "m"}).Check(context.Background()); !errors.Is(err, ErrUnreachable) {
			t.Errorf("closed server: err = %v", err)
		}
	}
}

func TestQuestionWords(t *testing.T) {
	got := QuestionWords("목요일 오후 두시 메일이 안감, 203.0.113.77 W21 503 at 2am 13:45 결재가 실패햇어요 로그인 로그 좀 ㅠㅠ")
	want := [][]string{{"메일"}, {"안감"}, {"203.0.113.77"}, {"W21"}, {"503"}, {"결재"}, {"실패햇어", "실패"}, {"로그인"}, {"ㅠㅠ"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}
