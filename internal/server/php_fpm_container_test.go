package server

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/laikait/lotus/internal/config/model"
)

// TestPHPFPMContainer runs LOTUS against a real php-fpm in a container, so that each PHP version of the official
// images is exercised over real FastCGI:
//
//	LOTUS_FPM_IMAGE=php:8.3-fpm-alpine go test -run TestPHPFPMContainer ./internal/server
//
// Skipped without the variable or without docker. The site's folder is mounted at the same path in the container
// (SCRIPT_FILENAME must mean the same file to both), and php-fpm listens on a loopback port that docker publishes.
func TestPHPFPMContainer(t *testing.T) {
	image := os.Getenv("LOTUS_FPM_IMAGE")
	if image == "" {
		t.Skip("set LOTUS_FPM_IMAGE (for example php:8.3-fpm-alpine) to run this test")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Skip("docker not found")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()

	cfg := routedConfig(t, func(s *model.Site) {
		s.Index = []string{"index.php"}
		for name, body := range map[string]string{
			"index.php":  "<?php echo 'index ' . PHP_VERSION;",
			"query.php":  "<?php echo $_GET['a'] . '|' . $_SERVER['QUERY_STRING'] . '|' . $_SERVER['REQUEST_METHOD'];",
			"post.php":   "<?php echo strlen(file_get_contents('php://input')) . '|' . ($_POST['k'] ?? '') . '|' . $_SERVER['CONTENT_TYPE'];",
			"status.php": "<?php http_response_code(404); header('X-From: php'); echo 'gone';",
			"big.php":    "<?php echo str_repeat('0123456789', 200000);",
			"server.php": "<?php echo $_SERVER['SCRIPT_NAME'] . '|' . ($_SERVER['PATH_INFO'] ?? '-') . '|' . $_SERVER['HTTP_HOST'] . '|' . ($_SERVER['HTTPS'] ?? 'off');",
			"cookie.php": "<?php setcookie('s', 'v'); echo $_COOKIE['c'] ?? 'none';",
		} {
			must(t, os.WriteFile(filepath.Join(s.Root, name), []byte(body), 0o644))
		}
	}, phpRoutes())
	root := cfg.Sites[0].Root
	must(t, os.Chmod(root, 0o755))

	name := fmt.Sprintf("lotus-fpm-test-%d", os.Getpid())
	out, err := exec.Command(docker, "run", "-d", "--rm", "--name", name, "-v", root+":"+root+":ro",
		"-p", fmt.Sprintf("127.0.0.1:%d:9000", port), image).CombinedOutput()
	if err != nil {
		t.Skipf("docker could not start %s: %v\n%s", image, err, out)
	}
	t.Cleanup(func() { _ = exec.Command(docker, "rm", "-f", name).Run() })
	// docker's port proxy accepts connections before php-fpm runs, so a successful dial proves nothing: wait for
	// php-fpm's own "ready to handle connections" line.
	up := false
	for i := 0; i < 300 && !up; i++ {
		logs, _ := exec.Command(docker, "logs", name).CombinedOutput()
		if strings.Contains(string(logs), "ready to handle connections") {
			up = true
		} else {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if !up {
		logs, _ := exec.Command(docker, "logs", name).CombinedOutput()
		t.Fatalf("php-fpm did not become ready on port %d:\n%s", port, logs)
	}

	cfg.PHPBackends = []model.PHPBackend{{Name: "app", Network: "tcp", Address: fmt.Sprintf("127.0.0.1:%d", port), Timeout: model.Duration(10 * time.Second)}}
	h := start(t, cfg)
	base := "http://" + h.addr("http")

	if resp, body := do(t, "GET", base+"/", nil, ""); resp.StatusCode != 200 || !strings.HasPrefix(body, "index ") {
		t.Fatalf("index: %d %q", resp.StatusCode, body)
	} else {
		t.Logf("PHP %s", strings.TrimPrefix(body, "index "))
	}
	if _, body := do(t, "GET", base+"/query.php?a=x%20y&b=2", nil, ""); body != "x y|a=x%20y&b=2|GET" {
		t.Errorf("query: %q", body)
	}
	if _, body := do(t, "POST", base+"/post.php", map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, "k=v&z=1"); body != "7|v|application/x-www-form-urlencoded" {
		t.Errorf("post: %q", body)
	}
	if resp, body := do(t, "GET", base+"/status.php", nil, ""); resp.StatusCode != 404 || resp.Header.Get("X-From") != "php" || body != "gone" {
		t.Errorf("status: %d %q %q", resp.StatusCode, resp.Header.Get("X-From"), body)
	}
	if resp, body := do(t, "GET", base+"/big.php", nil, ""); resp.StatusCode != 200 || len(body) != 2000000 {
		t.Errorf("big: %d, %d bytes", resp.StatusCode, len(body))
	}
	if _, body := do(t, "GET", base+"/server.php/extra/path", nil, ""); !strings.HasPrefix(body, "/server.php|/extra/path|") {
		t.Errorf("server: %q", body)
	}
	if resp, body := do(t, "GET", base+"/nothing.php", nil, ""); resp.StatusCode != 404 {
		t.Errorf("a missing script: %d %q, want 404", resp.StatusCode, body)
	}
	if resp, _ := do(t, "GET", base+"/cookie.php", nil, ""); !strings.Contains(strings.Join(resp.Header.Values("Set-Cookie"), ";"), "s=v") {
		t.Errorf("cookie not passed on: %v", resp.Header)
	}
}
