// Package server serves the HTTP API and the embedded web UI.
package server

import (
	"compress/gzip"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ehfql6363/toy-repo/log-analyzer/internal/ai"
	"github.com/ehfql6363/toy-repo/log-analyzer/internal/parser"
	"github.com/ehfql6363/toy-repo/log-analyzer/internal/search"
	"github.com/ehfql6363/toy-repo/log-analyzer/internal/store"
)

// Config holds server settings.
type Config struct {
	MaxUploadBytes int64          // cap on one upload request body, as sent (compressed)
	MaxDataBytes   int64          // cap on the estimated memory of all stored files; 0 means none
	Loc            *time.Location // zone for timestamps without one, and for display
	AllowedHosts   []string       // host names accepted besides localhost, 127.0.0.1 and ::1
	AI             *ai.Client     // nil turns the "describe the situation" search off
}

const (
	defaultLimit = 500
	maxLimit     = 5000
	timeLayout   = "2006-01-02 15:04:05.000"
)

type server struct {
	cfg   Config
	store *store.Store
	hosts map[string]bool
	cache searchCache
}

// searchCache keeps the last query's full result, so paging through it
// ("더 보기") does not filter and sort every entry again.
type searchCache struct {
	mu  sync.Mutex
	key string
	res search.Result
}

// run returns the result for q over the files ids, from the cache when the
// query and the store are unchanged. Searches run one at a time.
func (c *searchCache) run(st *store.Store, ids []string, q search.Query) (search.Result, error) {
	sources, version := st.Sources(ids)
	key, err := cacheKey(version, ids, q)
	if err != nil {
		return search.Result{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if key == c.key {
		return c.res, nil
	}
	res, err := search.Run(sources, q)
	if err != nil {
		return search.Result{}, err
	}
	c.key, c.res = key, res
	return res, nil
}

func cacheKey(version uint64, ids []string, q search.Query) (string, error) {
	ids = slices.Clone(ids)
	slices.Sort(ids)
	levels := slices.Clone(q.Levels)
	slices.Sort(levels)
	b, err := json.Marshal([]any{version, ids, levels, q.From.UnixNano(), q.To.UnixNano(), q.Text, q.Regex, q.CaseSensitive, q.WholeWord})
	return string(b), err
}

// New returns the handler for the API and the static UI in static.
func New(cfg Config, st *store.Store, static fs.FS) http.Handler {
	if cfg.Loc == nil {
		cfg.Loc = time.Local
	}
	s := &server{cfg: cfg, store: st, hosts: map[string]bool{"localhost": true, "127.0.0.1": true, "::1": true}}
	for _, h := range cfg.AllowedHosts {
		s.hosts[strings.ToLower(h)] = true
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/files", s.listFiles)
	mux.HandleFunc("POST /api/files", s.uploadFiles)
	mux.HandleFunc("DELETE /api/files/{id}", s.deleteFile)
	mux.HandleFunc("POST /api/search", s.search)
	mux.HandleFunc("POST /api/export", s.export)
	mux.HandleFunc("GET /api/files/{id}/context", s.context)
	mux.HandleFunc("GET /api/ai", s.aiStatus)
	mux.HandleFunc("POST /api/ask", s.ask)
	mux.HandleFunc("POST /api/causes", s.causes)
	mux.Handle("GET /", http.FileServerFS(static))
	return s.guard(mux)
}

// guard rejects requests that do not come from this machine's browser.
//   - Host check: blocks DNS-rebinding pages from reading the API.
//   - Origin and Sec-Fetch-Site checks on writes: block other sites,
//     including other ports on localhost, from posting to it.
func (s *server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")

		if !s.hosts[hostOnly(r.Host)] {
			http.Error(w, "host not allowed", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			// Browsers send Sec-Fetch-Site even where they leave Origin out.
			// "same-site" is refused too: another port on localhost is the
			// same site, but a different origin.
			if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
				http.Error(w, "cross-origin request refused", http.StatusForbidden)
				return
			}
			if o := r.Header.Get("Origin"); o != "" {
				u, err := url.Parse(o)
				if err != nil || !strings.EqualFold(u.Host, r.Host) {
					http.Error(w, "cross-origin request refused", http.StatusForbidden)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

func hostOnly(hostport string) string {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = hostport
	}
	return strings.ToLower(strings.Trim(host, "[]"))
}

type fileJSON struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Size        int64          `json:"size"`
	Lines       int            `json:"lines"`
	Entries     int            `json:"entries"`
	First       string         `json:"first"`
	Last        string         `json:"last"`
	LevelCounts map[string]int `json:"levelCounts"`
}

func (s *server) fileJSON(f *store.File) fileJSON {
	return fileJSON{
		ID: f.ID, Name: f.Name, Size: f.Size, Lines: f.Lines, Entries: len(f.Entries),
		First: s.formatTime(f.First), Last: s.formatTime(f.Last),
		LevelCounts: levelCountsJSON(f.LevelCounts),
	}
}

func (s *server) formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.In(s.cfg.Loc).Format(timeLayout)
}

func levelCountsJSON(m map[parser.Level]int) map[string]int {
	out := make(map[string]int, len(m))
	for l, n := range m {
		out[levelName(l)] = n
	}
	return out
}

func levelName(l parser.Level) string {
	if l == parser.LevelUnknown {
		return "UNKNOWN"
	}
	return string(l)
}

func (s *server) listFiles(w http.ResponseWriter, r *http.Request) {
	out := []fileJSON{}
	for _, f := range s.store.List() {
		out = append(out, s.fileJSON(f))
	}
	writeJSON(w, http.StatusOK, out)
}

// uploadFiles streams each multipart file straight into the parser,
// without writing it to disk. Files ending in .gz are decompressed.
func (s *server) uploadFiles(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, s.cfg.MaxUploadBytes)
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "multipart/form-data 요청이 아닙니다")
		return
	}

	var (
		added   []*store.File
		pending int64 // cost of the files parsed so far in this request
	)
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			s.uploadFailed(w, err, "")
			return
		}
		name := part.FileName()
		if name == "" {
			part.Close()
			continue
		}
		name = displayName(name)
		budget := int64(-1) // no limit
		if s.cfg.MaxDataBytes > 0 {
			budget = s.cfg.MaxDataBytes - s.store.Used() - pending
			if budget <= 0 {
				part.Close()
				s.uploadFailed(w, store.ErrMemoryLimit, name)
				return
			}
		}
		f, err := s.parsePart(part, name, budget)
		part.Close()
		if err != nil {
			s.uploadFailed(w, err, name)
			return
		}
		added = append(added, f)
		pending += f.Cost()
	}
	if len(added) == 0 {
		writeError(w, http.StatusBadRequest, "업로드된 파일이 없습니다")
		return
	}

	// Store only once every file parsed, so a failed upload adds nothing.
	// AddAll checks the limit again: another upload may have been stored
	// while this one was parsing.
	if err := s.store.AddAll(added, s.cfg.MaxDataBytes); err != nil {
		s.uploadFailed(w, err, "")
		return
	}
	out := make([]fileJSON, 0, len(added))
	for _, f := range added {
		out = append(out, s.fileJSON(f))
	}
	writeJSON(w, http.StatusCreated, out)
}

// errDataLimit is returned while reading a file that alone exceeds the budget.
var errDataLimit = errors.New("data limit reached")

// parsePart parses one uploaded file. budget caps its estimated memory
// (decompressed bytes plus per-entry overhead); -1 means no cap. The byte
// and entry caps are checked separately while parsing, so parsing stops
// early, and the total is checked once at the end.
func (s *server) parsePart(part io.Reader, name string, budget int64) (*store.File, error) {
	src := part
	if strings.HasSuffix(strings.ToLower(name), ".gz") {
		zr, err := gzip.NewReader(part)
		if err != nil {
			return nil, fmt.Errorf("gzip 파일을 열 수 없습니다: %w", err)
		}
		defer zr.Close()
		src = zr
	}
	sized := &countingReader{r: src, limit: budget}
	p := parser.Parser{Loc: s.cfg.Loc}
	if budget >= 0 {
		p.MaxEntries = int(budget/store.EntryOverhead) + 1
	}
	entries, lines, err := p.Parse(sized)
	if err != nil {
		return nil, err
	}
	f := store.NewFile(name, sized.n, lines, entries)
	if budget >= 0 && f.Cost() > budget {
		return nil, store.ErrMemoryLimit
	}
	return f, nil
}

func (s *server) uploadFailed(w http.ResponseWriter, err error, name string) {
	if errors.Is(err, errDataLimit) || errors.Is(err, parser.ErrTooManyEntries) || errors.Is(err, store.ErrMemoryLimit) {
		writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf(
			"메모리 한도(%d MB)를 넘습니다. 압축을 푼 크기와 로그 줄 수로 계산합니다. 다른 파일을 지우거나 -max-memory-mb 옵션으로 늘리세요",
			s.cfg.MaxDataBytes>>20))
		return
	}
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		writeError(w, http.StatusRequestEntityTooLarge,
			fmt.Sprintf("업로드 용량 제한(%d MB)을 넘었습니다. -max-upload-mb 옵션으로 늘릴 수 있습니다", s.cfg.MaxUploadBytes>>20))
		return
	}
	msg := err.Error()
	if name != "" {
		msg = name + ": " + msg
	}
	writeError(w, http.StatusBadRequest, msg)
}

// displayName keeps only the base name of a client-supplied file name.
// It is used as a label only, never as a path.
func displayName(name string) string {
	name = strings.ReplaceAll(name, `\`, "/")
	name = path.Base(name)
	if !utf8.ValidString(name) {
		name = strings.ToValidUTF8(name, "?")
	}
	if len(name) > 255 {
		name = name[:255]
		for !utf8.ValidString(name) {
			name = name[:len(name)-1]
		}
	}
	return name
}

// countingReader counts the bytes read. With limit >= 0 it fails with
// errDataLimit once more than limit bytes have been read.
type countingReader struct {
	r     io.Reader
	n     int64
	limit int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.limit >= 0 && c.n > c.limit {
		return n, errDataLimit
	}
	return n, err
}

func (s *server) deleteFile(w http.ResponseWriter, r *http.Request) {
	if !s.store.Delete(r.PathValue("id")) {
		writeError(w, http.StatusNotFound, "파일을 찾을 수 없습니다")
		return
	}
	// The cached hits point into the deleted file; drop them so its memory is freed.
	s.cache.mu.Lock()
	s.cache.key, s.cache.res = "", search.Result{}
	s.cache.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

type searchRequest struct {
	Files         []string `json:"files"`
	Levels        []string `json:"levels"`
	From          string   `json:"from"`
	To            string   `json:"to"`
	Text          string   `json:"text"`
	Regex         bool     `json:"regex"`
	CaseSensitive bool     `json:"caseSensitive"`
	WholeWord     bool     `json:"wholeWord"`
	Offset        int      `json:"offset"`
	Limit         int      `json:"limit"`
}

type hitJSON struct {
	FileID     string   `json:"fileId"`
	File       string   `json:"file"`
	Line       int      `json:"line"`
	Time       string   `json:"time"`
	Level      string   `json:"level"`
	Message    string   `json:"message"`
	Highlights [][2]int `json:"highlights"` // UTF-16 offsets, for JavaScript strings
}

type searchResponse struct {
	Total       int            `json:"total"`
	Offset      int            `json:"offset"`
	Hits        []hitJSON      `json:"hits"`
	LevelCounts map[string]int `json:"levelCounts"`
}

// readSearch decodes a search request and builds its query. On a bad
// request it writes the error and returns ok false.
func (s *server) readSearch(w http.ResponseWriter, r *http.Request) (req searchRequest, q search.Query, ok bool) {
	// Requiring JSON also means a cross-site form cannot send this request.
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "Content-Type은 application/json이어야 합니다")
		return req, q, false
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "요청 형식이 잘못되었습니다: "+err.Error())
		return req, q, false
	}

	q = search.Query{Text: req.Text, Regex: req.Regex, CaseSensitive: req.CaseSensitive, WholeWord: req.WholeWord}
	for _, l := range req.Levels {
		if strings.EqualFold(l, "UNKNOWN") {
			q.Levels = append(q.Levels, parser.LevelUnknown)
		} else {
			q.Levels = append(q.Levels, parser.Level(strings.ToUpper(l)))
		}
	}
	var err error
	if q.From, err = s.parseInputTime(req.From, false); err != nil {
		writeError(w, http.StatusBadRequest, "시작 시각 형식이 잘못되었습니다")
		return req, q, false
	}
	if q.To, err = s.parseInputTime(req.To, true); err != nil {
		writeError(w, http.StatusBadRequest, "종료 시각 형식이 잘못되었습니다")
		return req, q, false
	}
	return req, q, true
}

func (s *server) search(w http.ResponseWriter, r *http.Request) {
	req, q, ok := s.readSearch(w, r)
	if !ok {
		return
	}
	limit := req.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	if limit > maxLimit {
		limit = maxLimit
	}

	res, err := s.cache.run(s.store, req.Files, q)
	if err != nil {
		writeError(w, http.StatusBadRequest, "검색어 오류: "+err.Error())
		return
	}

	page := res.Page(req.Offset, limit)
	out := searchResponse{Total: len(res.Hits), Offset: max(req.Offset, 0), Hits: make([]hitJSON, 0, len(page)), LevelCounts: levelCountsJSON(res.LevelCounts)}
	for _, h := range page {
		out.Hits = append(out.Hits, hitJSON{
			FileID: h.SourceID, File: h.SourceName, Line: h.Entry.Line,
			Time: s.formatTime(h.Entry.Time), Level: levelName(h.Entry.Level),
			Message: h.Entry.Message, Highlights: utf16Ranges(h.Entry.Message, h.Ranges),
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func first[T any](s []T, n int) []T { return s[:min(n, len(s))] }

// maxCauseWindow keeps Causes from templating a whole multi-day log.
const maxCauseWindow = 6 * time.Hour

type causeJSON struct {
	hitJSON
	Reason string `json:"reason"`
}

// causes lists rare lines in and just before the searched time range.
// It uses the request's files and time range only; text and level
// filters would hide the INFO line that is often the real cause.
func (s *server) causes(w http.ResponseWriter, r *http.Request) {
	req, q, ok := s.readSearch(w, r)
	if !ok {
		return
	}
	switch {
	case q.From.IsZero() && q.To.IsZero():
		writeError(w, http.StatusBadRequest, "원인 후보를 보려면 시작·종료 시각이 필요합니다")
		return
	case q.From.IsZero():
		q.From = q.To.Add(-time.Hour)
	case q.To.IsZero():
		q.To = q.From.Add(time.Hour)
	}
	if q.To.Sub(q.From) > maxCauseWindow {
		writeError(w, http.StatusBadRequest, "원인 후보는 6시간 이내 범위에서만 찾습니다. 시간 범위를 좁혀 주세요")
		return
	}
	sources, _ := s.store.Sources(req.Files)
	out := []causeJSON{}
	for _, c := range search.Causes(sources, q.From, q.To, 10) {
		out = append(out, causeJSON{hitJSON{
			FileID: c.SourceID, File: c.SourceName, Line: c.Entry.Line,
			Time: s.formatTime(c.Entry.Time), Level: levelName(c.Entry.Level),
			Message: c.Entry.Message, Highlights: [][2]int{},
		}, c.Reason})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) aiStatus(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"enabled": s.cfg.AI != nil}
	if s.cfg.AI != nil {
		out["model"] = s.cfg.AI.Model
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if err := s.cfg.AI.Check(ctx); err != nil {
			_, out["problem"] = s.aiError(err)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// aiError turns an AI client error into a status and a Korean message
// that says what to do. It never includes the API key: the client's
// errors carry none.
func (s *server) aiError(err error) (int, string) {
	model, url := s.cfg.AI.Model, s.cfg.AI.BaseURL
	var se *ai.StatusError
	switch {
	case errors.Is(err, ai.ErrNotUnderstood):
		return http.StatusUnprocessableEntity, "AI가 검색 조건을 만들지 못했습니다. 시간·증상을 넣어 다르게 표현해 보세요"
	case errors.Is(err, context.Canceled):
		return 499, "취소했습니다"
	case errors.Is(err, ai.ErrUnreachable):
		return http.StatusBadGateway, fmt.Sprintf("AI 서버(%s)에 연결할 수 없습니다. Ollama라면 'ollama serve'가 실행 중인지 확인하세요", url)
	case errors.Is(err, ai.ErrTimeout), errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "AI 응답이 너무 오래 걸립니다. 더 작은 모델을 쓰거나 잠시 후 다시 시도하세요"
	case errors.Is(err, ai.ErrModelMissing), errors.As(err, &se) && se.Code == http.StatusNotFound:
		return http.StatusBadGateway, fmt.Sprintf("모델 '%s'이(가) 설치되어 있지 않습니다. Ollama라면 'ollama pull %s'로 받으세요", model, model)
	case errors.As(err, &se) && (se.Code == http.StatusUnauthorized || se.Code == http.StatusForbidden):
		return http.StatusBadGateway, "AI 서버가 인증을 거부했습니다. 환경변수 LOG_ANALYZER_AI_KEY의 API 키를 확인하세요"
	}
	return http.StatusBadGateway, "AI 호출 실패: " + err.Error()
}

type askResponse struct {
	ai.Filter
	Text    string   `json:"text"`    // keywords as one regex for the search box
	Dropped []string `json:"dropped"` // keywords left out because no loaded log has them
}

// ask turns a description of a situation into search filters. The UI puts
// them in the search form, so the user sees and can fix them, and searches.
func (s *server) ask(w http.ResponseWriter, r *http.Request) {
	if s.cfg.AI == nil {
		writeError(w, http.StatusNotFound, "AI가 설정되지 않았습니다. -ai-model 옵션으로 켜세요")
		return
	}
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "Content-Type은 application/json이어야 합니다")
		return
	}
	var req struct {
		Question string `json:"question"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "요청 형식이 잘못되었습니다: "+err.Error())
		return
	}
	if req.Question = strings.TrimSpace(req.Question); req.Question == "" || utf8.RuneCountInString(req.Question) > 1000 {
		writeError(w, http.StatusBadRequest, "상황 설명은 1~1000자로 적어 주세요")
		return
	}

	var files []ai.FileRange
	for _, f := range s.store.List() {
		files = append(files, ai.FileRange{Name: f.Name, First: s.formatTime(f.First), Last: s.formatTime(f.Last)})
	}
	f, err := s.cfg.AI.Filter(r.Context(), req.Question, time.Now().In(s.cfg.Loc), files)
	if err != nil {
		code, msg := s.aiError(err)
		writeError(w, code, msg)
		return
	}

	// Keep only keywords that occur in the loaded logs: a small model's
	// guesses ("죽음") would otherwise widen the OR search with noise.
	// If none occurs, keep them all so the user sees why nothing matched.
	sources, _ := s.store.Sources(nil)
	var found, missing []string
	for _, k := range f.Keywords {
		if ok, err := search.Contains(sources, k); err == nil && ok {
			found = append(found, k)
		} else {
			missing = append(missing, k)
		}
	}
	// Add the question's own words that the logs hold: the model writes
	// "email" where the log says "메일". Capped: each absent word is a full scan.
	if len(sources) > 0 {
		for _, forms := range first(ai.QuestionWords(req.Question), 8) {
			for _, w := range forms {
				if slices.ContainsFunc(found, func(k string) bool { return strings.EqualFold(k, w) }) {
					break
				}
				if ok, err := search.Contains(sources, w); err == nil && ok {
					found = append(found, w)
					break
				}
			}
		}
	}
	if len(found) > 0 {
		f.Keywords = found
	} else {
		missing = nil
	}
	quoted := make([]string, len(f.Keywords))
	for i, k := range f.Keywords {
		quoted[i] = regexp.QuoteMeta(k)
	}
	writeJSON(w, http.StatusOK, askResponse{Filter: f, Text: strings.Join(quoted, "|"), Dropped: missing})
}

// parseInputTime reads a time from an HTML datetime-local input, in the
// configured zone. For the end bound, a time given to the minute or second
// covers that whole minute or second, so "to 06:10" includes 06:10:30.
func (s *server) parseInputTime(v string, end bool) (time.Time, error) {
	if v == "" {
		return time.Time{}, nil
	}
	v = strings.Replace(v, " ", "T", 1)
	// The seconds layout also accepts a fractional second; with one, the
	// time is exact and is not widened.
	layouts := []struct {
		layout string
		span   time.Duration
	}{
		{"2006-01-02T15:04:05", time.Second},
		{"2006-01-02T15:04", time.Minute},
	}
	for _, l := range layouts {
		t, err := time.ParseInLocation(l.layout, v, s.cfg.Loc)
		if err != nil {
			continue
		}
		if end && l.span > 0 && !strings.Contains(v, ".") {
			t = t.Add(l.span - time.Nanosecond)
		}
		return t, nil
	}
	return time.Time{}, fmt.Errorf("bad time %q", v)
}

// utf16Ranges converts byte offsets in s to UTF-16 code unit offsets.
// Ranges are sorted and do not overlap, so one pass over s is enough.
func utf16Ranges(s string, ranges [][2]int) [][2]int {
	if len(ranges) == 0 {
		return nil
	}
	out := make([][2]int, len(ranges))
	bytePos, u16 := 0, 0
	advance := func(to int) int {
		for bytePos < to {
			r, size := utf8.DecodeRuneInString(s[bytePos:])
			if r >= 0x10000 {
				u16 += 2
			} else {
				u16++
			}
			bytePos += size
		}
		return u16
	}
	for i, r := range ranges {
		out[i] = [2]int{advance(r[0]), advance(r[1])}
	}
	return out
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// export writes every hit of a search as CSV that Excel opens correctly.
func (s *server) export(w http.ResponseWriter, r *http.Request) {
	req, q, ok := s.readSearch(w, r)
	if !ok {
		return
	}
	res, err := s.cache.run(s.store, req.Files, q)
	if err != nil {
		writeError(w, http.StatusBadRequest, "검색어 오류: "+err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="log-search.csv"`)
	w.Write([]byte("\uFEFF")) // BOM: Excel reads UTF-8 (Korean) only with it
	cw := csv.NewWriter(w)
	cw.Write([]string{"시각", "레벨", "파일", "줄", "메시지"})
	for _, h := range res.Hits {
		cw.Write([]string{s.formatTime(h.Entry.Time), levelName(h.Entry.Level), cell(h.SourceName), strconv.Itoa(h.Entry.Line), cell(h.Entry.Message)})
	}
	cw.Flush()
}

// cell keeps a spreadsheet from running a log line as a formula
// (CSV injection): a leading =, +, -, @, tab or CR gets a quote.
func cell(v string) string {
	if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
		return "'" + v
	}
	return v
}

const maxContext = 200

// context returns the entries around a line of one file, so the user can
// see what happened before and after a hit.
func (s *server) context(w http.ResponseWriter, r *http.Request) {
	sources, _ := s.store.Sources([]string{r.PathValue("id")})
	if len(sources) == 0 {
		writeError(w, http.StatusNotFound, "파일이 없습니다")
		return
	}
	line, err := strconv.Atoi(r.URL.Query().Get("line"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "line이 잘못되었습니다")
		return
	}
	n := 10
	if v := r.URL.Query().Get("n"); v != "" {
		if n, err = strconv.Atoi(v); err != nil || n < 0 || n > maxContext {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("n은 0~%d이어야 합니다", maxContext))
			return
		}
	}
	src := sources[0]
	entries := src.Entries
	// Entries are in file order, so Line grows; find the entry holding line.
	i := sort.Search(len(entries), func(i int) bool { return entries[i].Line > line }) - 1
	if i < 0 || entries[i].Line != line {
		writeError(w, http.StatusNotFound, "그 줄에서 시작하는 항목이 없습니다")
		return
	}
	out := make([]hitJSON, 0, 2*n+1)
	for _, e := range entries[max(i-n, 0):min(i+n+1, len(entries))] {
		out = append(out, hitJSON{FileID: src.ID, File: src.Name, Line: e.Line, Time: s.formatTime(e.Time), Level: levelName(e.Level), Message: e.Message, Highlights: [][2]int{}})
	}
	writeJSON(w, http.StatusOK, out)
}
