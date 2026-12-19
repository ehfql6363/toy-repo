// Package ai turns a description of a situation ("어제 밤 11시쯤 결제가
// 실패했어") into search filters, using a chat model behind an
// OpenAI-compatible API: a local Ollama (http://127.0.0.1:11434/v1) or a
// company AI gateway. Only the question, the current time and the files'
// time ranges are sent; log lines never leave this program.
package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
)

// TimeLayout is the layout of Filter.From and Filter.To, the same as an
// HTML datetime-local input with seconds.
const TimeLayout = "2006-01-02T15:04:05"

// Levels the model may choose from.
var levels = []string{"TRACE", "DEBUG", "INFO", "WARN", "ERROR", "FATAL"}

// Filter is what the model answers: search filters for the log UI.
// Empty From, To or Levels mean no filter.
type Filter struct {
	From     string   `json:"from"`
	To       string   `json:"to"`
	Levels   []string `json:"levels"`
	Keywords []string `json:"keywords"`
}

// FileRange tells the model which times the loaded logs cover.
type FileRange struct {
	Name, First, Last string
}

// Client calls the chat completions endpoint at BaseURL.
type Client struct {
	BaseURL string // e.g. http://127.0.0.1:11434/v1
	Model   string
	APIKey  string // sent as a Bearer token when set
	HTTP    *http.Client

	basic atomic.Bool // the server refused the optional fields once; stop sending them
}

// minWindow is the narrowest time window a filter keeps.
const minWindow = 20 * time.Minute

// ErrUnreachable means no AI server answered at BaseURL.
var ErrUnreachable = errors.New("AI server unreachable")

// ErrTimeout means the AI server took longer than the HTTP client allows.
var ErrTimeout = errors.New("AI server timed out")

// ErrModelMissing means the server lists its models and Model is not one.
var ErrModelMissing = errors.New("model not installed")

func transportError(ctx context.Context, err error) error {
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case os.IsTimeout(err):
		return ErrTimeout
	}
	return fmt.Errorf("%w: %v", ErrUnreachable, err)
}

// Check asks the server for its model list. It returns nil when the model
// is listed, or when the server has no list to ask (some gateways).
func (c *Client) Check(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.BaseURL, "/")+"/models", nil)
	if err != nil {
		return err
	}
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return transportError(ctx, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return &StatusError{resp.StatusCode, firstLine(string(raw))}
	default:
		return nil
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &list) != nil || len(list.Data) == 0 {
		return nil
	}
	for _, m := range list.Data {
		// Ollama lists "qwen2.5:3b"; a bare "qwen2.5" means ":latest".
		if m.ID == c.Model || m.ID == c.Model+":latest" {
			return nil
		}
	}
	return ErrModelMissing
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

// StatusError is a non-200 answer from the AI server.
type StatusError struct {
	Code int
	Body string // first line, at most 200 bytes
}

func (e *StatusError) Error() string { return fmt.Sprintf("AI server answered %d: %s", e.Code, e.Body) }

// ErrNotUnderstood means the model gave no valid filter, even when asked again.
var ErrNotUnderstood = errors.New("the AI answer was not a valid search filter")

// Filter asks the model for search filters for question. now and the file
// ranges give it the context to resolve "어제" or "10분 전".
func (c *Client) Filter(ctx context.Context, question string, now time.Time, files []FileRange) (Filter, error) {
	f, err := c.askModel(ctx, question, now, files)
	if err != nil {
		return f, err
	}
	if from, to, ok := timeWindow(question, now); ok {
		f.From, f.To = from.Format(TimeLayout), to.Format(TimeLayout)
	} else if !reTimeWords.MatchString(question) {
		f.From, f.To = "", "" // the model made a time up; it would hide every hit
	}
	var kw []string
	for _, k := range f.Keywords {
		if !genericWords[strings.ToLower(k)] {
			kw = append(kw, k)
		}
	}
	f.Keywords = kw
	// A small model often keeps only ERROR, but lockouts, 401s and slow
	// queries are logged as WARN. Never narrow below WARN.
	if len(f.Levels) > 0 {
		for _, l := range []string{"WARN", "ERROR", "FATAL"} {
			if !slices.Contains(f.Levels, l) {
				f.Levels = append(f.Levels, l)
			}
		}
	}
	if f.From == "" && f.To == "" && len(f.Levels) == 0 && len(f.Keywords) == 0 {
		return Filter{}, ErrNotUnderstood
	}
	return f, nil
}

// stopWords are question words that match too many log lines to help.
var stopWords = map[string]bool{
	"로그": true, "원인": true, "확인": true, "지금": true, "시간": true, "사람": true, "고객": true, "계속": true,
	"이상": true, "장애": true, "서버": true, "서비스": true, "화면": true, "정상": true, "처리": true, "요청": true,
	"사용자": true, "실행": true, "에러": true, "오류": true, "문제": true,
}

// QuestionWords lists words of the question that may be in the logs as
// they are: "메일이" may be logged as "메일", "203.0.113.77" as itself. A
// 3B model turns them into English ("email", "ip") and misses the line.
// Each entry holds the forms to try, best first. The caller keeps the
// first form a loaded log contains.
func QuestionWords(q string) [][]string {
	var out [][]string
	tokens := strings.FieldsFunc(q, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune(".-_", r)
	})
	for _, t := range tokens {
		t = strings.Trim(t, ".-_")
		rs := []rune(t)
		switch {
		case len(rs) == 0:
		case rs[0] < unicode.MaxASCII:
			// Only identifiers: IPs, error codes, warehouse W21. Plain English
			// words the model already gives.
			if len(rs) >= 3 && strings.ContainsFunc(t, unicode.IsDigit) && !reHHMM.MatchString(t) && !strings.HasSuffix(t, "am") && !strings.HasSuffix(t, "pm") {
				out = append(out, []string{t})
			}
		case unicode.Is(unicode.Hangul, rs[0]) && len(rs) >= 2 && !reTimeWords.MatchString(t) && !reAgo.MatchString(t) && len(clocks(t)) == 0:
			var forms []string
			if last := rs[len(rs)-1]; len(rs) > 2 && strings.ContainsRune("이가은는을를에도요의와과로", last) {
				forms = append(forms, string(rs[:len(rs)-1])) // 메일이 -> 메일
			} else {
				forms = append(forms, t)
			}
			if len(rs) > 2 {
				forms = append(forms, string(rs[:2])) // 실패햇어요 -> 실패
			}
			forms = slices.DeleteFunc(forms, func(f string) bool { return stopWords[f] || genericWords[f] })
			if len(forms) > 0 {
				out = append(out, slices.Compact(forms))
			}
		}
	}
	return out
}

func (c *Client) askModel(ctx context.Context, question string, now time.Time, files []FileRange) (Filter, error) {
	msgs := []message{
		{Role: "system", Content: systemPrompt(now, files)},
		{Role: "user", Content: question},
	}
	answer, err := c.chat(ctx, msgs)
	if err != nil {
		return Filter{}, err
	}
	f, err := parseFilter(answer)
	if err == nil {
		return f, nil
	}

	// Ask once more, saying what was wrong.
	msgs = append(msgs,
		message{Role: "assistant", Content: answer},
		message{Role: "user", Content: "That answer is invalid: " + err.Error() + ". Reply with only the JSON object."})
	answer, err2 := c.chat(ctx, msgs)
	if err2 != nil {
		return Filter{}, err2
	}
	if f, err = parseFilter(answer); err != nil {
		return Filter{}, fmt.Errorf("%w: %v", ErrNotUnderstood, err)
	}
	return f, nil
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

var schema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "from": {"type": "string"},
    "to": {"type": "string"},
    "levels": {"type": "array", "items": {"type": "string", "enum": ["TRACE","DEBUG","INFO","WARN","ERROR","FATAL"]}},
    "keywords": {"type": "array", "items": {"type": "string"}}
  },
  "required": ["from", "to", "levels", "keywords"],
  "additionalProperties": false
}`)

// chat sends one chat completion request and returns the reply text.
// It also sends optional fields that not every server knows; a server that
// refuses them gets the request again without them, and never gets them again.
func (c *Client) chat(ctx context.Context, msgs []message) (string, error) {
	req := map[string]any{"model": c.Model, "messages": msgs, "temperature": 0, "stream": false}
	optional := map[string]any{
		"response_format": map[string]any{
			"type":        "json_schema",
			"json_schema": map[string]any{"name": "log_filter", "strict": true, "schema": schema},
		},
		// The filter JSON is ~100 tokens; the cap stops a rambling model from holding a CPU for minutes.
		"max_tokens": 300,
		// Thinking adds no value to a short JSON answer and takes minutes on a CPU-only PC.
		"reasoning_effort": "none",
	}
	if !c.basic.Load() {
		maps.Copy(req, optional)
	}
	text, status, err := c.post(ctx, req)
	if err != nil && (status == http.StatusBadRequest || status == http.StatusUnprocessableEntity) && !c.basic.Load() {
		c.basic.Store(true)
		for k := range optional {
			delete(req, k)
		}
		text, _, err = c.post(ctx, req)
	}
	return text, err
}

func (c *Client) post(ctx context.Context, body map[string]any) (string, int, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return "", 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.BaseURL, "/")+"/chat/completions", bytes.NewReader(b))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return "", 0, transportError(ctx, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", resp.StatusCode, err
	}
	if resp.StatusCode != http.StatusOK {
		return "", resp.StatusCode, &StatusError{resp.StatusCode, firstLine(string(raw))}
	}
	var out struct {
		Choices []struct {
			Message message `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Choices) == 0 {
		return "", resp.StatusCode, fmt.Errorf("AI server sent an unexpected response: %s", firstLine(string(raw)))
	}
	return out.Choices[0].Message.Content, resp.StatusCode, nil
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

func systemPrompt(now time.Time, files []FileRange) string {
	day := func(d int) string { return now.AddDate(0, 0, d).Format("2006-01-02 (Monday)") }
	var b strings.Builder
	b.WriteString(`You turn a user's description of a problem into search filters for application logs.
The user writes in Korean; the logs are mostly in English.
Reply with only one JSON object, no other text:
{"from": "YYYY-MM-DDTHH:MM:SS" or "", "to": "YYYY-MM-DDTHH:MM:SS" or "", "levels": [...], "keywords": [...]}

Rules:
- from/to: the time window, in the same local time as "Now". Copy dates from the calendar below; do not compute them.
  "around 11 PM" (11시쯤) -> 22:50:00 to 23:10:00. "yesterday" (어제) with no time -> the whole day 00:00:00 to 23:59:59.
  "N minutes ago" (N분 전) -> from Now minus N minutes, minus 5 more, to Now.
  Night (밤) 7-11 means 19-23; morning (오전/아침) means AM; afternoon (오후) adds 12.
  Use "" for both when no time is mentioned.
- levels: TRACE, DEBUG, INFO, WARN, ERROR, FATAL. Failures, errors, crashes -> ["WARN","ERROR","FATAL"]. Otherwise [].
- keywords: 2 to 8 single words that would appear in the log lines. ENGLISH FIRST, then the Korean word.
  Include common log synonyms: crash -> "exception", "fatal", "shutdown"; slow -> "slow", "latency", "timeout".
  Never a sentence. Never a word like "error" or "오류" alone: the level already covers it.

Example. Now: 2026-03-04T15:00:00. Question: 어제 밤 11시쯤 결제가 실패했어요
{"from":"2026-03-03T22:50:00","to":"2026-03-03T23:10:00","levels":["WARN","ERROR","FATAL"],"keywords":["payment","pay","fail","결제","실패"]}
Example. Question: DB 연결이 자꾸 끊겨요
{"from":"","to":"","levels":["WARN","ERROR","FATAL"],"keywords":["db","database","connection","connect","timeout","refused","연결"]}

`)
	fmt.Fprintf(&b, "Now: %s (%s)\n", now.Format(TimeLayout), now.Format("Monday"))
	fmt.Fprintf(&b, "Calendar: today (오늘) %s, yesterday (어제) %s, the day before (그저께) %s\n", day(0), day(-1), day(-2))
	if len(files) > 0 {
		b.WriteString("Loaded log files and their time ranges:\n")
		for _, f := range files {
			fmt.Fprintf(&b, "- %s: %s ~ %s\n", f.Name, f.First, f.Last)
		}
	}
	return b.String()
}

// parseFilter reads the model's answer. It takes the text from the first
// "{" to the last "}", so code fences or a sentence around the JSON do
// not matter, then checks every field.
func parseFilter(answer string) (Filter, error) {
	start, end := strings.Index(answer, "{"), strings.LastIndex(answer, "}")
	if start < 0 || end < start {
		return Filter{}, errors.New("no JSON object found")
	}
	var f Filter
	if err := json.Unmarshal([]byte(answer[start:end+1]), &f); err != nil {
		return Filter{}, fmt.Errorf("not valid JSON: %v", err)
	}
	for _, t := range []*string{&f.From, &f.To} {
		*t = strings.TrimSpace(*t)
		if *t == "" {
			continue
		}
		if _, err := time.Parse(TimeLayout, *t); err != nil {
			return Filter{}, fmt.Errorf("time %q is not in the form YYYY-MM-DDTHH:MM:SS", *t)
		}
	}
	if f.From != "" && f.To != "" {
		from, _ := time.Parse(TimeLayout, f.From)
		to, _ := time.Parse(TimeLayout, f.To)
		if from.After(to) {
			return Filter{}, fmt.Errorf("from %s is after to %s", f.From, f.To)
		}
		// Small models often give a one-minute window for "9시쯤"; a log event is rarely that exact.
		if to.Sub(from) < minWindow {
			pad := (minWindow - to.Sub(from)) / 2
			f.From, f.To = from.Add(-pad).Format(TimeLayout), to.Add(pad).Format(TimeLayout)
		}
	}

	var lv []string
	for _, l := range f.Levels {
		l = strings.ToUpper(strings.TrimSpace(l))
		for _, known := range levels {
			if l == known {
				lv = append(lv, l)
				break
			}
		}
	}
	f.Levels = lv

	var kw []string
	for _, k := range f.Keywords {
		if k = strings.TrimSpace(k); k != "" && len(k) <= 100 && len(kw) < 10 {
			kw = append(kw, k)
		}
	}
	f.Keywords = kw
	// A small model often keeps only ERROR, but lockouts, 401s and slow
	// queries are logged as WARN. Never narrow below WARN.
	if len(f.Levels) > 0 {
		for _, l := range []string{"WARN", "ERROR", "FATAL"} {
			if !slices.Contains(f.Levels, l) {
				f.Levels = append(f.Levels, l)
			}
		}
	}
	if f.From == "" && f.To == "" && len(f.Levels) == 0 && len(f.Keywords) == 0 {
		return Filter{}, errors.New("all fields are empty")
	}
	return f, nil
}
