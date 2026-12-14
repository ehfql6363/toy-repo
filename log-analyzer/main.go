// Command log-analyzer serves a local web UI for searching log files.
package main

import (
	"context"
	"embed"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/ehfql6363/toy-repo/log-analyzer/internal/ai"
	"github.com/ehfql6363/toy-repo/log-analyzer/internal/server"
	"github.com/ehfql6363/toy-repo/log-analyzer/internal/store"
)

//go:embed web
var webFiles embed.FS

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "listen address; keep a loopback address unless others must reach it")
	maxUploadMB := flag.Int64("max-upload-mb", 1024, "largest upload request as sent (compressed), in MB")
	maxMemoryMB := flag.Int64("max-memory-mb", 2048, "estimated memory for all loaded logs, in MB; 0 means no limit")
	allowHosts := flag.String("allow-host", "", "extra comma-separated host names to accept in the Host header")
	aiURL := flag.String("ai-url", "http://127.0.0.1:11434/v1", "OpenAI-compatible API base URL: local Ollama or a company AI gateway")
	aiModel := flag.String("ai-model", "", "chat model for \"describe the situation\" search, e.g. qwen3:4b; empty turns it off. The API key, if any, is read from LOG_ANALYZER_AI_KEY")
	tz := flag.String("tz", "", "IANA time zone for timestamps without a zone, e.g. Asia/Seoul (default: system zone)")
	flag.Parse()

	loc := time.Local
	if *tz != "" {
		l, err := time.LoadLocation(*tz)
		if err != nil {
			log.Fatalf("-tz: %v", err)
		}
		loc = l
	}

	var hosts []string
	for _, h := range strings.Split(*allowHosts, ",") {
		if h = strings.TrimSpace(h); h != "" {
			hosts = append(hosts, h)
		}
	}
	host, port, err := net.SplitHostPort(*addr)
	if err != nil {
		log.Fatalf("-addr: %v", err)
	}
	hosts = append(hosts, exposedHosts(host)...)

	static, err := fs.Sub(webFiles, "web")
	if err != nil {
		log.Fatal(err)
	}
	var aiClient *ai.Client
	if *aiModel != "" {
		// The key comes from the environment so it does not show in the process list.
		aiClient = &ai.Client{BaseURL: *aiURL, Model: *aiModel, APIKey: os.Getenv("LOG_ANALYZER_AI_KEY"), HTTP: &http.Client{Timeout: 3 * time.Minute}}
		fmt.Printf("AI: %s (%s)\n", *aiModel, *aiURL)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := aiClient.Check(ctx); err != nil {
			// Not fatal: Ollama may start after us. The UI shows the same problem.
			fmt.Fprintf(os.Stderr, "경고: AI 확인 실패: %v\n", err)
		}
		cancel()
	}
	handler := server.New(server.Config{
		MaxUploadBytes: *maxUploadMB << 20,
		MaxDataBytes:   *maxMemoryMB << 20,
		Loc:            loc,
		AllowedHosts:   hosts,
		AI:             aiClient,
	}, store.New(), static)

	srv := &http.Server{
		Addr:              *addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	shown := host
	if shown == "" || shown == "0.0.0.0" || shown == "::" {
		shown = "localhost"
	}
	fmt.Printf("로그 분석기: http://%s/ (중지: Ctrl+C)\n", net.JoinHostPort(shown, port))
	log.Fatal(srv.ListenAndServe())
}

// exposedHosts returns the host names to accept besides localhost when the
// server listens on host, and warns when other PCs can reach it.
//   - loopback: nothing extra.
//   - a specific address or name: that address or name.
//   - all interfaces (empty, 0.0.0.0 or ::): every address of this PC.
//     Other PCs that use a host name instead need -allow-host.
func exposedHosts(host string) []string {
	ip := net.ParseIP(host)
	if host == "localhost" || (ip != nil && ip.IsLoopback()) {
		return nil
	}
	if host != "" && (ip == nil || !ip.IsUnspecified()) {
		fmt.Fprintf(os.Stderr, "경고: %s 에서 수신합니다. 같은 네트워크의 다른 PC에서도 접속할 수 있습니다.\n", host)
		return []string{host}
	}

	var out []string
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		fmt.Fprintf(os.Stderr, "경고: 이 PC의 IP 주소를 읽지 못했습니다 (%v). 다른 PC에서 접속하려면 -allow-host 로 주소를 지정하세요.\n", err)
		return nil
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() {
			out = append(out, n.IP.String())
		}
	}
	fmt.Fprintf(os.Stderr, "경고: 모든 네트워크에서 수신합니다. 다른 PC에서 이 주소로 접속할 수 있습니다: %s\n", strings.Join(out, ", "))
	fmt.Fprintln(os.Stderr, "      PC 이름으로 접속하려면 -allow-host 로 그 이름을 추가하세요.")
	return out
}
