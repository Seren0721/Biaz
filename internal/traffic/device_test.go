package traffic

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDeviceRelayAuthenticatedHTTPAndEvents(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "" {
			t.Error("leaked auth")
		}
		io.WriteString(w, "local-audit")
	}))
	defer origin.Close()
	u, _ := url.Parse(origin.URL)
	var mu sync.Mutex
	var flows []Exchange
	var events atomic.Int32
	d, e := StartDevice(Config{Context: context.Background(), Allow: func(target *url.URL) bool { return target.Host == u.Host }, Save: func(x Exchange) error { mu.Lock(); defer mu.Unlock(); flows = append(flows, x); return nil }}, func(map[string]any) { events.Add(1) })
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	c, _ := net.Dial("tcp", d.Addr)
	c.SetDeadline(time.Now().Add(time.Second))
	fmt.Fprintf(c, "BAIZ-EVENT wrong e30\n")
	b, _ := io.ReadAll(c)
	c.Close()
	if len(b) != 0 {
		t.Fatal("bad token accepted")
	}
	c, _ = net.Dial("tcp", d.Addr)
	fmt.Fprintf(c, "BAIZ-EVENT %s %s\n", d.Token, base64.RawURLEncoding.EncodeToString([]byte(`{"kind":"status"}`)))
	ack, _ := bufio.NewReader(c).ReadString('\n')
	c.Close()
	if ack != "OK\n" || events.Load() != 1 {
		t.Fatal("event not acked")
	}
	host, port, _ := net.SplitHostPort(u.Host)
	c, _ = net.Dial("tcp", d.Addr)
	c.SetDeadline(time.Now().Add(3 * time.Second))
	fmt.Fprintf(c, "BAIZ-TCP %s %s %s\nGET /feature HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", d.Token, host, port, u.Host)
	resp, e := http.ReadResponse(bufio.NewReader(c), nil)
	if e != nil {
		t.Fatal(e)
	}
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	c.Close()
	if string(b) != "local-audit" {
		t.Fatal(string(b))
	}
	d.Close()
	mu.Lock()
	defer mu.Unlock()
	found := false
	for _, x := range flows {
		if x.State == "completed" && x.Source == "device" && x.Path == "/feature" {
			found = true
		}
	}
	if !found {
		t.Fatal("device HTTP not recorded", flows)
	}
}
func TestDeviceRelayTLSOpaqueAndExplicitInterception(t *testing.T) {
	for _, mitm := range []bool{false, true} {
		t.Run(fmt.Sprint(mitm), func(t *testing.T) {
			origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "tls-local") }))
			defer origin.Close()
			u, _ := url.Parse(origin.URL)
			var mu sync.Mutex
			var flows []Exchange
			d, e := StartDevice(Config{Context: context.Background(), Allow: func(target *url.URL) bool { return target.Host == u.Host }, Transport: origin.Client().Transport.(*http.Transport), Save: func(x Exchange) error { mu.Lock(); defer mu.Unlock(); flows = append(flows, x); return nil }}, nil)
			if e != nil {
				t.Fatal(e)
			}
			defer d.Close()
			d.MITM.Store(mitm)
			c, _ := net.Dial("tcp", d.Addr)
			c.SetDeadline(time.Now().Add(3 * time.Second))
			host, port, _ := net.SplitHostPort(u.Host)
			fmt.Fprintf(c, "BAIZ-TCP %s %s %s\n", d.Token, host, port)
			pool := x509.NewCertPool()
			pool.AddCert(origin.Certificate())
			if mitm {
				pool.AppendCertsFromPEM([]byte(d.CA()))
			}
			tlsConn := tls.Client(c, &tls.Config{ServerName: host, RootCAs: pool, MinVersion: tls.VersionTLS12})
			if e = tlsConn.Handshake(); e != nil {
				t.Fatal(e)
			}
			fmt.Fprintf(tlsConn, "GET /proof HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", u.Host)
			resp, e := http.ReadResponse(bufio.NewReader(tlsConn), nil)
			if e != nil {
				t.Fatal(e)
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			tlsConn.Close()
			if string(b) != "tls-local" {
				t.Fatal(string(b))
			}
			d.Close()
			mu.Lock()
			defer mu.Unlock()
			found := false
			for _, x := range flows {
				if !mitm && x.State == "opaque" && x.Request.Bytes > 0 && strings.Contains(x.Error, "未解密") {
					found = true
				}
				if mitm && x.State == "completed" && x.Path == "/proof" {
					found = true
				}
			}
			if !found {
				t.Fatal("TLS capture mode wrong", flows)
			}
		})
	}
}

func TestPlaintextRequiredNeverFallsBackToOpaqueTLS(t *testing.T) {
	var connections atomic.Int32
	origin := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("unprepared plaintext capture reached origin")
	}))
	origin.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	origin.StartTLS()
	defer origin.Close()
	u, _ := url.Parse(origin.URL)
	var mu sync.Mutex
	var saved []Exchange
	d, err := StartDevice(Config{Context: context.Background(), RequirePlaintext: true,
		Allow: func(target *url.URL) bool { return target.Host == u.Host },
		Save:  func(x Exchange) error { mu.Lock(); defer mu.Unlock(); saved = append(saved, x); return nil },
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	c, err := net.Dial("tcp", d.Addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(3 * time.Second))
	host, port, _ := net.SplitHostPort(u.Host)
	fmt.Fprintf(c, "BAIZ-TCP %s %s %s\n", d.Token, host, port)
	pool := x509.NewCertPool()
	pool.AddCert(origin.Certificate())
	tlsConn := tls.Client(c, &tls.Config{ServerName: host, RootCAs: pool, MinVersion: tls.VersionTLS12})
	if err = tlsConn.Handshake(); err == nil {
		t.Fatal("unprepared TLS was silently forwarded")
	}
	d.Close()
	mu.Lock()
	defer mu.Unlock()
	if connections.Load() != 0 || len(saved) != 1 || saved[0].State != "decryption_pending" || len(saved[0].Request.Body) != 0 || len(saved[0].Response.Body) != 0 {
		t.Fatalf("expected only a preparation failure, connections=%d records=%+v", connections.Load(), saved)
	}
}
func TestDeviceRelayScopeBlocksWithoutOrigin(t *testing.T) {
	var called atomic.Bool
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called.Store(true) }))
	defer origin.Close()
	u, _ := url.Parse(origin.URL)
	d, e := StartDevice(Config{Context: context.Background(), Allow: func(*url.URL) bool { return false }, Save: func(Exchange) error { return nil }}, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	host, port, _ := net.SplitHostPort(u.Host)
	c, _ := net.Dial("tcp", d.Addr)
	defer c.Close()
	c.SetDeadline(time.Now().Add(time.Second))
	fmt.Fprintf(c, "BAIZ-TCP %s %s %s\nGET / HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", d.Token, host, port, u.Host)
	resp, e := http.ReadResponse(bufio.NewReader(c), nil)
	if e != nil {
		t.Fatal(e)
	}
	resp.Body.Close()
	if called.Load() || resp.StatusCode != 403 {
		t.Fatal("scope bypass")
	}
}

func TestVerifiedEmulatorGatewayRetainsOriginalScopeAndHost(t *testing.T) {
	var originHost atomic.Value
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originHost.Store(r.Host)
		io.WriteString(w, "gateway-local")
	}))
	defer origin.Close()
	u, _ := url.Parse(origin.URL)
	gateway := strings.Replace(u.Host, "127.0.0.1", "10.0.2.2", 1)
	var mu sync.Mutex
	var saved []Exchange
	d, e := StartDevice(Config{Context: context.Background(), EmulatorGateway: true, Allow: func(target *url.URL) bool { return target.Host == gateway }, Save: func(x Exchange) error { mu.Lock(); defer mu.Unlock(); saved = append(saved, x); return nil }}, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	_, port, _ := net.SplitHostPort(gateway)
	c, _ := net.Dial("tcp", d.Addr)
	c.SetDeadline(time.Now().Add(3 * time.Second))
	fmt.Fprintf(c, "BAIZ-TCP %s 10.0.2.2 %s\nGET /local HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", d.Token, port, gateway)
	resp, e := http.ReadResponse(bufio.NewReader(c), nil)
	if e != nil {
		t.Fatal(e)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	c.Close()
	d.Close()
	if string(b) != "gateway-local" || originHost.Load() != gateway {
		t.Fatal("local gateway failed or host was changed", string(b), originHost.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	found := false
	for _, x := range saved {
		if x.State == "completed" && x.Host == gateway && x.URL == "http://"+gateway+"/local" {
			found = true
		}
	}
	if !found {
		t.Fatal("original scoped authority lost", saved)
	}
}

func TestDeviceRelayMITMPreservesResponseAfterClientHalfClose(t *testing.T) {
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(60 * time.Millisecond)
		io.WriteString(w, "delayed-mitm-body")
	}))
	defer origin.Close()
	u, _ := url.Parse(origin.URL)
	d, err := StartDevice(Config{
		Context:   context.Background(),
		Allow:     func(target *url.URL) bool { return target.Host == u.Host },
		Transport: origin.Client().Transport.(*http.Transport),
		Save:      func(Exchange) error { return nil },
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	d.MITM.Store(true)
	rawConn, err := net.Dial("tcp", d.Addr)
	if err != nil {
		t.Fatal(err)
	}
	defer rawConn.Close()
	rawConn.SetDeadline(time.Now().Add(3 * time.Second))
	host, port, _ := net.SplitHostPort(u.Host)
	fmt.Fprintf(rawConn, "BAIZ-TCP %s %s %s\n", d.Token, host, port)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(d.CA()))
	tlsConn := tls.Client(rawConn, &tls.Config{ServerName: host, RootCAs: pool, MinVersion: tls.VersionTLS12})
	if err = tlsConn.Handshake(); err != nil {
		t.Fatal(err)
	}
	if _, err = fmt.Fprintf(tlsConn, "GET /half-close HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", u.Host); err != nil {
		t.Fatal(err)
	}
	if err = tlsConn.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(tlsConn), nil)
	if err != nil {
		t.Fatalf("expected full MITM response after client half-close, got %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || string(body) != "delayed-mitm-body" {
		t.Fatalf("unexpected response body=%q err=%v", body, err)
	}
}
