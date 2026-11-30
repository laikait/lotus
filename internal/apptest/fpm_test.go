package apptest

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// TestLaravelOverPHPFPM runs the Laravel checks with PHP-FPM on a Unix socket (fastcgi_pass "unix:...") instead of a
// php-cgi pool that LOTUS starts: the setup of a typical Linux host. PHP-FPM is started here, as the current user,
// with its own configuration and socket in a temporary folder.
//
//	LOTUS_PHP_FPM   the php-fpm program (default: php-fpm in PATH, or the newest /usr/sbin/php-fpm*)
func TestLaravelOverPHPFPM(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("PHP-FPM and Unix sockets are not used on Windows")
	}
	h := setup(t)
	fpm := os.Getenv("LOTUS_PHP_FPM")
	if fpm == "" {
		if p, err := exec.LookPath("php-fpm"); err == nil {
			fpm = p
		} else if m, _ := filepath.Glob("/usr/sbin/php-fpm*"); len(m) > 0 {
			fpm = m[len(m)-1]
		} else {
			t.Skip("php-fpm not found (set LOTUS_PHP_FPM)")
		}
	}

	dir := t.TempDir()
	sock := filepath.Join(dir, "fpm.sock")
	conf := filepath.Join(dir, "fpm.conf")
	text := fmt.Sprintf(`[global]
pid = %s
error_log = %s
daemonize = no

[www]
listen = %s
pm = static
pm.max_children = 4
catch_workers_output = yes
clear_env = no
`, filepath.Join(dir, "fpm.pid"), filepath.Join(dir, "fpm.log"), sock)
	if err := os.WriteFile(conf, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	// --allow-to-run-as-root lets the test work in a container where it runs as root.
	cmd := exec.Command(fpm, "--nodaemonize", "--allow-to-run-as-root", "--fpm-config", conf)
	out, err := os.Create(filepath.Join(dir, "fpm.out"))
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting php-fpm: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		out.Close()
		if t.Failed() {
			for _, f := range []string{"fpm.out", "fpm.log"} {
				if data, err := os.ReadFile(filepath.Join(dir, f)); err == nil && len(data) > 0 {
					if len(data) > 2000 {
						data = data[len(data)-2000:]
					}
					t.Logf("%s:\n%s", f, data)
				}
			}
		}
	})
	up := false
	for i := 0; i < 100 && !up; i++ {
		if c, err := net.DialTimeout("unix", sock, 200*time.Millisecond); err == nil {
			c.Close()
			up = true
		} else {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if !up {
		t.Fatalf("php-fpm did not open %s", sock)
	}

	h.fpmSocket = sock
	testLaravel(t, h)
}
