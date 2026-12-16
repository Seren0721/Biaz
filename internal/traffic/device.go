package traffic

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"baiz/internal/localtime"
)

// DeviceRelay accepts only an authenticated loopback connection transported by
// an owned ADB reverse mapping. It is deliberately not a public SOCKS proxy.
type DeviceRelay struct {
	MITM        atomic.Bool
	Addr, Token string
	listener    net.Listener
	config      Config
	proxy       *Proxy
	ctx         context.Context
	cancel      context.CancelFunc
	mu          sync.Mutex
	conns       map[net.Conn]bool
	wg          sync.WaitGroup
	once        sync.Once
	Event       func(map[string]any)
}

func StartDevice(config Config, event func(map[string]any)) (*DeviceRelay, error) {
	// Baseline App activity is not an agent-authored active server request.
	// Device/package/session/scope checks still apply to this capture channel.
	config.GuardHTTP = nil
	if config.Context == nil || config.Save == nil {
		return nil, fmt.Errorf("device capture requires context and storage")
	}
	ctx, cancel := context.WithCancel(config.Context)
	config.Context = ctx
	if config.EmulatorGateway {
		transport := config.Transport
		if transport == nil {
			transport = http.DefaultTransport.(*http.Transport)
		}
		transport = transport.Clone()
		transport.Proxy = nil
		transport.DisableCompression = true
		transport.ResponseHeaderTimeout = 45 * time.Second
		dial := transport.DialContext
		if dial == nil {
			dial = (&net.Dialer{Timeout: 20 * time.Second}).DialContext
		}
		transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			return dial(ctx, network, emulatorAddress(address))
		}
		config.Transport = transport
	}
	original := config.Save
	config.Save = func(e Exchange) error { e.Source = "device"; return original(e) }
	p, err := Start(config)
	if err != nil {
		cancel()
		return nil, err
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		p.Close()
		cancel()
		return nil, err
	}
	b := make([]byte, 32)
	if _, err = rand.Read(b); err != nil {
		l.Close()
		p.Close()
		cancel()
		return nil, err
	}
	d := &DeviceRelay{Addr: l.Addr().String(), Token: hex.EncodeToString(b), listener: l, config: config, proxy: p, ctx: ctx, cancel: cancel, conns: map[net.Conn]bool{}, Event: event}
	d.wg.Add(1)
	go d.accept()
	go func() { <-ctx.Done(); d.Close() }()
	return d, nil
}
func (d *DeviceRelay) Close() {
	d.once.Do(func() {
		d.cancel()
		d.listener.Close()
		d.mu.Lock()
		for c := range d.conns {
			c.Close()
		}
		d.mu.Unlock()
		d.wg.Wait()
		d.proxy.Close()
	})
}
func (d *DeviceRelay) accept() {
	defer d.wg.Done()
	for {
		c, e := d.listener.Accept()
		if e != nil {
			return
		}
		d.mu.Lock()
		if len(d.conns) >= 128 {
			d.mu.Unlock()
			c.Close()
			continue
		}
		d.conns[c] = true
		d.wg.Add(1)
		d.mu.Unlock()
		go func() {
			defer d.wg.Done()
			defer c.Close()
			defer func() { d.mu.Lock(); delete(d.conns, c); d.mu.Unlock() }()
			d.handle(c)
		}()
	}
}
func (d *DeviceRelay) handle(c net.Conn) {
	c.SetDeadline(time.Now().Add(10 * time.Second))
	r := bufio.NewReaderSize(c, 64<<10)
	line, e := r.ReadSlice('\n')
	if e != nil || len(line) > 24<<10 {
		return
	}
	f := strings.Fields(string(line))
	if len(f) < 3 || subtle.ConstantTimeCompare([]byte(f[1]), []byte(d.Token)) != 1 {
		return
	}
	if f[0] == "BAIZ-EVENT" && len(f) == 3 {
		raw, e := base64.RawURLEncoding.DecodeString(f[2])
		if e != nil || len(raw) > 16<<10 {
			return
		}
		var v map[string]any
		if json.Unmarshal(raw, &v) != nil {
			return
		}
		if d.Event != nil {
			d.Event(v)
		}
		io.WriteString(c, "OK\n")
		return
	}
	if f[0] != "BAIZ-TCP" || len(f) != 4 || net.ParseIP(f[2]) == nil {
		return
	}
	port, e := strconv.Atoi(f[3])
	if e != nil || port < 1 || port > 65535 {
		return
	}
	first, e := r.Peek(1)
	if e != nil {
		return
	}
	if first[0] != 22 {
		d.http(c, r, net.JoinHostPort(f[2], f[3]))
		return
	}
	if d.MITM.Load() {
		d.mitm(c, r, net.JoinHostPort(f[2], f[3]))
		return
	}
	// Peek preserves the exact TLS bytes for the upstream. Unparseable, ECH and
	// non-HTTP streams remain IP-bound; they are never labelled decrypted HTTP.
	host := f[2]
	head, e := r.Peek(5)
	if e == nil {
		n := int(head[3])<<8 | int(head[4])
		if n > 0 && n < 60<<10 {
			if record, e := r.Peek(n + 5); e == nil {
				if s := clientSNI(record[5:]); s != "" {
					host = s
				}
			}
		}
	}
	u := &url.URL{Scheme: "https", Host: net.JoinHostPort(host, f[3]), Path: "/"}
	x := Exchange{ID: newID(), Source: "device", StartedAt: localtime.Stamp(), Method: "CONNECT", URL: u.String(), Host: u.Host, Path: "/", Scheme: "https", State: "blocked", Error: "TLS 密文；未解密 HTTP"}
	if (d.config.Allow != nil && !d.config.Allow(u)) || (d.config.Exclude != nil && d.config.Exclude(u)) {
		x.Error = "设备目的地址不在授权范围或为平台端点"
		d.config.Save(x)
		return
	}
	if d.config.RequirePlaintext {
		x.State = "decryption_pending"
		x.Error = "本任务要求记录 HTTP 明文，证书准备尚未完成；未转发该 TLS 连接，请就绪后重试"
		d.config.Save(x)
		return
	}
	upstream, e := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(d.ctx, "tcp", d.destination(u.Host))
	if e != nil {
		x.State = "failed"
		x.Error = "设备 TLS 上游连接失败"
		d.config.Save(x)
		return
	}
	defer upstream.Close()
	c.SetDeadline(time.Time{})
	d.mu.Lock()
	d.conns[upstream] = true
	d.mu.Unlock()
	defer func() { d.mu.Lock(); delete(d.conns, upstream); d.mu.Unlock() }()
	request, response := recordBody(io.NopCloser(r)), recordBody(io.NopCloser(upstream))
	x.State = "running"
	if d.config.Save(x) != nil {
		return
	}
	start := time.Now()
	done := make(chan struct{})
	go func() {
		io.Copy(upstream, request)
		if tcp, ok := upstream.(*net.TCPConn); ok {
			tcp.CloseWrite()
		}
		close(done)
	}()
	io.Copy(c, response)
	c.Close()
	upstream.Close()
	<-done
	x.State = "opaque"
	x.DurationMS = time.Since(start).Milliseconds()
	x.Request = request.message("TLS", nil)
	x.Response = response.message("TLS", nil)
	d.config.Save(x)
}
func (d *DeviceRelay) http(c net.Conn, r *bufio.Reader, authority string) {
	pu, _ := url.Parse(d.proxy.URL)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pu), DisableCompression: true}, Timeout: 60 * time.Second}
	defer client.Transport.(*http.Transport).CloseIdleConnections()
	for {
		req, e := http.ReadRequest(r)
		if e != nil {
			if errors.Is(e, io.EOF) {
				return
			}
			d.config.Save(Exchange{ID: newID(), Source: "device", StartedAt: localtime.Stamp(), Method: "TCP", URL: "tcp://" + authority + "/", Host: authority, Path: "/", Scheme: "tcp", State: "unsupported", Error: "非 HTTP/TLS 流或 HTTP 解析失败，未转发；原始包见设备数据包记录"})
			return
		}
		if req.Method == "CONNECT" {
			return
		}
		req.RequestURI = ""
		req.URL.Scheme = "http"
		req.URL.Host = req.Host
		if req.Host == "" {
			req.URL.Host = authority
		}
		req.Header.Del("Proxy-Authorization")
		resp, e := client.Do(req)
		if e != nil {
			return
		}
		e = resp.Write(c)
		resp.Body.Close()
		if e != nil || req.Close || resp.Close {
			return
		}
		c.SetDeadline(time.Now().Add(60 * time.Second))
	}
}
func newID() string { b := make([]byte, 16); rand.Read(b); return "flow_" + hex.EncodeToString(b) }
func clientSNI(b []byte) string {
	// TLS Handshake(ClientHello): all lengths are bounded before advancing.
	if len(b) < 39 || b[0] != 1 {
		return ""
	}
	p := 38
	take := func(n int) []byte {
		if n < 0 || p+n > len(b) {
			p = len(b) + 1
			return nil
		}
		v := b[p : p+n]
		p += n
		return v
	}
	v := take(1)
	if v == nil {
		return ""
	}
	if take(int(v[0])) == nil {
		return ""
	}
	v = take(2)
	if v == nil {
		return ""
	}
	if take(int(v[0])<<8|int(v[1])) == nil {
		return ""
	}
	v = take(1)
	if v == nil {
		return ""
	}
	if take(int(v[0])) == nil {
		return ""
	}
	v = take(2)
	if v == nil {
		return ""
	}
	end := p + (int(v[0])<<8 | int(v[1]))
	if end > len(b) {
		return ""
	}
	for p+4 <= end {
		h := take(4)
		n := int(h[2])<<8 | int(h[3])
		if p+n > end {
			return ""
		}
		v = take(n)
		if h[0] == 0 && h[1] == 0 && n >= 5 {
			l := int(v[3])<<8 | int(v[4])
			if v[2] == 0 && l > 0 && 5+l <= len(v) {
				s := string(v[5 : 5+l])
				if strings.ContainsAny(s, "/:@\x00\r\n ") {
					return ""
				}
				return s
			}
		}
	}
	return ""
}

// CA is public trust material. Enabling interception requires explicit test-App
// trust; this component never modifies a device-wide trust store or pinning.
func (d *DeviceRelay) CA() string { return string(d.proxy.CAPEM) }
func (d *DeviceRelay) mitm(c net.Conn, r *bufio.Reader, authority string) {
	// Use SNI when available, preserving all original handshake bytes.
	host, port, _ := net.SplitHostPort(authority)
	h, e := r.Peek(5)
	if e != nil {
		return
	}
	n := int(h[3])<<8 | int(h[4])
	if n > 60<<10 {
		return
	}
	if b, e := r.Peek(n + 5); e == nil {
		if s := clientSNI(b[5:]); s != "" {
			host = s
		}
	}
	pu, _ := url.Parse(d.proxy.URL)
	up, e := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(d.ctx, "tcp", pu.Host)
	if e != nil {
		return
	}
	defer up.Close()
	req := &http.Request{Method: "CONNECT", URL: &url.URL{Host: net.JoinHostPort(host, port)}, Host: net.JoinHostPort(host, port), Header: make(http.Header)}
	password, _ := pu.User.Password()
	req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("baiz:"+password)))
	if e = req.Write(up); e != nil {
		return
	}
	br := bufio.NewReader(up)
	resp, e := http.ReadResponse(br, req)
	if e != nil || resp.StatusCode != 200 {
		return
	}
	c.SetDeadline(time.Time{})
	d.mu.Lock()
	d.conns[up] = true
	d.mu.Unlock()
	defer func() { d.mu.Lock(); delete(d.conns, up); d.mu.Unlock() }()
	done := make(chan struct{})
	go func() {
		io.Copy(up, r)
		if tcp, ok := up.(*net.TCPConn); ok {
			tcp.CloseWrite()
		}
		close(done)
	}()
	io.Copy(c, br)
	c.Close()
	up.Close()
	<-done
}

func emulatorAddress(address string) string {
	host, port, e := net.SplitHostPort(address)
	if e == nil && host == "10.0.2.2" {
		return net.JoinHostPort("127.0.0.1", port)
	}
	return address
}
func (d *DeviceRelay) destination(address string) string {
	if d.config.EmulatorGateway {
		return emulatorAddress(address)
	}
	return address
}
