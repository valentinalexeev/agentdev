package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

type brokerFixture struct {
	srv  *httptest.Server
	up   *httptest.Server
	got  *http.Request
	logs *bytes.Buffer
	dir  string
	resp func(w http.ResponseWriter, r *http.Request)
}

func newBrokerFixture(t *testing.T) *brokerFixture {
	t.Setenv("ALLOW_HTTP_UPSTREAM", "true")
	f := &brokerFixture{logs: &bytes.Buffer{}}
	out = f.logs
	t.Cleanup(func() { out = os.Stdout })
	f.up = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.got = r.Clone(r.Context())
		if f.resp != nil {
			f.resp(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"tarball":"`+f.up.URL+`/base/pkg/-/pkg-1.0.0.tgz","echo":"s3cr3t-npm-token"}`)
	}))
	t.Cleanup(f.up.Close)
	f.dir = t.TempDir()
	os.MkdirAll(filepath.Join(f.dir, "values"), 0o700)
	os.WriteFile(filepath.Join(f.dir, "values", "npm"), []byte("s3cr3t-npm-token\n"), 0o600)
	routes := `{"npm":{"upstream":"` + f.up.URL + `/base","header":"Authorization","scheme":"bearer","agents":["alice"]},
	            "raw":{"upstream":"` + f.up.URL + `","header":"X-Token","scheme":"raw","agents":["alice"]},
	            "empty":{"upstream":"` + f.up.URL + `","agents":["alice"]}}`
	os.WriteFile(filepath.Join(f.dir, "routes.json"), []byte(routes), 0o600)
	os.WriteFile(filepath.Join(f.dir, "values", "raw"), []byte("rawvalue-123"), 0o600)
	api := fakeAPIServer(t, brokerReviews, new(int32))
	rv := newTokenReviewer(api.URL, "coding-agents", api.Client(), func() (string, error) { return "proxy-sa", nil })
	rv.audience = brokerAudience
	f.srv = httptest.NewServer(newBroker(rv, filepath.Join(f.dir, "routes.json"), filepath.Join(f.dir, "values"), "http://credential-broker.test:8080", f.up.Client().Transport))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *brokerFixture) get(t *testing.T, path, auth string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, f.srv.URL+path, nil)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

func TestBrokerAddsCredentialAndRewrites(t *testing.T) {
	f := newBrokerFixture(t)
	key := brokerTok("alice")
	resp, body := f.get(t, "/s/npm/pkg?x=1", "Bearer "+key, map[string]string{"Cookie": "c=1", "X-Api-Key": "smuggled"})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if f.got.URL.Path != "/base/pkg" || f.got.URL.RawQuery != "x=1" {
		t.Errorf("upstream path %s?%s", f.got.URL.Path, f.got.URL.RawQuery)
	}
	if f.got.Header.Get("Authorization") != "Bearer s3cr3t-npm-token" || f.got.Header.Get("Cookie") != "" || f.got.Header.Get("X-Api-Key") != "" {
		t.Errorf("headers %v", f.got.Header)
	}
	if !strings.Contains(body, "http://credential-broker.test:8080/s/npm/pkg/-/pkg-1.0.0.tgz") {
		t.Errorf("tarball link not rewritten: %s", body)
	}
	if strings.Contains(body, "s3cr3t") || strings.Contains(f.logs.String(), "s3cr3t") {
		t.Errorf("value leaked: body %s logs %s", body, f.logs)
	}
	ev := lines(f.logs, eventPrefix)
	if len(ev) != 1 || !strings.Contains(ev[0], `"rule":"broker-use"`) {
		t.Errorf("events %v", ev)
	}
	f.get(t, "/s/npm/pkg", "Bearer "+key, nil) // second use in the hour: no new event
	if len(lines(f.logs, eventPrefix)) != 1 {
		t.Error("one broker-use event per hour expected")
	}
}

func TestBrokerBasicAuthAndRawHeader(t *testing.T) {
	f := newBrokerFixture(t)
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("any:"+brokerTok("alice")))
	resp, body := f.get(t, "/s/raw/v2/", basic, map[string]string{"X-Token": "agent-chosen"})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if f.got.Header.Get("X-Token") != "rawvalue-123" || f.got.Header.Get("Authorization") != "" {
		t.Errorf("headers %v", f.got.Header)
	}
}

func TestBrokerRefusals(t *testing.T) {
	f := newBrokerFixture(t)
	alice := "Bearer " + brokerTok("alice")
	bob := "Bearer " + brokerTok("bob")
	cases := []struct {
		path, auth, rule string
		status           int
	}{
		{"/s/npm/x", "", "broker-token-invalid", 401},
		{"/s/npm/x", "Bearer alice.00", "broker-token-invalid", 401},
		{"/s/npm/x", "Bearer " + agentKey(testSigning, "alice"), "broker-token-invalid", 401}, // the old HMAC key: refused
		{"/s/npm/x", "Bearer " + brokerTok("proxyaud"), "broker-token-invalid", 401},          // a claude-proxy token
		{"/s/npm/x", "Bearer " + brokerTok("otherns"), "broker-token-invalid", 401},
		{"/s/npm/x", "Bearer " + brokerTok("unauth"), "broker-token-invalid", 401},
		{"/s/npm/x", bob, "broker-secret-denied", 403},
		{"/s/nope/x", alice, "broker-unknown-secret", 404},
		{"/s/npm/../x", alice, "", 0}, // the client cleans it; checked below with a raw path
		{"/s/npm/a%2F..%2Fx", alice, "broker-path", 400},
		{"/s/npm/%2e%2e/x", alice, "broker-path", 400},
		{"/s/empty/x", alice, "", 503},
		{"/other", alice, "", 404},
	}
	for _, c := range cases {
		if c.status == 0 {
			continue
		}
		f.got = nil
		f.logs.Reset()
		resp, body := f.get(t, c.path, c.auth, nil)
		if resp.StatusCode != c.status {
			t.Errorf("%s: status %d %s", c.path, resp.StatusCode, body)
		}
		if f.got != nil {
			t.Errorf("%s: forwarded", c.path)
		}
		if c.rule != "" && !strings.Contains(f.logs.String(), `"rule":"`+c.rule+`"`) {
			t.Errorf("%s: no %s event: %s", c.path, c.rule, f.logs)
		}
	}
	// a raw dot-dot segment, sent as written
	req, _ := http.NewRequest(http.MethodGet, f.srv.URL+"/s/npm/x", nil)
	req.URL.Opaque = "/s/npm/../../etc"
	req.Header.Set("Authorization", alice)
	f.got = nil
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 || f.got != nil {
		t.Errorf("dot-dot: status %d forwarded %v", resp.StatusCode, f.got != nil)
	}
}

func TestBrokerRotation(t *testing.T) {
	f := newBrokerFixture(t)
	os.WriteFile(filepath.Join(f.dir, "values", "npm"), []byte("rotated-token-2"), 0o600)
	f.get(t, "/s/npm/pkg", "Bearer "+brokerTok("alice"), nil)
	if f.got.Header.Get("Authorization") != "Bearer rotated-token-2" {
		t.Errorf("rotated value not used: %v", f.got.Header)
	}
}

func TestTarget(t *testing.T) {
	up := mustURL("https://h.example/base/")
	if u, ok := target(up, "a/b", "q=1"); !ok || u.String() != "https://h.example/base/a/b?q=1" {
		t.Errorf("target %v %v", u, ok)
	}
	for _, bad := range []string{"..", "a/../..", "a/%2e%2e", "a%2fb", `a\b`, "./a"} {
		if _, ok := target(up, bad, ""); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func mustURL(s string) *url.URL { u, _ := url.Parse(s); return u }

// Review of #272: an upstream that echoes the credential in a binary body, or in an encoded body the broker did not
// ask for, never returns the value to the agent.
func TestBrokerRedactsBinaryAndRefusesEncoded(t *testing.T) {
	f := newBrokerFixture(t)
	alice := "Bearer " + brokerTok("alice")
	f.resp = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write(bytes.Repeat([]byte("x"), 40000)) // the value straddles the redactor's read boundary
		io.WriteString(w, "echo:"+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")+":end")
	}
	resp, body := f.get(t, "/s/npm/bin", alice, nil)
	if resp.StatusCode != 200 || strings.Contains(body, "s3cr3t") || !strings.Contains(body, "echo:[redacted]:end") {
		t.Errorf("binary echo: status %d, leaked %v", resp.StatusCode, strings.Contains(body, "s3cr3t"))
	}
	f.resp = func(w http.ResponseWriter, r *http.Request) {
		var gz bytes.Buffer
		zw := gzip.NewWriter(&gz)
		io.WriteString(zw, "token="+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		zw.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Encoding", "br") // not decoded by the client: must not pass
		w.Write(gz.Bytes())
	}
	f.logs.Reset()
	resp, body = f.get(t, "/s/npm/gz", alice, nil)
	if resp.StatusCode != http.StatusBadGateway || strings.Contains(body, "token=") {
		t.Errorf("encoded echo: status %d body %q", resp.StatusCode, body)
	}
	if !strings.Contains(f.logs.String(), `"rule":"broker-encoded-response"`) {
		t.Errorf("no event: %s", f.logs)
	}
}

// Code scanning on #635: a value shorter than 8 bytes (the API sets no minimum for mode broker) is redacted too, in
// headers, trailers, text bodies and streamed bodies.
func TestBrokerRedactsShortValue(t *testing.T) {
	f := newBrokerFixture(t)
	os.WriteFile(filepath.Join(f.dir, "values", "npm"), []byte("Zq7\n"), 0o600)
	alice := "Bearer " + brokerTok("alice")
	for _, ct := range []string{"application/json", "application/octet-stream"} {
		f.resp = func(w http.ResponseWriter, r *http.Request) {
			v := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			w.Header().Set("Trailer", "X-Echo-Trailer")
			w.Header().Set("Location", "https://elsewhere.example/?t="+v)
			w.Header().Set("X-"+v, "name")
			w.Header().Set("Content-Type", ct)
			io.WriteString(w, `{"echo":"`+v+`"}`)
			w.Header().Set("X-Echo-Trailer", v)
		}
		req, _ := http.NewRequest(http.MethodGet, f.srv.URL+"/s/npm/short", nil)
		req.Header.Set("Authorization", alice)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if f.got.Header.Get("Authorization") != "Bearer Zq7" {
			t.Fatalf("%s: upstream got %q", ct, f.got.Header.Get("Authorization"))
		}
		if string(b) != `{"echo":"[redacted]"}` {
			t.Errorf("%s: body %q", ct, b)
		}
		for what, h := range map[string]http.Header{"header": resp.Header, "trailer": resp.Trailer} {
			for k, vs := range h {
				if strings.Contains(strings.ToLower(k), "zq7") || strings.Contains(strings.Join(vs, " "), "Zq7") {
					t.Errorf("%s: %s leaks the value: %s: %v", ct, what, k, vs)
				}
			}
		}
		// a rewritten text body gets a Content-Length and no trailers; a streamed one keeps them
		streamed := ct == "application/octet-stream"
		if resp.Header.Get("Location") != "https://elsewhere.example/?t=[redacted]" || streamed && resp.Trailer.Get("X-Echo-Trailer") != "[redacted]" {
			t.Errorf("%s: not redacted: %v %v", ct, resp.Header, resp.Trailer)
		}
	}
}

// Review of #272 (code scanning): an upstream that echoes the credential in a response header or trailer never
// returns the value to the agent.
func TestBrokerRedactsHeaders(t *testing.T) {
	f := newBrokerFixture(t)
	f.resp = func(w http.ResponseWriter, r *http.Request) {
		v := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		w.Header().Set("Link", "</x?t="+v+">; rel=preload")
		w.Header().Set("X-Hint-"+v, "name")
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Del("Link")
		w.Header().Del("X-Hint-" + v)
		w.Header().Set("Trailer", "X-Echo-Trailer, X-"+v)
		w.Header().Set("Location", "https://elsewhere.example/?t="+v)
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token", token="`+v+`"`)
		w.Header().Set("X-"+v, "name")
		w.Header()["X-Multi"] = []string{"first", "a=" + v, "b=" + v}
		w.Header().Add("Set-Cookie", "t="+v)
		w.Header().Set("Content-Type", "application/octet-stream") // streamed: trailers can follow
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, "ok")
		w.Header().Set("X-Echo-Trailer", v)
		w.Header().Set("X-"+v, "trailer named with the value")
		w.Header().Set(http.TrailerPrefix+"X-Undeclared", "u="+v)
		w.Header().Set(http.TrailerPrefix+"X-Undeclared-"+v, "undeclared, named with the value")
	}
	var early []http.Header
	trace := &httptrace.ClientTrace{Got1xxResponse: func(code int, h textproto.MIMEHeader) error {
		early = append(early, http.Header(h).Clone())
		return nil
	}}
	req, _ := http.NewRequestWithContext(httptrace.WithClientTrace(context.Background(), trace), http.MethodGet, f.srv.URL+"/s/npm/hdr", nil)
	req.Header.Set("Authorization", "Bearer "+brokerTok("alice"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.ReadAll(resp.Body)
	resp.Body.Close()
	leaks := func(what string, h http.Header) {
		for k, vs := range h {
			if strings.Contains(strings.ToLower(k), "s3cr3t") || strings.Contains(strings.Join(vs, " "), "s3cr3t") {
				t.Errorf("%s leaks the value: %s: %v", what, k, vs)
			}
		}
	}
	leaks("header", resp.Header)
	leaks("trailer", resp.Trailer)
	if len(early) != 1 || early[0].Get("Link") != "</x?t=[redacted]>; rel=preload" {
		t.Errorf("103 Early Hints not forwarded redacted: %v", early)
	}
	for _, h := range early {
		leaks("1xx header", h)
	}
	if !strings.Contains(resp.Header.Get("Location"), "t=[redacted]") || !strings.Contains(resp.Header.Get("WWW-Authenticate"), `token="[redacted]"`) {
		t.Errorf("headers not redacted: %v", resp.Header)
	}
	if got := strings.Join(resp.Header["X-Multi"], ","); got != "first,a=[redacted],b=[redacted]" {
		t.Errorf("multi-value header: %q", got)
	}
	if resp.Header["Set-Cookie"] != nil {
		t.Errorf("Set-Cookie passed: %v", resp.Header["Set-Cookie"])
	}
	if resp.Trailer.Get("X-Echo-Trailer") != "[redacted]" || resp.Trailer.Get("X-Undeclared") != "u=[redacted]" {
		t.Errorf("trailers not redacted: %v", resp.Trailer)
	}
}

func TestRedactStreamSmallReads(t *testing.T) {
	src := strings.Repeat("ab", 10) + "s3cr3t-value" + "tail" + "s3cr3t-value"
	r := redactStream(io.NopCloser(iotest.OneByteReader(strings.NewReader(src))), "s3cr3t-value")
	got, err := io.ReadAll(r)
	if err != nil || string(got) != strings.Repeat("ab", 10)+"[redacted]tail[redacted]" {
		t.Errorf("%q %v", got, err)
	}
}

func TestPublicOnly(t *testing.T) {
	for _, a := range []string{"127.0.0.1:443", "10.1.2.3:443", "172.16.0.1:443", "192.168.1.1:443", "169.254.169.254:80",
		"100.64.0.1:443", "[::1]:443", "[fe80::1]:443", "[fd00::1]:443", "0.0.0.0:443"} {
		if publicOnly("tcp", a, nil) == nil {
			t.Errorf("%s allowed", a)
		}
	}
	for _, a := range []string{"93.184.216.34:443", "[2606:2800:220:1::1]:443"} {
		if err := publicOnly("tcp", a, nil); err != nil {
			t.Errorf("%s refused: %v", a, err)
		}
	}
}

// brokerReviews: what the fake API server says about each token (by its sub claim) for the broker (#202, R128)
var brokerReviews = map[string]reviewAnswer{
	"alice":    {true, []string{"credential-broker"}, "system:serviceaccount:coding-agents:agent-alice"},
	"bob":      {true, []string{"credential-broker"}, "system:serviceaccount:coding-agents:agent-bob"},
	"proxyaud": {true, []string{"claude-proxy"}, "system:serviceaccount:coding-agents:agent-alice"},
	"otherns":  {true, []string{"credential-broker"}, "system:serviceaccount:default:agent-alice"},
	"unauth":   {false, nil, ""},
}

func brokerTok(name string) string { return fakeJWT(name, time.Now().Add(10*time.Minute)) }
