// Command loggen writes ten realistic test log files with known incidents,
// for trying log-analyzer on large inputs. Times are relative to now, so
// questions like "어제 밤 11시쯤 결제가 실패했어요" match the incidents.
//
//	loggen -out test-logs -mb 200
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

// incident is a time window in which a file writes its failure lines.
type incident struct {
	from, to time.Time
	what     string // Korean description for the scenario list
	ask      string // a question to try in "AI로 찾기"
}

func (in incident) has(t time.Time) bool { return !t.Before(in.from) && t.Before(in.to) }

// file describes one generated log.
type file struct {
	name     string
	gz       bool
	share    float64 // part of the -mb budget; the old rotated file is smaller
	start    time.Time
	end      time.Time
	incident incident
	// line writes one entry at t; bad is true inside the incident window.
	line func(w io.Writer, r *rand.Rand, t time.Time, bad bool)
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
		{name: "order-service.log", share: 1, start: start, end: now,
			incident: incident{hourAgo.Add(-5 * time.Minute), hourAgo.Add(10 * time.Minute), "주문 서비스 DB 커넥션 풀 고갈 (HikariPool 타임아웃, 스택트레이스)", "한 시간 전쯤 주문이 안 됐어"},
			line:     orderLine},
		{name: "order-service.2.log", share: 0.5, start: start.AddDate(0, 0, -*days), end: start,
			incident: incident{start.Add(-26 * time.Hour), start.Add(-26*time.Hour + 20*time.Minute), "이전 파일(로테이션): 주문 서비스 DB 커넥션 오류", ""},
			line:     orderLine},
		{name: "payment-service.log", share: 1, start: start, end: now,
			incident: incident{day(-1, 22, 55), day(-1, 23, 15), "결제 대행사(PG) 응답 타임아웃으로 결제 승인 실패", "어제 밤 11시쯤 결제가 실패했어요"},
			line:     paymentLine},
		{name: "auth-service.json", share: 1, start: start, end: now,
			incident: incident{loginAt, loginAt.Add(15 * time.Minute), "한 IP에서 로그인 실패 폭주 (무차별 대입 의심)", loginDay + " 새벽 3시쯤 로그인 실패가 많았어"},
			line:     authLine},
		{name: "gateway-access.log", share: 1, start: start, end: now,
			incident: incident{hourAgo.Add(-5 * time.Minute), hourAgo.Add(10 * time.Minute), "게이트웨이 /api/orders 503 급증 (주문 서비스 장애 여파)", "한 시간 전에 503 에러가 났어"},
			line:     gatewayLine},
		{name: "batch-settlement.log", share: 0.6, start: start, end: now,
			incident: incident{batchAt, batchAt.Add(8 * time.Minute), "정산 배치 OutOfMemoryError로 중단", batchDay + " 새벽 2시 정산 배치가 죽었어"},
			line:     batchLine},
		{name: "inventory-service.log", share: 1, start: start, end: now,
			incident: incident{now.Add(-3 * time.Hour), now.Add(-3*time.Hour + 15*time.Minute), "재고 동기화 Python 예외 (KeyError 트레이스백)", "3시간 전에 재고 동기화가 실패했어"},
			line:     inventoryLine},
		{name: "notification-worker.log.gz", gz: true, share: 1, start: start, end: now,
			incident: incident{day(-2, 14, 0), day(-2, 14, 30), "메일 서버(SMTP) 연결 거부로 알림 발송 실패", "그저께 오후 2시쯤 메일 발송이 안 됐어"},
			line:     notifyLine},
		{name: "admin-web-access.log", share: 0.6, start: start, end: now,
			incident: incident{loginAt, loginAt.Add(15 * time.Minute), "관리자 페이지 401/403 반복 (로그인 실패 폭주와 같은 IP)", ""},
			line:     adminLine},
		{name: "db-proxy.log", share: 1, start: start, end: now,
			incident: incident{hourAgo.Add(-10 * time.Minute), hourAgo.Add(5 * time.Minute), "느린 쿼리 급증 (주문 테이블 락 대기)", "한 시간 전쯤 DB가 느렸어"},
			line:     dbLine},
	}

	if err := os.MkdirAll(*out, 0o755); err != nil {
		log.Fatal(err)
	}
	var scenario strings.Builder
	fmt.Fprintf(&scenario, "테스트 로그 시나리오 (생성 시각 %s)\r\n\r\n", now.Format("2006-01-02 15:04:05"))
	for i, f := range files {
		size := int64(float64(*mb) * f.share * (1 << 20))
		path := filepath.Join(*out, f.name)
		if err := write(path, f, size, int64(i+1)); err != nil {
			log.Fatal(err)
		}
		if st, err := os.Stat(path); err == nil {
			fmt.Printf("%-28s %6d MB\n", f.name, st.Size()>>20)
		}
		fmt.Fprintf(&scenario, "%d. %s\r\n   %s ~ %s  %s\r\n", i+1, f.name,
			f.incident.from.Format("01-02 15:04"), f.incident.to.Format("15:04"), f.incident.what)
		if f.incident.ask != "" {
			fmt.Fprintf(&scenario, "   AI로 찾기 예: %s\r\n", f.incident.ask)
		}
		scenario.WriteString("\r\n")
	}
	if err := os.WriteFile(filepath.Join(*out, "scenario.txt"), []byte(scenario.String()), 0o644); err != nil {
		log.Fatal(err)
	}
	fmt.Println("시나리오:", filepath.Join(*out, "scenario.txt"))
}

// write fills path with about size bytes (before compression) of entries
// spread evenly over the file's time span. Inside the incident
// window most entries are failure lines.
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
		f.line(sample, r, f.start, false)
	}
	n := max(size/(sample.n/2000), 1)
	step := f.end.Sub(f.start) / time.Duration(n)
	t := f.start
	// Step by time, not bytes: failure lines are longer, and the file must
	// still reach f.end. The size comes out a little over the target.
	for t = t.Add(step); !t.After(f.end); t = t.Add(step) {
		f.line(bw, r, t, f.incident.has(t) && r.Intn(10) < 7)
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

func ms(t time.Time, sep string) string {
	return t.Format("2006-01-02 15:04:05") + sep + fmt.Sprintf("%03d", t.Nanosecond()/1e6)
}

func orderLine(w io.Writer, r *rand.Rand, t time.Time, bad bool) {
	thread := fmt.Sprintf("http-nio-8080-exec-%d", r.Intn(200)+1)
	if bad {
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
	if lv == "WARN" {
		msg = fmt.Sprintf("느린 요청 GET /api/orders/%d took=%dms", r.Intn(1e6), 1000+r.Intn(2000))
	}
	if lv == "ERROR" {
		msg = fmt.Sprintf("재고 확인 실패 productId=%d: 404 Not Found", r.Intn(50000))
	}
	fmt.Fprintf(w, "%s %5s 4812 --- [%s] c.e.order.OrderController : %s\n", ms(t, "."), lv, thread, msg)
}

func paymentLine(w io.Writer, r *rand.Rand, t time.Time, bad bool) {
	tx := fmt.Sprintf("PAY%010d", r.Intn(1e9))
	if bad {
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
	if lv == "WARN" {
		msg = fmt.Sprintf("PG 응답 지연 txId=%s latency=%dms", tx, 2000+r.Intn(2500))
	}
	if lv == "ERROR" {
		msg = fmt.Sprintf("카드 한도 초과 txId=%s code=CARD_LIMIT", tx)
	}
	fmt.Fprintf(w, "[%s] %s [pg-client-%d] %s\n", ms(t, ","), lv, r.Intn(16), msg)
}

func authLine(w io.Writer, r *rand.Rand, t time.Time, bad bool) {
	ts := t.Format("2006-01-02T15:04:05.000Z07:00")
	if bad {
		fmt.Fprintf(w, `{"@timestamp":"%s","level":"WARN","logger":"auth.LoginService","message":"login failed: invalid password","user":"admin%d","ip":"203.0.113.77","attempt":%d}`+"\n", ts, r.Intn(5), r.Intn(50)+1)
		return
	}
	lv := level(r)
	msg := pick(r, "login success", "token refreshed", "logout", "session created")
	if lv == "WARN" {
		msg = "login failed: invalid password"
	}
	if lv == "ERROR" {
		msg = "LDAP bind failed: connection reset"
	}
	fmt.Fprintf(w, `{"@timestamp":"%s","level":"%s","logger":"auth.LoginService","message":"%s","user":"user%d","ip":"10.%d.%d.%d"}`+"\n",
		ts, lv, msg, r.Intn(1e5), r.Intn(256), r.Intn(256), r.Intn(256))
}

func accessTime(t time.Time) string { return t.Format("02/Jan/2006:15:04:05 -0700") }

func gatewayLine(w io.Writer, r *rand.Rand, t time.Time, bad bool) {
	path := pick(r, "/api/orders", "/api/products/"+fmt.Sprint(r.Intn(50000)), "/api/cart", "/api/payments", "/static/app.js")
	status, size := 200, r.Intn(20000)+200
	if r.Intn(50) == 0 {
		status = pick(r, 404, 400, 302)
	}
	if bad {
		path, status, size = "/api/orders", 503, 157
	}
	fmt.Fprintf(w, `10.%d.%d.%d - - [%s] "%s %s HTTP/1.1" %d %d "-" "Mozilla/5.0 (Windows NT 10.0; Win64; x64)" %.3f`+"\n",
		r.Intn(256), r.Intn(256), r.Intn(256), accessTime(t), pick(r, "GET", "GET", "GET", "POST"), path, status, size, r.Float64()*0.3)
}

func batchLine(w io.Writer, r *rand.Rand, t time.Time, bad bool) {
	if bad {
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
	fmt.Fprintf(w, "%s %5s [settlement-step-%d] %s\n", ms(t, "."), lv, r.Intn(3)+1, msg)
}

func inventoryLine(w io.Writer, r *rand.Rand, t time.Time, bad bool) {
	if bad {
		fmt.Fprintf(w, "%s - inventory.sync - ERROR - 재고 동기화 실패 warehouse=W%02d\n", ms(t, ","), r.Intn(20))
		fmt.Fprintf(w, "Traceback (most recent call last):\n  File \"/app/sync.py\", line 214, in sync_warehouse\n    qty = stock[item[\"sku\"]]\nKeyError: 'SKU-%06d'\n", r.Intn(1e6))
		return
	}
	lv := map[string]string{"INFO": "INFO", "DEBUG": "DEBUG", "WARN": "WARNING", "ERROR": "ERROR"}[level(r)]
	msg := pick(r,
		fmt.Sprintf("재고 갱신 sku=SKU-%06d qty=%d", r.Intn(1e6), r.Intn(500)),
		fmt.Sprintf("sync batch warehouse=W%02d items=%d", r.Intn(20), r.Intn(1000)),
		"redis ping ok",
	)
	fmt.Fprintf(w, "%s - inventory.%s - %s - %s\n", ms(t, ","), pick(r, "api", "sync", "db"), lv, msg)
}

func notifyLine(w io.Writer, r *rand.Rand, t time.Time, bad bool) {
	if bad {
		fmt.Fprintf(w, "%s ERROR [mail-sender] 메일 발송 실패 to=user%d@example.com: dial tcp 10.0.5.20:25: connect: connection refused\n", ms(t, "."), r.Intn(1e5))
		return
	}
	lv := level(r)
	msg := pick(r,
		fmt.Sprintf("푸시 발송 완료 userId=%d type=%s", r.Intn(1e6), pick(r, "ORDER_SHIPPED", "COUPON", "PAYMENT_DONE")),
		fmt.Sprintf("메일 발송 완료 to=user%d@example.com template=receipt", r.Intn(1e5)),
		fmt.Sprintf("queue depth=%d consumer=%d", r.Intn(200), r.Intn(8)),
	)
	fmt.Fprintf(w, "%s %5s [%s] %s\n", ms(t, "."), lv, pick(r, "push-sender", "mail-sender", "consumer"), msg)
}

func adminLine(w io.Writer, r *rand.Rand, t time.Time, bad bool) {
	ip, path, status := fmt.Sprintf("10.20.%d.%d", r.Intn(256), r.Intn(256)), pick(r, "/admin/dashboard", "/admin/orders?page=2", "/admin/%EC%A0%95%EC%82%B0", "/admin/users"), 200
	if bad {
		ip, path, status = "203.0.113.77", "/admin/login", pick(r, 401, 403)
	}
	fmt.Fprintf(w, `%s - - [%s] "%s %s HTTP/1.1" %d %d "-" "Mozilla/5.0"`+"\n", ip, accessTime(t), pick(r, "GET", "POST"), path, status, r.Intn(9000)+300)
}

func dbLine(w io.Writer, r *rand.Rand, t time.Time, bad bool) {
	ts := t.Format("2006-01-02T15:04:05.000-07:00")
	if bad {
		fmt.Fprintf(w, "%s WARN slow query %dms db=orders user=app sql=\"UPDATE orders SET status=? WHERE id=?\" wait=lock\n", ts, 3000+r.Intn(9000))
		return
	}
	lv := level(r)
	msg := pick(r,
		fmt.Sprintf("query %dms db=%s sql=\"SELECT * FROM %s WHERE id=?\"", r.Intn(40)+1, pick(r, "orders", "products", "users"), pick(r, "orders", "products", "users")),
		fmt.Sprintf("connection opened pool=%s active=%d", pick(r, "orders", "products"), r.Intn(30)),
	)
	if lv == "WARN" {
		msg = fmt.Sprintf("slow query %dms db=products sql=\"SELECT * FROM products WHERE name LIKE ?\"", 1000+r.Intn(1500))
	}
	fmt.Fprintf(w, "%s %s %s\n", ts, lv, msg)
}
