package search

import (
	"fmt"
	"strings"
	"testing"
)

func TestTemplate(t *testing.T) {
	same := [][2]string{
		{"INFO 결제 승인 txId=PAY123 amount=5000", "INFO 결제 승인 txId=PAY9 amount=100"},
		{`배송지 저장 {name=김민준, phone=010-1-2}`, `배송지 저장 {name=이서연, phone=010-9-8}`},
		{`query 12ms sql="SELECT 1"`, `query 3ms sql="SELECT * FROM x"`},
		{"DEBUG bind params=[박도윤, 010-4828-5259, park8102@example.com] ok", "DEBUG bind params=[이현우, 010-2800-8778, lee1608@example.net] ok"},
		{"ERROR x\n\tat a.b(C.java:1)", "ERROR x\n\tat d.e(F.java:2)"},
	}
	for _, p := range same {
		if a, b := template(p[0]), template(p[1]); a != b {
			t.Errorf("%q and %q differ: %q vs %q", p[0], p[1], a, b)
		}
	}
	if template("config reload") == template("login success") {
		t.Error("different messages share a template")
	}
}

func TestCauses(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 50; i++ {
		fmt.Fprintf(&b, "2026-12-10 06:%02d:00 INFO 결제 승인 성공 txId=PAY%d\n", i, i)
		fmt.Fprintf(&b, "2026-12-10 06:%02d:30 ERROR Failed to send metrics to statsd:8125: connection refused\n", i)
	}
	b.WriteString("2026-12-10 06:40:10 INFO 사용자 문의 접수 ticket=1\n")
	b.WriteString("2026-12-10 06:41:00 INFO 설정 리로드 완료 changed=[pg.url: a -> b]\n")
	b.WriteString("2026-12-10 07:30:00 INFO 설정 리로드 완료 changed=[x]\n") // outside the window
	src := []Source{parse(t, "a", b.String())}

	got := Causes(src, at(6, 45, 0), at(7, 0, 0), 10)
	if len(got) != 2 {
		t.Fatalf("got %d causes: %+v", len(got), got)
	}
	if got[0].Entry.Line != 102 || !strings.Contains(got[0].Reason, "설정 변경") {
		t.Errorf("first = line %d %q", got[0].Entry.Line, got[0].Reason)
	}
	if got[1].Entry.Line != 101 || got[1].Reason != "드문 메시지" {
		t.Errorf("second = line %d %q", got[1].Entry.Line, got[1].Reason)
	}
	if len(Causes(src, at(6, 45, 0), at(7, 0, 0), 1)) != 1 {
		t.Error("limit ignored")
	}
}
