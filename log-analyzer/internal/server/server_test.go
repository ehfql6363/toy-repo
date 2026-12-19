package server

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/ehfql6363/toy-repo/log-analyzer/internal/ai"
	"github.com/ehfql6363/toy-repo/log-analyzer/internal/parser"
	"github.com/ehfql6363/toy-repo/log-analyzer/internal/search"
	"github.com/ehfql6363/toy-repo/log-analyzer/internal/store"
)

func newTestServer(maxUpload int64) (http.Handler, *store.Store) {
	return newLimitedServer(maxUpload, 0)
}

func newLimitedServer(maxUpload, maxData int64) (http.Handler, *store.Store) {
	st := store.New()
	static := fstest.MapFS{"index.html": {Data: []byte("<h1>ok</h1>")}}
	return New(Config{MaxUploadBytes: maxUpload, MaxDataBytes: maxData, Loc: time.UTC}, st, static), st
}

type upload struct {
	name string
	data []byte
}

func multipartBody(t *testing.T, files ...upload) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, f := range files {
		w, err := mw.CreateFormFile("files", f.name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write(f.data)
	}
	mw.Close()
	return &buf, mw.FormDataContentType()
}

func do(t *testing.T, h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	if req.Host == "example.com" { // httptest default
		req.Host = "localhost:8080"
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func uploadReq(t *testing.T, files ...upload) *http.Request {
	body, ct := multipartBody(t, files...)
	req := httptest.NewRequest("POST", "/api/files", body)
	req.Header.Set("Content-Type", ct)
	return req
}

func searchReq(body string) *http.Request {
	req := httptest.NewRequest("POST", "/api/search", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func gz(t *testing.T, s string) []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Write([]byte(s))
	zw.Close()
	return buf.Bytes()
}

func TestUploadAndSearch(t *testing.T) {
	h, _ := newTestServer(1 << 20)

	rec := do(t, h, uploadReq(t,
		upload{"C:\\logs\\app.log", []byte("2026-12-10 06:00:00 INFO 시작\n2026-12-10 06:00:02 ERROR 연결 실패 db\n")},
		upload{"../web.log.gz", gz(t, `1.2.3.4 - - [10/Dec/2026:06:00:01 +0000] "GET /db HTTP/1.1" 503 0`+"\n")},
	))
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload status = %d: %s", rec.Code, rec.Body)
	}
	var files []fileJSON
	json.Unmarshal(rec.Body.Bytes(), &files)
	if len(files) != 2 || files[0].Name != "app.log" || files[1].Name != "web.log.gz" {
		t.Fatalf("files = %+v", files)
	}
	if files[0].First != "2026-12-10 06:00:00.000" || files[0].LevelCounts["ERROR"] != 1 {
		t.Errorf("summary = %+v", files[0])
	}

	rec = do(t, h, searchReq(`{"text":"DB","levels":["ERROR"]}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("search status = %d: %s", rec.Code, rec.Body)
	}
	var res searchResponse
	json.Unmarshal(rec.Body.Bytes(), &res)
	if res.Total != 2 || len(res.Hits) != 2 {
		t.Fatalf("res = %+v", res)
	}
	// Merged in time order across files.
	if res.Hits[0].File != "web.log.gz" || res.Hits[1].File != "app.log" {
		t.Errorf("order = %s, %s", res.Hits[0].File, res.Hits[1].File)
	}
	// "ERROR 연결 실패 db": Korean is one UTF-16 unit per character.
	if got, want := res.Hits[1].Highlights, [][2]int{{12, 14}}; !reflect.DeepEqual(got, want) {
		t.Errorf("highlights = %v, want %v", got, want)
	}
	if res.LevelCounts["ERROR"] != 2 || res.LevelCounts["INFO"] != 0 {
		t.Errorf("level counts = %v", res.LevelCounts)
	}

	// Filter to one file.
	rec = do(t, h, searchReq(`{"files":["`+files[0].ID+`"]}`))
	json.Unmarshal(rec.Body.Bytes(), &res)
	if res.Total != 2 || res.Hits[0].File != "app.log" {
		t.Errorf("single-file res = %+v", res)
	}

	// Delete.
	rec = do(t, h, httptest.NewRequest("DELETE", "/api/files/"+files[0].ID, nil))
	if rec.Code != http.StatusNoContent {
		t.Errorf("delete status = %d", rec.Code)
	}
	rec = do(t, h, httptest.NewRequest("GET", "/api/files", nil))
	json.Unmarshal(rec.Body.Bytes(), &files)
	if len(files) != 1 {
		t.Errorf("files after delete = %+v", files)
	}
}

func TestSearchTimeRange(t *testing.T) {
	h, _ := newTestServer(1 << 20)
	do(t, h, uploadReq(t, upload{"a.log", []byte(
		"2026-12-10 06:09:59 INFO a\n2026-12-10 06:10:30 INFO b\n2026-12-10 06:11:00 INFO c\n")}))

	tests := []struct {
		body string
		want int
	}{
		{`{"from":"2026-12-10T06:10","to":"2026-12-10T06:10"}`, 1}, // end minute is inclusive
		{`{"from":"2026-12-10T06:10:00","to":"2026-12-10T06:10:59"}`, 1},
		{`{"to":"2026-12-10T06:10:29.5"}`, 1}, // fraction is exact
		{`{"from":"2026-12-10 06:10:30"}`, 2},
	}
	for _, tt := range tests {
		rec := do(t, h, searchReq(tt.body))
		var res searchResponse
		json.Unmarshal(rec.Body.Bytes(), &res)
		if rec.Code != http.StatusOK || res.Total != tt.want {
			t.Errorf("%s: status %d total %d, want %d (%s)", tt.body, rec.Code, res.Total, tt.want, rec.Body)
		}
	}
}

func TestUploadErrors(t *testing.T) {
	small, _ := newTestServer(1000)
	big := upload{"big.log", bytes.Repeat([]byte("x\n"), 1000)}
	if rec := do(t, small, uploadReq(t, big)); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("too big: status = %d", rec.Code)
	}

	h, st := newTestServer(1 << 20)
	if rec := do(t, h, uploadReq(t, upload{"bad.gz", []byte("not gzip")})); rec.Code != http.StatusBadRequest {
		t.Errorf("bad gzip: status = %d", rec.Code)
	}
	// A failing file aborts the whole upload: the good file is not kept.
	if rec := do(t, h, uploadReq(t, upload{"ok.log", []byte("a\n")}, upload{"bad.gz", []byte("x")})); rec.Code != http.StatusBadRequest {
		t.Errorf("mixed: status = %d", rec.Code)
	}
	if n := len(st.List()); n != 0 {
		t.Errorf("store has %d files after failed uploads", n)
	}
	req := httptest.NewRequest("POST", "/api/files", strings.NewReader("x"))
	req.Header.Set("Content-Type", "text/plain")
	if rec := do(t, h, req); rec.Code != http.StatusBadRequest {
		t.Errorf("not multipart: status = %d", rec.Code)
	}
}

func TestSearchErrors(t *testing.T) {
	h, _ := newTestServer(1 << 20)
	tests := []struct {
		name string
		req  *http.Request
		want int
	}{
		{"bad regex", searchReq(`{"text":"(","regex":true}`), http.StatusBadRequest},
		{"bad time", searchReq(`{"from":"yesterday"}`), http.StatusBadRequest},
		{"bad json", searchReq(`{`), http.StatusBadRequest},
		{"form content type", func() *http.Request {
			r := httptest.NewRequest("POST", "/api/search", strings.NewReader("text=x"))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			return r
		}(), http.StatusUnsupportedMediaType},
		{"unknown file delete", httptest.NewRequest("DELETE", "/api/files/999", nil), http.StatusNotFound},
	}
	for _, tt := range tests {
		if rec := do(t, h, tt.req); rec.Code != tt.want {
			t.Errorf("%s: status = %d, want %d", tt.name, rec.Code, tt.want)
		}
	}
}

func TestGuard(t *testing.T) {
	h, _ := newTestServer(1 << 20)
	tests := []struct {
		name   string
		host   string
		origin string
		method string
		want   int
	}{
		{"localhost", "localhost:8080", "", "GET", http.StatusOK},
		{"ipv4 loopback", "127.0.0.1:8080", "", "GET", http.StatusOK},
		{"ipv6 loopback", "[::1]:8080", "", "GET", http.StatusOK},
		{"rebinding host", "evil.example:8080", "", "GET", http.StatusForbidden},
		{"same-origin post", "localhost:8080", "http://localhost:8080", "POST", http.StatusOK},
		{"cross-origin post", "localhost:8080", "http://evil.example", "POST", http.StatusForbidden},
		{"other localhost port", "localhost:8080", "http://localhost:3000", "POST", http.StatusForbidden},
	}
	for _, tt := range tests {
		var req *http.Request
		if tt.method == "GET" {
			req = httptest.NewRequest("GET", "/", nil)
		} else {
			req = searchReq(`{}`)
		}
		req.Host = tt.host
		if tt.origin != "" {
			req.Header.Set("Origin", tt.origin)
		}
		rec := do(t, h, req)
		if rec.Code != tt.want {
			t.Errorf("%s: status = %d, want %d", tt.name, rec.Code, tt.want)
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: missing security headers", tt.name)
		}
	}
}

func TestUTF16Ranges(t *testing.T) {
	s := "a😀b한c"
	// byte offsets: a=0, 😀=1..5, b=5, 한=6..9, c=9
	got := utf16Ranges(s, [][2]int{{5, 6}, {6, 9}, {9, 10}})
	want := [][2]int{{3, 4}, {4, 5}, {5, 6}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestSearchCacheFollowsStore(t *testing.T) {
	h, _ := newTestServer(1 << 20)
	total := func() int {
		var res searchResponse
		json.Unmarshal(do(t, h, searchReq(`{"text":"x"}`)).Body.Bytes(), &res)
		return res.Total
	}
	do(t, h, uploadReq(t, upload{"a.log", []byte("x1\nx2\n")}))
	if got := total(); got != 2 {
		t.Fatalf("total = %d, want 2", got)
	}
	if got := total(); got != 2 { // served from the cache
		t.Fatalf("cached total = %d, want 2", got)
	}
	rec := do(t, h, uploadReq(t, upload{"b.log", []byte("x3\n")}))
	var files []fileJSON
	json.Unmarshal(rec.Body.Bytes(), &files)
	if got := total(); got != 3 {
		t.Fatalf("total after upload = %d, want 3", got)
	}
	do(t, h, httptest.NewRequest("DELETE", "/api/files/"+files[0].ID, nil))
	if got := total(); got != 2 {
		t.Fatalf("total after delete = %d, want 2", got)
	}
}

func TestSearchWholeWord(t *testing.T) {
	h, _ := newTestServer(1 << 20)
	do(t, h, uploadReq(t, upload{"a.log", []byte("DB down\nDB가 느림\ndb_pool full\n")}))
	var res searchResponse
	json.Unmarshal(do(t, h, searchReq(`{"text":"db","wholeWord":true}`)).Body.Bytes(), &res)
	if res.Total != 1 || res.Hits[0].Message != "DB down" {
		t.Errorf("whole word: %+v", res)
	}
	json.Unmarshal(do(t, h, searchReq(`{"text":"db"}`)).Body.Bytes(), &res)
	if res.Total != 3 {
		t.Errorf("substring total = %d, want 3", res.Total)
	}
}

func TestGuardSecFetchSite(t *testing.T) {
	h, _ := newTestServer(1 << 20)
	for site, want := range map[string]int{
		"same-origin": http.StatusOK, "none": http.StatusOK,
		"same-site": http.StatusForbidden, "cross-site": http.StatusForbidden,
	} {
		req := searchReq(`{}`)
		req.Header.Set("Sec-Fetch-Site", site) // no Origin header
		if rec := do(t, h, req); rec.Code != want {
			t.Errorf("Sec-Fetch-Site %s: status = %d, want %d", site, rec.Code, want)
		}
	}
}

func TestMemoryLimit(t *testing.T) {
	const limit = 100 * store.EntryOverhead
	h, st := newLimitedServer(1<<20, limit)

	// A small gzip that expands far past the limit is stopped while parsing.
	bomb := gz(t, strings.Repeat("a\n", 1_000_000))
	if len(bomb) > 10_000 {
		t.Fatalf("test gzip is %d bytes", len(bomb))
	}
	rec := do(t, h, uploadReq(t, upload{"bomb.log.gz", bomb}))
	if rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "메모리 한도") {
		t.Fatalf("bomb: status %d: %s", rec.Code, rec.Body)
	}
	// Long lines hit the byte cap rather than the entry cap.
	rec = do(t, h, uploadReq(t, upload{"wide.log", []byte(strings.Repeat("x", limit+1))}))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("wide: status %d: %s", rec.Code, rec.Body)
	}
	if st.Used() != 0 || len(st.List()) != 0 {
		t.Fatalf("rejected uploads were stored: used %d", st.Used())
	}

	// Files that fit one by one but not together: the second upload fails.
	sixty := upload{"a.log", []byte(strings.Repeat("a\n", 60))}
	if rec := do(t, h, uploadReq(t, sixty)); rec.Code != http.StatusCreated {
		t.Fatalf("first: status %d: %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, uploadReq(t, sixty)); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("second: status %d", rec.Code)
	}
	// Two such files in one request also fail, and store nothing.
	st2h, st2 := newLimitedServer(1<<20, limit)
	if rec := do(t, st2h, uploadReq(t, sixty, sixty)); rec.Code != http.StatusRequestEntityTooLarge || len(st2.List()) != 0 {
		t.Fatalf("pair: status %d, stored %d", rec.Code, len(st2.List()))
	}

	// Deleting frees the budget.
	files := st.List()
	do(t, h, httptest.NewRequest("DELETE", "/api/files/"+files[0].ID, nil))
	if st.Used() != 0 {
		t.Fatalf("used after delete = %d", st.Used())
	}
	if rec := do(t, h, uploadReq(t, sixty)); rec.Code != http.StatusCreated {
		t.Fatalf("after delete: status %d", rec.Code)
	}
}

func TestDeleteDropsCachedHits(t *testing.T) {
	st := store.New()
	s := &server{cfg: Config{Loc: time.UTC}, store: st}
	entries, lines, _ := parser.Parser{}.Parse(strings.NewReader("x\n"))
	f := store.NewFile("a.log", 2, lines, entries)
	st.Add(f)
	if res, _ := s.cache.run(st, nil, search.Query{}); len(res.Hits) != 1 {
		t.Fatalf("hits = %d", len(res.Hits))
	}

	req := httptest.NewRequest("DELETE", "/api/files/"+f.ID, nil)
	req.SetPathValue("id", f.ID)
	rec := httptest.NewRecorder()
	s.deleteFile(rec, req)
	if rec.Code != http.StatusNoContent || s.cache.res.Hits != nil || s.cache.key != "" {
		t.Fatalf("status %d, cached hits %d: cache still holds the deleted file", rec.Code, len(s.cache.res.Hits))
	}
}

func TestAsk(t *testing.T) {
	fakeAI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{
			"content": `{"from":"2026-12-13T22:50:00","to":"2026-12-13T23:10:00","levels":["ERROR"],"keywords":["결제","a.b"]}`}}}})
	}))
	defer fakeAI.Close()

	off, _ := newTestServer(1 << 20)
	if rec := do(t, off, httptest.NewRequest("GET", "/api/ai", nil)); !strings.Contains(rec.Body.String(), `"enabled":false`) {
		t.Errorf("status without AI: %s", rec.Body)
	}
	ask := func(h http.Handler, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/ask", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		return do(t, h, req)
	}
	if rec := ask(off, `{"question":"x"}`); rec.Code != http.StatusNotFound {
		t.Errorf("ask without AI: status %d", rec.Code)
	}

	h := New(Config{MaxUploadBytes: 1 << 20, Loc: time.UTC, AI: &ai.Client{BaseURL: fakeAI.URL, Model: "m"}}, store.New(), fstest.MapFS{})
	rec := ask(h, `{"question":"지난 주말 결제 실패"}`)
	var got askResponse
	json.Unmarshal(rec.Body.Bytes(), &got)
	if rec.Code != http.StatusOK || got.From != "2026-12-13T22:50:00" || got.Text != `결제|a\.b` || got.Levels[0] != "ERROR" {
		t.Errorf("ask: status %d, %+v", rec.Code, got)
	}

	// With logs loaded, keywords no log has are dropped.
	st := store.New()
	st.Add(store.NewFile("x.log", 1, 1, []parser.Entry{{Line: 1, Message: "open a.b failed"}}))
	h2 := New(Config{MaxUploadBytes: 1 << 20, Loc: time.UTC, AI: &ai.Client{BaseURL: fakeAI.URL, Model: "m"}}, st, fstest.MapFS{})
	got = askResponse{}
	json.Unmarshal(ask(h2, `{"question":"q"}`).Body.Bytes(), &got)
	if got.Text != `a\.b` || len(got.Dropped) != 1 || got.Dropped[0] != "결제" {
		t.Errorf("grounded ask: %+v", got)
	}
	// The question's own words are added when a log holds them.
	st.Add(store.NewFile("y.log", 1, 1, []parser.Entry{{Line: 1, Message: "메일 발송 실패 to 10.0.5.20"}}))
	got = askResponse{}
	json.Unmarshal(ask(h2, `{"question":"메일이 안 갔어요 10.0.5.20"}`).Body.Bytes(), &got)
	if got.Text != `a\.b|메일|10\.0\.5\.20` {
		t.Errorf("question words: %+v", got)
	}
	if rec := ask(h, `{"question":"  "}`); rec.Code != http.StatusBadRequest {
		t.Errorf("blank question: status %d", rec.Code)
	}
	if rec := ask(h, `{"question":"`+strings.Repeat("가", 1001)+`"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("long question: status %d", rec.Code)
	}
}

func TestAskErrorsAreKorean(t *testing.T) {
	missing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":"model not found"}`))
	}))
	defer missing.Close()
	gone := httptest.NewServer(nil)
	gone.Close()

	for _, c := range []struct{ url, want string }{
		{missing.URL, "ollama pull m"},
		{gone.URL, "연결할 수 없습니다"},
	} {
		h := New(Config{MaxUploadBytes: 1 << 20, Loc: time.UTC, AI: &ai.Client{BaseURL: c.url, Model: "m", APIKey: "secret-key"}}, store.New(), fstest.MapFS{})
		req := httptest.NewRequest("POST", "/api/ask", strings.NewReader(`{"question":"결제 실패"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := do(t, h, req)
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), c.want) || strings.Contains(rec.Body.String(), "secret-key") {
			t.Errorf("%s: %d %s", c.url, rec.Code, rec.Body)
		}
		st := do(t, h, httptest.NewRequest("GET", "/api/ai", nil)).Body.String()
		// A server without a model list (404 here) cannot be checked up front.
		if (c.url == gone.URL && !strings.Contains(st, c.want)) || strings.Contains(st, "secret-key") {
			t.Errorf("status %s: %s", c.url, st)
		}
	}
}

func TestExportCSV(t *testing.T) {
	h, _ := newTestServer(1 << 20)
	do(t, h, uploadReq(t, upload{"a.log", []byte("2026-12-10 06:00:00 INFO 시작\n2026-12-10 06:00:02 ERROR =HYPERLINK(\"x\") 실패\n")}))
	req := httptest.NewRequest("POST", "/api/export", strings.NewReader(`{"levels":["ERROR"]}`))
	req.Header.Set("Content-Type", "application/json")
	rec := do(t, h, req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.HasPrefix(body, "\uFEFF시각,레벨,파일,줄,메시지\n") || strings.Count(body, "\n") != 2 {
		t.Fatalf("export: %d %q", rec.Code, body)
	}
	if !strings.Contains(body, `2026-12-10 06:00:02.000,ERROR,a.log,2,"ERROR =HYPERLINK(""x"") 실패"`) {
		t.Errorf("row: %q", body)
	}
	if cell("=1+1") != "'=1+1" || cell("-x") != "'-x" || cell("ok") != "ok" {
		t.Error("cell does not neutralize formulas")
	}
}

func TestContext(t *testing.T) {
	h, _ := newTestServer(1 << 20)
	var lines strings.Builder
	for i := 1; i <= 30; i++ {
		fmt.Fprintf(&lines, "2026-12-10 06:00:%02d INFO line %d\n", i, i)
	}
	rec := do(t, h, uploadReq(t, upload{"a.log", []byte(lines.String())}))
	var files []fileJSON
	json.Unmarshal(rec.Body.Bytes(), &files)
	id := files[0].ID

	get := func(q string) *httptest.ResponseRecorder {
		return do(t, h, httptest.NewRequest("GET", "/api/files/"+id+"/context?"+q, nil))
	}
	var got []hitJSON
	json.Unmarshal(get("line=15&n=3").Body.Bytes(), &got)
	if len(got) != 7 || got[0].Line != 12 || got[6].Line != 18 {
		t.Errorf("middle: %+v", got)
	}
	json.Unmarshal(get("line=1").Body.Bytes(), &got)
	if len(got) != 11 || got[0].Line != 1 {
		t.Errorf("start: %d entries", len(got))
	}
	for q, want := range map[string]int{"line=99": 404, "line=x": 400, "line=1&n=999": 400} {
		if rec := get(q); rec.Code != want {
			t.Errorf("%s: %d", q, rec.Code)
		}
	}
	if rec := do(t, h, httptest.NewRequest("GET", "/api/files/nope/context?line=1", nil)); rec.Code != 404 {
		t.Errorf("missing file: %d", rec.Code)
	}
}

func TestCauses(t *testing.T) {
	h, _ := newTestServer(1 << 20)
	var lines strings.Builder
	for i := 0; i < 50; i++ {
		fmt.Fprintf(&lines, "2026-12-10 06:%02d:00 INFO 주문 처리 orderId=%d\n", i, i)
	}
	lines.WriteString("2026-12-10 06:40:00 INFO 설정 변경 timeout=3000 -> 300 by=admin\n")
	do(t, h, uploadReq(t, upload{"a.log", []byte(lines.String())}))

	post := func(body string) *httptest.ResponseRecorder {
		r := searchReq(body)
		r.URL.Path = "/api/causes"
		return do(t, h, r)
	}
	// Text and level filters are ignored: the INFO line must still come back.
	rec := post(`{"from":"2026-12-10T06:45","to":"2026-12-10T06:50","text":"zzz","levels":["ERROR"]}`)
	var got []causeJSON
	json.Unmarshal(rec.Body.Bytes(), &got)
	if rec.Code != 200 || len(got) != 1 || got[0].Line != 51 || !strings.Contains(got[0].Reason, "설정 변경") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for body, want := range map[string]int{
		`{}`: 400,
		`{"from":"2026-12-10T00:00","to":"2026-12-10T23:00"}`: 400,
		`{"to":"2026-12-10T06:50"}`:                           200,
	} {
		if rec := post(body); rec.Code != want {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
}
