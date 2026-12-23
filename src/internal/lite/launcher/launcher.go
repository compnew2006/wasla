// Package main is the Wasla double-click launcher shipped in release zips.
//
// The GOWA entry point (src/main.go -> cmd.Execute) shows help and exits
// when started with no arguments, so double-clicking the release binary
// did nothing. This launcher lives under internal/lite (D30: no GOWA file
// is touched) and only changes behaviour for the no-argument start:
//
//   - working directory becomes the executable's folder, so storages/ and
//     statics/ data always sit beside the executable, whatever the cwd was;
//   - the server starts as `rest --host 127.0.0.1 --port 3000` with the
//     gowa-ui auto-download off (the Lite UI is embedded);
//   - ADMIN_PASSCODE is generated and printed when unset, so first-run
//     setup is possible without a .env file;
//   - the default browser opens on http://127.0.0.1:3000 once /health
//     answers (disable with --no-browser or WASLA_NO_BROWSER=1);
//   - a busy port prints a clear message and waits for Enter instead of
//     flashing a console that closes before it can be read.
//
// Any explicit subcommand (rest, version, help, ...) is passed through
// untouched, so server/headless deployments keep the exact old behaviour.
package main

import (
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/cmd"
)

const (
	defaultHost = "127.0.0.1"
	defaultPort = "3000"
)

// plan is the resolved launch decision, separated from execution for tests.
type plan struct {
	doubleClick bool
	args        []string // arguments handed to cmd.Execute via os.Args[1:]
	noBrowser   bool
}

func resolvePlan(argv []string, env func(string) string) plan {
	args := make([]string, 0, len(argv))
	noBrowser := env("WASLA_NO_BROWSER") == "1"
	for _, a := range argv {
		if a == "--no-browser" {
			noBrowser = true
			continue
		}
		args = append(args, a)
	}
	// Explicit subcommand or flag: legacy behaviour, untouched.
	if len(args) > 0 {
		return plan{args: args, noBrowser: noBrowser}
	}
	return plan{
		doubleClick: true,
		noBrowser:   noBrowser,
		args: []string{
			"rest",
			"--host", defaultHost,
			"--port", defaultPort,
			"--ui-auto-update=false",
		},
	}
}

func serverURL() string { return "http://" + defaultHost + ":" + defaultPort }

// generatePasscode returns a short, easy-to-type setup passcode.
func generatePasscode() (string, error) {
	const alphabet = "abcdefghjkmnpqrstuvwxyz23456789" // no look-alike chars
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	var b strings.Builder
	for i, v := range buf {
		if i > 0 && i%4 == 0 {
			b.WriteByte('-')
		}
		b.WriteByte(alphabet[int(v)%len(alphabet)])
	}
	return b.String(), nil
}

// portFree reports whether host:port can be bound right now.
func portFree(host, port string) bool {
	ln, err := net.Listen("tcp", net.JoinHostPort(host, port))
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

// alreadyRunning reports whether something answering like Wasla is up.
func alreadyRunning(url string, client *http.Client) bool {
	resp, err := client.Get(url + "/health")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode == http.StatusOK
}

// browserCommand builds the OS command that opens url in the default browser.
func browserCommand(goos, url string) (string, []string) {
	switch goos {
	case "windows":
		return "rundll32", []string{"url.dll,FileProtocolHandler", url}
	case "darwin":
		return "open", []string{url}
	default:
		return "xdg-open", []string{url}
	}
}

func openBrowser(url string) error {
	name, args := browserCommand(runtime.GOOS, url)
	return exec.Command(name, args...).Start()
}

// waitAndOpenBrowser polls /health, then opens the browser once.
func waitAndOpenBrowser(url string, client *http.Client, open func(string) error, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if alreadyRunning(url, client) {
			_ = open(url)
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// exeDir returns the folder containing the running executable.
func exeDir() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return filepath.Dir(exe), nil
}

func banner(w io.Writer, url, passcode string, generated bool) {
	fmt.Fprintf(w, "\n============================================================\n")
	fmt.Fprintf(w, "  Wasla is starting…  /  وصلة بتشتغل دلوقتي…\n")
	fmt.Fprintf(w, "  Open in your browser:  %s\n", url)
	if generated {
		fmt.Fprintf(w, "  First-run setup passcode (Setup Passcode):  %s\n", passcode)
		fmt.Fprintf(w, "  رمز الإعداد لأول مرة: %s\n", passcode)
		fmt.Fprintf(w, "  (Ignore the passcode if setup is already done.)\n")
	}
	fmt.Fprintf(w, "  Keep this window open. Stop with Ctrl+C or close it.\n")
	fmt.Fprintf(w, "  سيب النافذة دي مفتوحة، وللإيقاف Ctrl+C أو اقفلها.\n")
	fmt.Fprintf(w, "============================================================\n\n")
}

func waitEnter(w io.Writer, r io.Reader) {
	fmt.Fprintf(w, "\nPress Enter to close… / اضغط Enter للإغلاق…\n")
	buf := make([]byte, 1)
	for {
		n, err := r.Read(buf)
		if err != nil || (n > 0 && buf[0] == '\n') {
			return
		}
	}
}

func run() int {
	p := resolvePlan(os.Args[1:], os.Getenv)
	if !p.doubleClick {
		os.Args = append([]string{os.Args[0]}, p.args...)
		cmd.Execute()
		return 0
	}

	url := serverURL()
	if !portFree(defaultHost, defaultPort) {
		client := &http.Client{Timeout: 2 * time.Second}
		if alreadyRunning(url, client) {
			fmt.Fprintf(os.Stdout, "\nWasla is already running at %s — opening it in your browser.\n", url)
			fmt.Fprintf(os.Stdout, "وصلة شغالة أصلًا على %s — بفتحها في المتصفح.\n", url)
			if !p.noBrowser {
				_ = openBrowser(url)
			}
		} else {
			fmt.Fprintf(os.Stdout, "\nPort %s is busy by another program, so Wasla cannot start.\n", defaultPort)
			fmt.Fprintf(os.Stdout, "Close that program, then double-click Wasla again.\n")
			fmt.Fprintf(os.Stdout, "المنفذ %s مشغول ببرنامج تاني، فوصلة مش هتقدر تشتغل. اقفل البرنامج ده وجرّب تاني.\n", defaultPort)
		}
		waitEnter(os.Stdout, os.Stdin)
		return 1
	}

	// Data beside the executable, whatever the starting cwd was.
	if dir, err := exeDir(); err == nil {
		_ = os.Chdir(dir)
	}

	passcode := os.Getenv("ADMIN_PASSCODE")
	generated := false
	if passcode == "" {
		if generatedPasscode, err := generatePasscode(); err == nil {
			passcode = generatedPasscode
			generated = true
			_ = os.Setenv("ADMIN_PASSCODE", passcode)
		}
	}

	banner(os.Stdout, url, passcode, generated)

	if !p.noBrowser {
		client := &http.Client{Timeout: 2 * time.Second}
		go waitAndOpenBrowser(url, client, openBrowser, 90*time.Second)
	}

	os.Args = append([]string{os.Args[0]}, p.args...)
	cmd.Execute()
	return 0
}

func main() {
	os.Exit(run())
}
