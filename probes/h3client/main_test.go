package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"flag"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/quic-go/quic-go/http3"
)

// captureStdout redirects os.Stdout for the duration of fn and returns what it
// printed. run() reports the negotiated facts through fmt.Printf, so the
// assertion is on the printed key=value line.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	saved := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = saved }()
	fn()
	if err := w.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}
	var sb strings.Builder
	buf := make([]byte, 4096)
	for {
		n, rerr := r.Read(buf)
		sb.Write(buf[:n])
		if rerr != nil {
			break
		}
	}
	if err := r.Close(); err != nil {
		t.Fatalf("close reader: %v", err)
	}
	return sb.String()
}

// TestHeaderListSet pins the repeatable -header flag: every value must be in
// 'Name: value' form, values accumulate, and String() joins them.
func TestHeaderListSet(t *testing.T) {
	t.Run("a value without a colon is refused", func(t *testing.T) {
		var h headerList
		if err := h.Set("Depth 1"); err == nil {
			t.Error("Set(\"Depth 1\") = nil error, want a 'Name: value' refusal")
		}
	})
	t.Run("valid values accumulate and join", func(t *testing.T) {
		var h headerList
		for _, v := range []string{"Depth: 1", "X-Probe: bfs"} {
			if err := h.Set(v); err != nil {
				t.Fatalf("Set(%q): %v", v, err)
			}
		}
		if got := h.String(); got != "Depth: 1, X-Probe: bfs" {
			t.Errorf("String() = %q, want the joined form", got)
		}
	})
}

// TestRunRefusals is the argument-validation table that must fail BEFORE any
// network I/O: a missing URL, a plain-http URL (QUIC always encrypts) and a
// URL that cannot parse at all each return a loud, named error.
func TestRunRefusals(t *testing.T) {
	cases := []struct {
		name    string
		url     string
		wantErr string
	}{
		{name: "no URL", url: "", wantErr: "-url is required"},
		{name: "a plain-http URL", url: "http://127.0.0.1:1/x", wantErr: "https://"},
		{name: "an unparseable URL", url: "https://%zz", wantErr: "build request"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := run(tc.url, http.MethodGet, "", "", "", time.Second, true, nil)
			if err == nil {
				t.Fatalf("run(%q) = nil error, want one naming %q", tc.url, tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

// selfSignedCert mints the one-shot self-signed certificate the local h3 test
// server serves; the client side runs with insecure verification, exactly as
// the probe does against a scratch daemon.
func selfSignedCert(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "h3client-test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("cert: %v", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
}

// h3Fixture is one local HTTP/3 server on loopback UDP (the same quic-go stack
// the client side uses), so run() is measured on the wire rather than mocked.
// The handler records the Basic-auth pair and the headers run() was asked to
// set, and serves a body with the X-Bunker-Proto fact the printed line reports.
type h3Fixture struct {
	url     string
	authOK  bool
	headers map[string]string
}

func startLocalH3Server(t *testing.T) *h3Fixture {
	t.Helper()
	fx := &h3Fixture{headers: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/dav/README.md", func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		fx.authOK = ok && user == "bunker" && pass == "probe-token"
		for _, name := range []string{"Depth", "X-Probe"} {
			fx.headers[name] = r.Header.Get(name)
		}
		w.Header().Set("X-Bunker-Proto", "HTTP/3.0")
		_, _ = w.Write([]byte("h3 probe body\n"))
	})
	ln, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := &http3.Server{TLSConfig: &tls.Config{Certificates: []tls.Certificate{selfSignedCert(t)}}, Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	fx.url = "https://127.0.0.1:" + strconv.Itoa(ln.LocalAddr().(*net.UDPAddr).Port) + "/dav/README.md"
	return fx
}

// TestRunOverLocalH3 drives run() against the local h3 server: the request
// must succeed, honour --out, and deliver the Basic-auth pair and the
// repeatable headers the caller asked for.
func TestRunOverLocalH3(t *testing.T) {
	fx := startLocalH3Server(t)
	out := filepath.Join(t.TempDir(), "body.bin")

	var err error
	printed := captureStdout(t, func() {
		err = run(fx.url, http.MethodGet, "bunker", "probe-token", out, 20*time.Second, true,
			[]string{"Depth: 1", "X-Probe: bfs"})
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(printed, "status=200") {
		t.Errorf("printed line missing status=200:\n%s", printed)
	}
	if !fx.authOK {
		t.Error("the h3 server did not receive the expected Basic-auth pair")
	}
	if fx.headers["Depth"] != "1" || fx.headers["X-Probe"] != "bfs" {
		t.Errorf("server saw headers %v, want Depth=1 X-Probe=bfs", fx.headers)
	}
	body, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read --out file: %v", err)
	}
	if string(body) != "h3 probe body\n" {
		t.Errorf("--out file = %q, want the served body", body)
	}
}

// TestRunPrintsNegotiatedFacts pins the printed key=value contract on the same
// wire: the protocol string, the ALPN the handshake settled on, the TLS
// version, the status, the server-proto header, the byte count and the body
// hash — the facts the transport probe asserts on. It also drives the
// no-out/no-auth default path.
func TestRunPrintsNegotiatedFacts(t *testing.T) {
	fx := startLocalH3Server(t)

	out := captureStdout(t, func() {
		if err := run(fx.url, http.MethodGet, "", "", "", 20*time.Second, true, nil); err != nil {
			t.Errorf("run: %v", err)
		}
	})
	for _, want := range []string{"proto=HTTP/3.0", "alpn=h3", "tls=TLS 1.3", "status=200",
		"server-proto=HTTP/3.0", `alt-svc=""`, "bytes=14", "out="} {
		if !strings.Contains(out, want) {
			t.Errorf("printed line missing %q:\n%s", want, out)
		}
	}
}

// helperEnv marks the child process the main() test spawns (the classic Go
// os/exec helper-process pattern): the child is the SAME coverage-instrumented
// test binary re-executed, so main()'s statements land in the package profile.
const helperEnv = "H3CLIENT_RUN_MAIN"

// TestHelperProcess is the child side: it rebuilds main's flag set from the
// process arguments carried in via the environment and then calls the REAL
// main, so the exit code, the printed err= line and the coverage all come from
// the genuine entry point.
func TestHelperProcess(t *testing.T) {
	if os.Getenv(helperEnv) == "" {
		t.Skip("helper process for TestMainRefusesWithoutURL only")
	}
	if args := os.Getenv("H3CLIENT_MAIN_ARGS"); args != "" {
		os.Args = strings.Split(args, "\x1f")
		flag.CommandLine = flag.NewFlagSet(os.Args[0], flag.ExitOnError)
	}
	main()
	os.Exit(0)
}

// TestMainRefusesWithoutURL drives the genuine main() with no --url: it must
// print `err="-url is required"` and exit 1, which is what makes the shell
// probe's negative arm evidence instead of a tautology. The success branch of
// main carries no statements of its own (run() does the work and returns), so
// this one child covers the entry point.
func TestMainRefusesWithoutURL(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$", "-test.count=1")
	cmd.Env = append(os.Environ(),
		helperEnv+"=1",
		"H3CLIENT_MAIN_ARGS="+os.Args[0],
	)
	out, err := cmd.CombinedOutput()
	ee, ok := err.(*exec.ExitError)
	if !ok || ee.ExitCode() != 1 {
		t.Fatalf("main() without --url = %v, want exit 1:\n%s", err, out)
	}
	if !strings.Contains(string(out), `err="-url is required"`) {
		t.Errorf("output missing the err= line:\n%s", out)
	}
}

// TestRunOnUnreachableTarget pins the negative arm: an h3 client against an
// address nothing listens on fails loudly with a named error (exit 1 in the
// shell), never a silent success.
func TestRunOnUnreachableTarget(t *testing.T) {
	err := run("https://127.0.0.1:1/dav/README.md", http.MethodGet, "", "", "", 3*time.Second, true, nil)
	if err == nil {
		t.Fatal("run against an unreachable target = nil error, want one")
	}
	if !strings.Contains(err.Error(), "GET over HTTP/3") {
		t.Errorf("error = %q, want it to name the failed request", err)
	}
}
