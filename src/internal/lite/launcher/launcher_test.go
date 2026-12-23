package main

import (
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func noEnv(string) string { return "" }

func TestResolvePlanDoubleClickDefaults(t *testing.T) {
	p := resolvePlan(nil, noEnv)
	if !p.doubleClick {
		t.Fatal("no arguments must be double-click mode")
	}
	joined := strings.Join(p.args, " ")
	for _, want := range []string{"rest", "--host 127.0.0.1", "--port 3000", "--ui-auto-update=false"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("args %q missing %q", joined, want)
		}
	}
	if p.noBrowser {
		t.Fatal("browser should open by default")
	}
}

func TestResolvePlanExplicitSubcommandUntouched(t *testing.T) {
	for _, argv := range [][]string{
		{"rest", "--host", "0.0.0.0", "--port", "8080"},
		{"version"},
		{"--help"},
	} {
		p := resolvePlan(argv, noEnv)
		if p.doubleClick {
			t.Fatalf("%v must not be double-click mode", argv)
		}
		if strings.Join(p.args, " ") != strings.Join(argv, " ") {
			t.Fatalf("args changed: %v -> %v", argv, p.args)
		}
	}
}

func TestResolvePlanNoBrowserFlagAndEnv(t *testing.T) {
	p := resolvePlan([]string{"--no-browser"}, noEnv)
	if !p.doubleClick || !p.noBrowser {
		t.Fatalf("--no-browser alone stays double-click without browser: %+v", p)
	}
	p = resolvePlan(nil, func(k string) string {
		if k == "WASLA_NO_BROWSER" {
			return "1"
		}
		return ""
	})
	if !p.doubleClick || !p.noBrowser {
		t.Fatalf("WASLA_NO_BROWSER=1 must disable browser: %+v", p)
	}
}

func TestGeneratePasscodeShapeAndUniqueness(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		code, err := generatePasscode()
		if err != nil {
			t.Fatal(err)
		}
		if len(code) != 14 || strings.Count(code, "-") != 2 {
			t.Fatalf("unexpected passcode shape %q", code)
		}
		if seen[code] {
			t.Fatalf("duplicate passcode %q", code)
		}
		seen[code] = true
	}
}

func TestPortFree(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	if portFree("127.0.0.1", port) {
		t.Fatal("bound port reported free")
	}
	ln.Close()
	if !portFree("127.0.0.1", port) {
		t.Fatal("released port reported busy")
	}
}

func TestAlreadyRunningAndWaitOpensBrowser(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	if !alreadyRunning(srv.URL, srv.Client()) {
		t.Fatal("healthy server not detected")
	}
	opened := ""
	waitAndOpenBrowser(srv.URL, srv.Client(), func(url string) error {
		opened = url
		return nil
	}, 5*time.Second)
	if opened != srv.URL {
		t.Fatalf("browser opened %q, want %q", opened, srv.URL)
	}
}

func TestBrowserCommandPerOS(t *testing.T) {
	cases := map[string]string{"windows": "rundll32", "darwin": "open", "linux": "xdg-open"}
	for goos, want := range cases {
		name, args := browserCommand(goos, "http://127.0.0.1:3000")
		if name != want {
			t.Fatalf("%s: got %s want %s", goos, name, want)
		}
		if !strings.Contains(strings.Join(args, " "), "http://127.0.0.1:3000") {
			t.Fatalf("%s: url missing from args %v", goos, args)
		}
	}
}

func TestBannerShowsURLAndPasscode(t *testing.T) {
	var buf bytes.Buffer
	banner(&buf, "http://127.0.0.1:3000", "abcd-efgh-jkmn", true)
	out := buf.String()
	for _, want := range []string{"http://127.0.0.1:3000", "abcd-efgh-jkmn", "Ctrl+C"} {
		if !strings.Contains(out, want) {
			t.Fatalf("banner missing %q:\n%s", want, out)
		}
	}
}
