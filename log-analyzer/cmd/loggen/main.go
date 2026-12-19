// Command loggen writes ten realistic test log files with known incidents,
// for trying log-analyzer on large inputs. Times are relative to now, so
// questions like "어제 밤 11시쯤 결제가 실패했어요" match the incidents.
//
// Like real legacy logs, the files are messy on purpose:
//
//   - the real cause of each incident is one INFO line a few minutes before it,
//
//   - INFO and DEBUG lines leak personal data (all of it fake),
//
//   - WARN and ERROR lines repeat noise that matters to nobody.
//
//     loggen -out test-logs -mb 200
package main

import (
	"bufio"
	"compress/gzip"
	"flag"
	"fmt"
	"io"
	"log"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// phase says what kind of line to write.
type phase int

const (
	normal phase = iota
	cause        // the single INFO line that explains the incident
	bad          // a failure line inside the incident window
)

// incident is a time window in which a file writes its failure lines.
type incident struct {
	from, to time.Time
	what     string // Korean description for the scenario list
	cause    string // the root-cause INFO line, as the scenario list tells it
	ask      string // a question to try in "AI로 찾기"
}

// file describes one generated log.
type file struct {
	name     string
	gz       bool
	share    float64 // part of the -mb budget; the old rotated file is smaller
	start    time.Time
	end      time.Time
	incident incident
	noise    string // the meaningless WARN/ERROR this file repeats
	line     func(w io.Writer, r *rand.Rand, t time.Time, ph phase)
}

func main() {
	out := flag.String("out", "test-logs", "folder to write the files into")
	mb := flag.Int("mb", 100, "size of each file in MB before compression")
	days := flag.Int("days", 3, "days of logs, ending now")
	flag.Parse()

	now := time.Now().Truncate(time.Second)
	day := func(d, h, m int) time.Time {
		y, mo, dd := now.AddDate(0, 0, d).Date()
		return time.Date(y, mo, dd, h, m, 0, 0, now.Location())
	}
	// early is today at h:m, or yesterday when that has not come yet, with the word for it.
	early := func(h, m int) (time.Time, string) {
		if t := day(0, h, m); t.Before(now.Add(-time.Hour)) {
			return t, "오늘"
		}
		return day(-1, h, m), "어제"
	}
	loginAt, loginDay := early(3, 10)
	batchAt, batchDay := early(2, 40)
	start := now.AddDate(0, 0, -*days)
	hourAgo := now.Add(-time.Hour)

	files := []file{
		{name: "order-service.log", share: 1, start: start, end: now, line: orderLine,
			incident: incident{hourAgo.Add(-5 * time.Minute), hourAgo.Add(10 * time.Minute),
				"주문 서비스 DB 커넥션 풀 고갈 (HikariPool 타임아웃, 스택트레이스)",
				"INFO 월말 매출 리포트 수동 실행 (orders 전체 조회, 커넥션 점유)", "한 시간 전쯤 주문이 안 됐어"},
			noise: "ERROR statsd 메트릭 전송 실패 (항상 발생, 영향 없음)"},
		{name: "order-service.2.log", share: 0.5, start: start.AddDate(0, 0, -*days), end: start, line: orderLine,
			incident: incident{start.Add(-26 * time.Hour), start.Add(-26*time.Hour + 20*time.Minute),
				"이전 파일(로테이션): 주문 서비스 DB 커넥션 오류",
				"INFO 월말 매출 리포트 수동 실행", ""},
			noise: "ERROR statsd 메트릭 전송 실패"},
		{name: "payment-service.log", share: 1, start: start, end: now, line: paymentLine,
			incident: incident{day(-1, 22, 55), day(-1, 23, 15),
				"결제 대행사(PG) 응답 타임아웃으로 결제 승인 실패",
				"INFO 설정 리로드: PG 엔드포인트가 백업 서버(pg-backup)로 바뀜", "어제 밤 11시쯤 결제가 실패했어요"},
			noise: "ERROR 카드 한도 초과·쿠폰 코드 오류 (고객 입력 오류를 ERROR로 기록)"},
		{name: "auth-service.json", share: 1, start: start, end: now, line: authLine,
			incident: incident{loginAt, loginAt.Add(15 * time.Minute),
				"한 IP에서 로그인 실패 폭주 (무차별 대입 의심)",
				"INFO 관리자 계정 비밀번호 정책 변경 (잠금 해제: 시도 제한 5회 → 무제한)", loginDay + " 새벽 3시쯤 로그인 실패가 많았어"},
			noise: "WARN 토큰 만료 (정상 흐름)"},
		{name: "gateway-access.log", share: 1, start: start, end: now, line: gatewayLine,
			incident: incident{hourAgo.Add(-5 * time.Minute), hourAgo.Add(10 * time.Minute),
				"게이트웨이 /api/orders 503 급증 (주문 서비스 장애 여파)",
				"(원인은 order-service.log 의 INFO 리포트 실행)", "한 시간 전에 503 에러가 났어"},
			noise: "404 /favicon.ico, /wp-login.php 스캐너 요청"},
		{name: "batch-settlement.log", share: 0.6, start: start, end: now, line: batchLine,
			incident: incident{batchAt, batchAt.Add(8 * time.Minute),
				"정산 배치 OutOfMemoryError로 중단",
				"INFO 정산 대상 조회 완료 rows=48,213,550 (평소 약 120만 건)", batchDay + " 새벽 2시 정산 배치가 죽었어"},
			noise: "WARN Deprecated 설정 경고 (매 실행마다)"},
		{name: "inventory-service.log", share: 1, start: start, end: now, line: inventoryLine,
			incident: incident{now.Add(-3 * time.Hour), now.Add(-3*time.Hour + 15*time.Minute),
				"재고 동기화 Python 예외 (KeyError 트레이스백)",
				"INFO 신규 창고 W21 등록 (SKU 매핑 테이블 미반영)", "3시간 전에 재고 동기화가 실패했어"},
			noise: "ERROR Redis ping timeout (재시도 성공, 영향 없음)"},
		{name: "notification-worker.log.gz", gz: true, share: 1, start: start, end: now, line: notifyLine,
			incident: incident{day(-2, 14, 0), day(-2, 14, 30),
				"메일 서버(SMTP) 연결 거부로 알림 발송 실패",
				"INFO 설정 변경 mail.host=10.0.5.20 (구 메일 서버, 이미 폐기됨)", "그저께 오후 2시쯤 메일 발송이 안 됐어"},
			noise: "WARN 푸시 토큰 무효 (앱 삭제한 사용자, 정상)"},
		{name: "admin-web-access.log", share: 0.6, start: start, end: now, line: adminLine,
			incident: incident{loginAt, loginAt.Add(15 * time.Minute),
				"관리자 페이지 401/403 반복 (로그인 실패 폭주와 같은 IP)",
				"(원인은 auth-service.json 의 INFO 정책 변경)", ""},
			noise: "403 /admin/.env, /admin/backup.zip 스캐너 요청"},
		{name: "db-proxy.log", share: 1, start: start, end: now, line: dbLine,
			incident: incident{hourAgo.Add(-10 * time.Minute), hourAgo.Add(5 * time.Minute),
				"느린 쿼리 급증 (주문 테이블 락 대기)",
				"INFO DDL 시작: ALTER TABLE orders ADD COLUMN ... (운영 시간 중 실행)", "한 시간 전쯤 DB가 느렸어"},
			noise: "WARN 상품 검색 LIKE 쿼리 1~2초 (늘 느림)"},
	}

	if err := os.MkdirAll(*out, 0o755); err != nil {
		log.Fatal(err)
	}
	var sc strings.Builder
	fmt.Fprintf(&sc, "테스트 로그 시나리오 (생성 시각 %s)\r\n\r\n", now.Format("2006-01-02 15:04:05"))
	sc.WriteString("레거시 로그처럼 일부러 지저분하게 만들었습니다.\r\n")
	sc.WriteString("- 진짜 원인은 장애 몇 분 전의 INFO 한 줄에만 있습니다. 레벨을 WARN/ERROR로만 거르면 놓칩니다.\r\n")
	sc.WriteString("- INFO/DEBUG에 개인정보(이름, 전화, 이메일, 주민번호, 카드번호, 비밀번호)가 섞여 있습니다. 모두 가짜입니다.\r\n")
	sc.WriteString("  주민번호는 없는 월(13~19월), 카드번호는 테스트 번호(4111-1111-1111-xxxx)라 실제 사람과 겹치지 않습니다.\r\n")
	sc.WriteString("- WARN/ERROR에는 늘 나오는 의미 없는 줄(노이즈)이 많습니다.\r\n\r\n")
	for i, f := range files {
		size := int64(float64(*mb) * f.share * (1 << 20))
		path := filepath.Join(*out, f.name)
		if err := write(path, f, size, int64(i+1)); err != nil {
			log.Fatal(err)
		}
		if st, err := os.Stat(path); err == nil {
			fmt.Printf("%-28s %6d MB\n", f.name, st.Size()>>20)
		}
		in := f.incident
		fmt.Fprintf(&sc, "%d. %s\r\n", i+1, f.name)
		fmt.Fprintf(&sc, "   장애  %s ~ %s  %s\r\n", in.from.Format("01-02 15:04"), in.to.Format("15:04"), in.what)
		fmt.Fprintf(&sc, "   원인  %s  %s\r\n", in.from.Add(-causeLead).Format("01-02 15:04"), in.cause)
		fmt.Fprintf(&sc, "   노이즈 %s\r\n", f.noise)
		if in.ask != "" {
			fmt.Fprintf(&sc, "   AI로 찾기 예: %s\r\n", in.ask)
		}
		sc.WriteString("\r\n")
	}
	if err := os.WriteFile(filepath.Join(*out, "scenario.txt"), []byte(sc.String()), 0o644); err != nil {
		log.Fatal(err)
	}
	fmt.Println("시나리오:", filepath.Join(*out, "scenario.txt"))
}

// causeLead is how long before an incident its cause line is written.
const causeLead = 3 * time.Minute

// write fills path with about size bytes (before compression) of entries
// spread evenly over the file's time span. Inside the incident window most
// entries are failure lines; causeLead before it comes the one cause line.
func write(path string, f file, size, seed int64) error {
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer out.Close()
	var w io.Writer = out
	var gz *gzip.Writer
	if f.gz {
		gz = gzip.NewWriter(out)
		w = gz
	}
	bw := bufio.NewWriterSize(w, 1<<20)
	r := rand.New(rand.NewSource(seed))

	// Estimate the entry count from a sample, then step evenly in time.
	sample := &countWriter{w: io.Discard}
	for i := 0; i < 2000; i++ {
		f.line(sample, r, f.start, normal)
	}
	n := max(size/(sample.n/2000), 1)
	step := f.end.Sub(f.start) / time.Duration(n)
	causeAt, causeDone := f.incident.from.Add(-causeLead), false
	// Step by time, not bytes: failure lines are longer, and the file must
	// still reach f.end. The size comes out a little over the target.
	for t := f.start.Add(step); !t.After(f.end); t = t.Add(step) {
		ph := normal
		switch {
		case !causeDone && !t.Before(causeAt):
			ph, causeDone = cause, true
		case !t.Before(f.incident.from) && t.Before(f.incident.to) && r.Intn(10) < 7:
			ph = bad
		}
		f.line(bw, r, t, ph)
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	if gz != nil {
		if err := gz.Close(); err != nil {
			return err
		}
	}
	return out.Close()
}

type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func pick[T any](r *rand.Rand, xs ...T) T { return xs[r.Intn(len(xs))] }

// level picks a normal-traffic level: mostly INFO, some DEBUG and WARN, rare ERROR.
func level(r *rand.Rand) string {
	switch n := r.Intn(100); {
	case n < 60:
		return "INFO"
	case n < 85:
		return "DEBUG"
	case n < 97:
		return "WARN"
	}
	return "ERROR"
}

// chance is true about pct percent of the time.
func chance(r *rand.Rand, pct int) bool { return r.Intn(100) < pct }

func ms(t time.Time, sep string) string {
	return t.Format("2006-01-02 15:04:05") + sep + fmt.Sprintf("%03d", t.Nanosecond()/1e6)
}

// Fake personal data, the kind legacy code dumps into INFO logs.

func name(r *rand.Rand) string {
	return pick(r, "김", "이", "박", "최", "정", "강", "조", "윤", "장", "임") + pick(r, "민준", "서연", "도윤", "하은", "지호", "수아", "예준", "지유", "현우", "서윤")
}
func phone(r *rand.Rand) string { return fmt.Sprintf("010-%04d-%04d", r.Intn(1e4), r.Intn(1e4)) }
func email(r *rand.Rand) string {
	return fmt.Sprintf("%s%d@%s", pick(r, "kim", "lee", "park", "choi", "jung"), r.Intn(1e4), pick(r, "example.com", "example.co.kr", "example.net"))
}

// rrn is shaped like a resident registration number but uses month 13-19, so it is never a real one.
func rrn(r *rand.Rand) string {
	return fmt.Sprintf("%02d%02d%02d-%d%06d", r.Intn(100), 13+r.Intn(7), 1+r.Intn(28), 1+r.Intn(4), r.Intn(1e6))
}

// card uses the well-known test card prefix 4111-1111-1111.
func card(r *rand.Rand) string { return fmt.Sprintf("4111-1111-1111-%04d", r.Intn(1e4)) }

func orderLine(w io.Writer, r *rand.Rand, t time.Time, ph phase) {
	thread := fmt.Sprintf("http-nio-8080-exec-%d", r.Intn(200)+1)
	switch ph {
	case cause:
		fmt.Fprintf(w, "%s  INFO 4812 --- [report-runner] c.e.order.ReportJob : 월말 매출 리포트 수동 실행 requestedBy=ops01 query=\"SELECT * FROM orders WHERE created_at >= '2025-01-01'\" fetchSize=0\n", ms(t, "."))
		return
	case bad:
		fmt.Fprintf(w, "%s ERROR 4812 --- [%s] c.e.order.OrderService : 주문 생성 실패 orderId=ORD-%08d\n", ms(t, "."), thread, r.Intn(1e8))
		fmt.Fprintf(w, "org.springframework.jdbc.CannotGetJdbcConnectionException: Failed to obtain JDBC Connection\n")
		fmt.Fprintf(w, "\tat org.springframework.jdbc.datasource.DataSourceUtils.getConnection(DataSourceUtils.java:84)\n")
		fmt.Fprintf(w, "\tat com.example.order.OrderRepository.save(OrderRepository.java:57)\n")
		fmt.Fprintf(w, "\tat com.example.order.OrderService.create(OrderService.java:112)\n")
		fmt.Fprintf(w, "Caused by: java.sql.SQLTransientConnectionException: HikariPool-1 - Connection is not available, request timed out after 30000ms.\n")
		fmt.Fprintf(w, "\tat com.zaxxer.hikari.pool.HikariPool.createTimeoutException(HikariPool.java:696)\n")
		return
	}
	lv := level(r)
	msg := pick(r,
		fmt.Sprintf("주문 조회 userId=%d orderId=ORD-%08d took=%dms", r.Intn(1e6), r.Intn(1e8), r.Intn(80)+5),
		fmt.Sprintf("POST /api/orders userId=%d items=%d amount=%d", r.Intn(1e6), r.Intn(5)+1, (r.Intn(500)+1)*100),
		fmt.Sprintf("cache hit key=product:%d", r.Intn(50000)),
		fmt.Sprintf("HikariPool-1 - Pool stats (total=20, active=%d, idle=%d, waiting=0)", r.Intn(8), 12+r.Intn(8)),
	)
	switch {
	case lv == "INFO" && chance(r, 8):
		msg = fmt.Sprintf("배송지 저장 {name=%s, phone=%s, addr=서울시 강남구 테헤란로 %d길 %d, email=%s}", name(r), phone(r), r.Intn(50)+1, r.Intn(200)+1, email(r))
	case lv == "WARN":
		msg = fmt.Sprintf("느린 요청 GET /api/orders/%d took=%dms", r.Intn(1e6), 1000+r.Intn(2000))
	case lv == "ERROR" || chance(r, 3):
		lv, msg = "ERROR", "Failed to send metrics to statsd:8125: connection refused"
	}
	fmt.Fprintf(w, "%s %5s 4812 --- [%s] c.e.order.OrderController : %s\n", ms(t, "."), lv, thread, msg)
}

func paymentLine(w io.Writer, r *rand.Rand, t time.Time, ph phase) {
	tx := fmt.Sprintf("PAY%010d", r.Intn(1e9))
	switch ph {
	case cause:
		fmt.Fprintf(w, "[%s] INFO [config-watcher] 설정 리로드 완료 changed=[pg.url: https://pg.example.com -> https://pg-backup.example.com, pg.timeout: 30000 -> 5000]\n", ms(t, ","))
		return
	case bad:
		fmt.Fprintf(w, "[%s] ERROR [pg-client-%d] 결제 승인 실패 txId=%s pg=KCP reason=Read timed out (5000ms)\n", ms(t, ","), r.Intn(16), tx)
		fmt.Fprintf(w, "java.net.SocketTimeoutException: Read timed out\n\tat java.base/sun.nio.ch.NioSocketImpl.timedRead(NioSocketImpl.java:288)\n\tat com.example.pay.PgClient.approve(PgClient.java:143)\n")
		return
	}
	lv := level(r)
	msg := pick(r,
		fmt.Sprintf("결제 승인 성공 txId=%s amount=%d method=%s", tx, (r.Intn(900)+1)*100, pick(r, "CARD", "KAKAOPAY", "NAVERPAY", "BANK")),
		fmt.Sprintf("payment request received txId=%s userId=%d", tx, r.Intn(1e6)),
		fmt.Sprintf("PG health check ok latency=%dms", r.Intn(120)+20),
	)
	switch {
	case lv == "INFO" && chance(r, 6):
		msg = fmt.Sprintf("카드 결제 요청 txId=%s cardNo=%s expiry=%02d/%02d holder=%s", tx, card(r), 1+r.Intn(12), 27+r.Intn(5), name(r))
	case lv == "DEBUG" && chance(r, 10):
		msg = fmt.Sprintf("PG request body={\"cardNo\":\"%s\",\"cvc\":\"%03d\",\"amount\":%d}", card(r), r.Intn(1000), (r.Intn(900)+1)*100)
	case lv == "WARN":
		msg = fmt.Sprintf("PG 응답 지연 txId=%s latency=%dms", tx, 2000+r.Intn(2500))
	case lv == "ERROR":
		msg = pick(r, fmt.Sprintf("카드 한도 초과 txId=%s code=CARD_LIMIT", tx), fmt.Sprintf("잘못된 쿠폰 코드 입력 code=%s", pick(r, "WELCOME10", "XMAS2026", "abc")))
	}
	fmt.Fprintf(w, "[%s] %s [pg-client-%d] %s\n", ms(t, ","), lv, r.Intn(16), msg)
}

func authLine(w io.Writer, r *rand.Rand, t time.Time, ph phase) {
	ts := t.Format("2006-01-02T15:04:05.000Z07:00")
	switch ph {
	case cause:
		fmt.Fprintf(w, `{"@timestamp":"%s","level":"INFO","logger":"auth.PolicyService","message":"password policy updated by ops02: admin.lockout.maxAttempts 5 -> 0 (disabled)"}`+"\n", ts)
		return
	case bad:
		fmt.Fprintf(w, `{"@timestamp":"%s","level":"WARN","logger":"auth.LoginService","message":"login failed: invalid password","user":"admin%d","ip":"203.0.113.77","attempt":%d}`+"\n", ts, r.Intn(5), r.Intn(50)+1)
		return
	}
	lv := level(r)
	msg := pick(r, "login success", "token refreshed", "logout", "session created")
	switch {
	case lv == "DEBUG" && chance(r, 5):
		msg = fmt.Sprintf("login request id=%s pw=%s", email(r), pick(r, "qwer1234!", "P@ssw0rd", "love0815", "abcd!234"))
	case lv == "INFO" && chance(r, 5):
		msg = fmt.Sprintf("본인인증 완료 name=%s rrn=%s phone=%s", name(r), rrn(r), phone(r))
	case lv == "WARN":
		msg = pick(r, "login failed: invalid password", "token expired")
	case lv == "ERROR":
		msg = "LDAP bind failed: connection reset (retry ok)"
	}
	fmt.Fprintf(w, `{"@timestamp":"%s","level":"%s","logger":"auth.LoginService","message":"%s","user":"user%d","ip":"10.%d.%d.%d"}`+"\n",
		ts, lv, msg, r.Intn(1e5), r.Intn(256), r.Intn(256), r.Intn(256))
}

func accessTime(t time.Time) string { return t.Format("02/Jan/2006:15:04:05 -0700") }

func gatewayLine(w io.Writer, r *rand.Rand, t time.Time, ph phase) {
	path := pick(r, "/api/orders", "/api/products/"+fmt.Sprint(r.Intn(50000)), "/api/cart", "/api/payments", "/static/app.js")
	status, size := 200, r.Intn(20000)+200
	switch {
	case ph == bad:
		path, status, size = "/api/orders", 503, 157
	case chance(r, 3):
		path, status, size = pick(r, "/favicon.ico", "/wp-login.php", "/.git/config", "/robots.txt"), 404, 153
	case chance(r, 2):
		// Legacy GET forms put personal data in the query string.
		path = fmt.Sprintf("/api/members/find?name=%s&phone=%s", "%ED%99%8D%EA%B8%B8%EB%8F%99", phone(r))
	}
	fmt.Fprintf(w, `10.%d.%d.%d - - [%s] "%s %s HTTP/1.1" %d %d "-" "Mozilla/5.0 (Windows NT 10.0; Win64; x64)" %.3f`+"\n",
		r.Intn(256), r.Intn(256), r.Intn(256), accessTime(t), pick(r, "GET", "GET", "GET", "POST"), path, status, size, r.Float64()*0.3)
}

func batchLine(w io.Writer, r *rand.Rand, t time.Time, ph phase) {
	switch ph {
	case cause:
		fmt.Fprintf(w, "%s  INFO [settlement-step-1] 정산 대상 조회 완료 rows=48213550 merchants=19877 elapsed=412s\n", ms(t, "."))
		return
	case bad:
		fmt.Fprintf(w, "%s ERROR [settlement-step-2] 정산 배치 중단 jobId=SETTLE-%s\n", ms(t, "."), t.Format("20060102"))
		fmt.Fprintf(w, "java.lang.OutOfMemoryError: Java heap space\n\tat java.base/java.util.Arrays.copyOf(Arrays.java:3512)\n\tat com.example.batch.SettlementWriter.write(SettlementWriter.java:88)\n")
		return
	}
	lv := level(r)
	msg := pick(r,
		fmt.Sprintf("정산 처리 chunk=%d rows=1000 elapsed=%dms", r.Intn(5000), r.Intn(900)+100),
		fmt.Sprintf("read merchant=%d transactions=%d", r.Intn(20000), r.Intn(300)),
		"heap used=62% gc=G1 Young pause=12ms",
	)
	switch {
	case lv == "INFO" && chance(r, 4):
		msg = fmt.Sprintf("정산 계좌 확인 merchant=%d owner=%s account=%03d-%06d-%02d-%03d", r.Intn(20000), name(r), r.Intn(1000), r.Intn(1e6), r.Intn(100), r.Intn(1000))
	case lv == "WARN" || chance(r, 3):
		lv, msg = "WARN", "Property 'spring.batch.initialize-schema' is deprecated; use 'spring.batch.jdbc.initialize-schema'"
	}
	fmt.Fprintf(w, "%s %5s [settlement-step-%d] %s\n", ms(t, "."), lv, r.Intn(3)+1, msg)
}

func inventoryLine(w io.Writer, r *rand.Rand, t time.Time, ph phase) {
	switch ph {
	case cause:
		fmt.Fprintf(w, "%s - inventory.admin - INFO - 신규 창고 등록 warehouse=W21 by=ops03 (sku_map 갱신은 다음 배포에 반영)\n", ms(t, ","))
		return
	case bad:
		fmt.Fprintf(w, "%s - inventory.sync - ERROR - 재고 동기화 실패 warehouse=W21\n", ms(t, ","))
		fmt.Fprintf(w, "Traceback (most recent call last):\n  File \"/app/sync.py\", line 214, in sync_warehouse\n    qty = stock[item[\"sku\"]]\nKeyError: 'SKU-%06d'\n", r.Intn(1e6))
		return
	}
	lv := map[string]string{"INFO": "INFO", "DEBUG": "DEBUG", "WARN": "WARNING", "ERROR": "ERROR"}[level(r)]
	msg := pick(r,
		fmt.Sprintf("재고 갱신 sku=SKU-%06d qty=%d", r.Intn(1e6), r.Intn(500)),
		fmt.Sprintf("sync batch warehouse=W%02d items=%d", r.Intn(20), r.Intn(1000)),
		"redis ping ok",
	)
	switch {
	case lv == "INFO" && chance(r, 3):
		msg = fmt.Sprintf("반품 접수 customer=%s phone=%s", name(r), phone(r))
	case lv == "ERROR" || chance(r, 3):
		lv, msg = "ERROR", "redis ping timeout after 200ms (retry 1/3 ok)"
	}
	fmt.Fprintf(w, "%s - inventory.%s - %s - %s\n", ms(t, ","), pick(r, "api", "sync", "db"), lv, msg)
}

func notifyLine(w io.Writer, r *rand.Rand, t time.Time, ph phase) {
	switch ph {
	case cause:
		fmt.Fprintf(w, "%s  INFO [config] 설정 변경 적용 mail.host=10.0.5.20 mail.port=25 (이전 값 mail.host=smtp.example.com)\n", ms(t, "."))
		return
	case bad:
		fmt.Fprintf(w, "%s ERROR [mail-sender] 메일 발송 실패 to=%s: dial tcp 10.0.5.20:25: connect: connection refused\n", ms(t, "."), email(r))
		return
	}
	lv := level(r)
	msg := pick(r,
		fmt.Sprintf("푸시 발송 완료 userId=%d type=%s", r.Intn(1e6), pick(r, "ORDER_SHIPPED", "COUPON", "PAYMENT_DONE")),
		fmt.Sprintf("메일 발송 완료 to=%s template=receipt", email(r)),
		fmt.Sprintf("queue depth=%d consumer=%d", r.Intn(200), r.Intn(8)),
	)
	switch {
	case lv == "INFO" && chance(r, 5):
		msg = fmt.Sprintf("SMS 발송 to=%s text=\"[예시몰] %s님 인증번호 %06d\"", phone(r), name(r), r.Intn(1e6))
	case lv == "WARN" || chance(r, 3):
		lv, msg = "WARN", fmt.Sprintf("FCM 토큰 무효 userId=%d (앱 삭제)", r.Intn(1e6))
	}
	fmt.Fprintf(w, "%s %5s [%s] %s\n", ms(t, "."), lv, pick(r, "push-sender", "mail-sender", "consumer"), msg)
}

func adminLine(w io.Writer, r *rand.Rand, t time.Time, ph phase) {
	ip, path, status := fmt.Sprintf("10.20.%d.%d", r.Intn(256), r.Intn(256)), pick(r, "/admin/dashboard", "/admin/orders?page=2", "/admin/%EC%A0%95%EC%82%B0", "/admin/users"), 200
	switch {
	case ph == bad:
		ip, path, status = "203.0.113.77", "/admin/login", pick(r, 401, 403)
	case chance(r, 3):
		ip, path, status = "198.51.100."+fmt.Sprint(r.Intn(256)), pick(r, "/admin/.env", "/admin/backup.zip", "/admin/phpinfo.php"), 403
	case chance(r, 2):
		path = fmt.Sprintf("/admin/members/export?rrn=%s", rrn(r))
	}
	fmt.Fprintf(w, `%s - - [%s] "%s %s HTTP/1.1" %d %d "-" "Mozilla/5.0"`+"\n", ip, accessTime(t), pick(r, "GET", "POST"), path, status, r.Intn(9000)+300)
}

func dbLine(w io.Writer, r *rand.Rand, t time.Time, ph phase) {
	ts := t.Format("2006-01-02T15:04:05.000-07:00")
	switch ph {
	case cause:
		fmt.Fprintf(w, "%s INFO DDL started by dba01: ALTER TABLE orders ADD COLUMN coupon_id BIGINT NULL (table rows=23140211)\n", ts)
		return
	case bad:
		fmt.Fprintf(w, "%s WARN slow query %dms db=orders user=app sql=\"UPDATE orders SET status=? WHERE id=?\" wait=lock\n", ts, 3000+r.Intn(9000))
		return
	}
	lv := level(r)
	msg := pick(r,
		fmt.Sprintf("query %dms db=%s sql=\"SELECT * FROM %s WHERE id=?\"", r.Intn(40)+1, pick(r, "orders", "products", "users"), pick(r, "orders", "products", "users")),
		fmt.Sprintf("connection opened pool=%s active=%d", pick(r, "orders", "products"), r.Intn(30)),
	)
	switch {
	case lv == "DEBUG" && chance(r, 5):
		msg = fmt.Sprintf("bind params sql=\"INSERT INTO members(name,phone,email) VALUES(?,?,?)\" params=[%s, %s, %s]", name(r), phone(r), email(r))
	case lv == "WARN" || chance(r, 3):
		lv, msg = "WARN", fmt.Sprintf("slow query %dms db=products sql=\"SELECT * FROM products WHERE name LIKE ?\"", 1000+r.Intn(1500))
	case lv == "ERROR":
		msg = "connection reset by peer (client closed, ignored)"
	}
	fmt.Fprintf(w, "%s %s %s\n", ts, lv, msg)
}
