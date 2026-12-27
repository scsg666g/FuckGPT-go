package providers

import (
	"bytes"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	chainRelayHost        = "127.0.0.1"
	chainHandshakeTimeout = 15 * time.Second
	chainRelayIdleTimeout = 300 * time.Second
	chainRelayIdleSeconds = 300.0
	chainMaxCachedRelays  = 128
)

func init() {
	chainThroughFrontImpl = func(front, upstream string) string {
		if strings.TrimSpace(front) == "" {
			return upstream
		}
		return chainProxyURLImpl(upstream)
	}
}

// ProxyEndpoint mirrors core.proxy_chain.ProxyEndpoint.
type ProxyEndpoint struct {
	Scheme   string
	Host     string
	Port     int
	Username string
	Password string
}

func (e ProxyEndpoint) IsHTTP() bool   { return e.Scheme == "http" || e.Scheme == "https" }
func (e ProxyEndpoint) IsSOCKS5() bool { return e.Scheme == "socks5" || e.Scheme == "socks5h" }

// ParseProxyEndpoint mirrors core.proxy_chain.parse_proxy_endpoint.
func ParseProxyEndpoint(raw string) (ProxyEndpoint, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return ProxyEndpoint{}, errors.New("代理地址为空")
	}
	parsed, err := url.Parse(text)
	if err != nil {
		// Distinguish malformed ports like Python's ValueError on parsed.port.
		if strings.Contains(strings.ToLower(err.Error()), "port") {
			return ProxyEndpoint{}, errors.New("代理端口无效")
		}
		return ProxyEndpoint{}, fmt.Errorf("代理地址无效: %v", err)
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	switch scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return ProxyEndpoint{}, fmt.Errorf("不支持的代理协议: %s", scheme)
	}
	host := strings.TrimSpace(parsed.Hostname())
	if host == "" {
		return ProxyEndpoint{}, errors.New("代理地址缺少主机名")
	}
	port := 0
	if portText := parsed.Port(); portText != "" {
		n, perr := strconv.Atoi(portText)
		if perr != nil {
			return ProxyEndpoint{}, errors.New("代理端口无效")
		}
		port = n
	}
	if port < 1 || port > 65535 {
		return ProxyEndpoint{}, errors.New("代理端口无效")
	}
	username, password := "", ""
	if parsed.User != nil {
		username = parsed.User.Username()
		password, _ = parsed.User.Password()
	}
	return ProxyEndpoint{Scheme: scheme, Host: host, Port: port, Username: username, Password: password}, nil
}

func formatAuthority(host string, port int) string {
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		return fmt.Sprintf("[%s]:%d", host, port)
	}
	return fmt.Sprintf("%s:%d", host, port)
}

func parseHostPort(value string, defaultPort int) (string, int, error) {
	text := strings.TrimSpace(value)
	if text == "" {
		return "", 0, errors.New("缺少目标地址")
	}
	var host, portText string
	if strings.HasPrefix(text, "[") {
		idx := strings.Index(text, "]")
		if idx < 0 {
			return "", 0, fmt.Errorf("无效的目标地址: %s", text)
		}
		host = text[1:idx]
		rest := strings.TrimPrefix(text[idx+1:], ":")
		portText = rest
	} else if strings.Count(text, ":") == 1 {
		idx := strings.LastIndex(text, ":")
		host = text[:idx]
		portText = text[idx+1:]
	} else {
		host = text
	}
	port := defaultPort
	if portText != "" {
		n, err := strconv.Atoi(portText)
		if err != nil {
			return "", 0, fmt.Errorf("无效的目标地址: %s", text)
		}
		port = n
	}
	if host == "" || port < 1 || port > 65535 {
		return "", 0, fmt.Errorf("无效的目标地址: %s", text)
	}
	return host, port, nil
}

func recvUntil(conn net.Conn, marker []byte, limit int) ([]byte, []byte, error) {
	buffer := []byte{}
	chunk := make([]byte, 4096)
	for !bytes.Contains(buffer, marker) {
		n, err := conn.Read(chunk)
		if n > 0 {
			buffer = append(buffer, chunk[:n]...)
			if len(buffer) > limit {
				return nil, nil, errors.New("HTTP 头过大")
			}
		}
		if err != nil {
			if err == io.EOF || n == 0 {
				return nil, nil, errors.New("连接提前关闭")
			}
			return nil, nil, err
		}
	}
	idx := bytes.Index(buffer, marker)
	return buffer[:idx], buffer[idx+len(marker):], nil
}

func recvExact(conn net.Conn, count int) ([]byte, error) {
	data := make([]byte, 0, count)
	buf := make([]byte, count)
	for len(data) < count {
		n, err := conn.Read(buf[:count-len(data)])
		if n > 0 {
			data = append(data, buf[:n]...)
		}
		if err != nil {
			if err == io.EOF {
				return nil, errors.New("连接提前关闭")
			}
			return nil, err
		}
	}
	return data, nil
}

func httpProxyConnect(conn net.Conn, endpoint ProxyEndpoint, host string, port int) error {
	authority := formatAuthority(host, port)
	lines := []string{
		"CONNECT " + authority + " HTTP/1.1",
		"Host: " + authority,
		"Proxy-Connection: keep-alive",
	}
	if endpoint.Username != "" || endpoint.Password != "" {
		token := base64.StdEncoding.EncodeToString([]byte(endpoint.Username + ":" + endpoint.Password))
		lines = append(lines, "Proxy-Authorization: Basic "+token)
	}
	if _, err := conn.Write([]byte(strings.Join(lines, "\r\n") + "\r\n\r\n")); err != nil {
		return err
	}
	head, _, err := recvUntil(conn, []byte("\r\n\r\n"), 65536)
	if err != nil {
		return err
	}
	statusLine := string(head)
	if idx := strings.Index(statusLine, "\r\n"); idx >= 0 {
		statusLine = statusLine[:idx]
	}
	parts := strings.SplitN(statusLine, " ", 3)
	if len(parts) < 2 || parts[1] != "200" {
		if len(statusLine) > 120 {
			statusLine = statusLine[:120]
		}
		return fmt.Errorf("代理 CONNECT 被拒绝: %s", statusLine)
	}
	return nil
}

func socksAddress(host string, port int) ([]byte, error) {
	if ip := net.ParseIP(host); ip != nil {
		if v4 := ip.To4(); v4 != nil {
			out := []byte{0x01}
			out = append(out, v4...)
			var p [2]byte
			binary.BigEndian.PutUint16(p[:], uint16(port))
			return append(out, p[:]...), nil
		}
		out := []byte{0x04}
		out = append(out, ip.To16()...)
		var p [2]byte
		binary.BigEndian.PutUint16(p[:], uint16(port))
		return append(out, p[:]...), nil
	}
	encoded := []byte(host)
	if len(encoded) > 255 {
		return nil, errors.New("SOCKS5 目标主机名过长")
	}
	out := []byte{0x03}
	out = append(out, byte(len(encoded)))
	out = append(out, encoded...)
	var p [2]byte
	binary.BigEndian.PutUint16(p[:], uint16(port))
	return append(out, p[:]...), nil
}

func socks5Connect(conn net.Conn, endpoint ProxyEndpoint, host string, port int) error {
	hasCredentials := endpoint.Username != "" || endpoint.Password != ""
	methods := []byte{0x00}
	if hasCredentials {
		methods = append(methods, 0x02)
	}
	greeting := append([]byte{0x05, byte(len(methods))}, methods...)
	if _, err := conn.Write(greeting); err != nil {
		return err
	}
	reply, err := recvExact(conn, 2)
	if err != nil {
		return err
	}
	if reply[0] != 0x05 {
		return errors.New("SOCKS5 代理握手失败")
	}
	method := reply[1]
	if method == 0x02 {
		if !hasCredentials {
			return errors.New("SOCKS5 代理要求账号密码")
		}
		username := []byte(endpoint.Username)
		password := []byte(endpoint.Password)
		if len(username) > 255 || len(password) > 255 {
			return errors.New("SOCKS5 账号或密码过长")
		}
		auth := append([]byte{0x01, byte(len(username))}, username...)
		auth = append(auth, byte(len(password)))
		auth = append(auth, password...)
		if _, err := conn.Write(auth); err != nil {
			return err
		}
		authReply, err := recvExact(conn, 2)
		if err != nil {
			return err
		}
		if authReply[1] != 0x00 {
			return errors.New("SOCKS5 认证失败")
		}
	} else if method != 0x00 {
		return fmt.Errorf("SOCKS5 代理不接受认证方式: %d", method)
	}
	addr, err := socksAddress(host, port)
	if err != nil {
		return err
	}
	request := append([]byte{0x05, 0x01, 0x00}, addr...)
	if _, err := conn.Write(request); err != nil {
		return err
	}
	header, err := recvExact(conn, 4)
	if err != nil {
		return err
	}
	if header[0] != 0x05 {
		return errors.New("SOCKS5 代理响应异常")
	}
	if header[1] != 0x00 {
		return fmt.Errorf("SOCKS5 代理连接目标失败: code=%d", header[1])
	}
	switch header[3] {
	case 0x01:
		_, err = recvExact(conn, 4+2)
	case 0x04:
		_, err = recvExact(conn, 16+2)
	case 0x03:
		lengthBytes, lerr := recvExact(conn, 1)
		if lerr != nil {
			return lerr
		}
		_, err = recvExact(conn, int(lengthBytes[0])+2)
	default:
		return fmt.Errorf("SOCKS5 代理返回未知地址类型: %d", header[3])
	}
	return err
}

func proxyConnect(conn net.Conn, endpoint ProxyEndpoint, host string, port int) error {
	if endpoint.IsHTTP() {
		return httpProxyConnect(conn, endpoint, host, port)
	}
	if endpoint.IsSOCKS5() {
		return socks5Connect(conn, endpoint, host, port)
	}
	return fmt.Errorf("不支持的代理协议: %s", endpoint.Scheme)
}

func openChainTunnel(front, upstream ProxyEndpoint, targetHost string, targetPort int) (net.Conn, error) {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(front.Host, strconv.Itoa(front.Port)), chainHandshakeTimeout)
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(chainHandshakeTimeout))
	closeConn := func() {
		_ = conn.Close()
	}
	var sock net.Conn = conn
	if front.Scheme == "https" {
		tlsConn := tls.Client(conn, &tls.Config{ServerName: front.Host, MinVersion: tls.VersionTLS12})
		if herr := tlsConn.Handshake(); herr != nil {
			closeConn()
			return nil, herr
		}
		sock = tlsConn
	}
	if err := proxyConnect(sock, front, upstream.Host, upstream.Port); err != nil {
		closeConn()
		return nil, err
	}
	if err := proxyConnect(sock, upstream, targetHost, targetPort); err != nil {
		closeConn()
		return nil, err
	}
	_ = sock.SetDeadline(time.Time{})
	return sock, nil
}

func rewritePlainHTTPRequest(head, leftover []byte) []byte {
	lines := bytes.Split(head, []byte("\r\n"))
	if len(lines) > 0 {
		parts := strings.SplitN(string(lines[0]), " ", 3)
		if len(parts) >= 3 {
			method, target, version := parts[0], parts[1], parts[2]
			if parsed, err := url.Parse(target); err == nil && parsed.Scheme != "" && parsed.Hostname() != "" {
				path := parsed.EscapedPath()
				if path == "" {
					path = "/"
				}
				if parsed.RawQuery != "" {
					path = path + "?" + parsed.RawQuery
				}
				lines[0] = []byte(method + " " + path + " " + version)
			}
		}
	}
	forwarded := [][]byte{}
	if len(lines) > 0 {
		forwarded = append(forwarded, lines[0])
	}
	for _, line := range lines[1:] {
		if len(line) == 0 {
			continue
		}
		name := string(line)
		if idx := strings.Index(name, ":"); idx >= 0 {
			name = name[:idx]
		}
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "proxy-authorization", "proxy-connection", "connection":
			continue
		}
		forwarded = append(forwarded, line)
	}
	forwarded = append(forwarded, []byte("Connection: close"))
	out := bytes.Join(forwarded, []byte("\r\n"))
	out = append(out, []byte("\r\n\r\n")...)
	out = append(out, leftover...)
	return out
}

func relayBidirectional(client, tunnel net.Conn, onTraffic func(target string, upload, download int64)) {
	done := make(chan struct{}, 2)
	copyDirection := func(src, dst net.Conn, upload bool) {
		defer func() { done <- struct{}{} }()
		buf := make([]byte, 65536)
		for {
			_ = src.SetReadDeadline(time.Now().Add(chainRelayIdleTimeout))
			n, err := src.Read(buf)
			if n > 0 {
				if _, werr := dst.Write(buf[:n]); werr != nil {
					return
				}
				if onTraffic != nil {
					if upload {
						onTraffic("", int64(n), 0)
					} else {
						onTraffic("", 0, int64(n))
					}
				}
			}
			if err != nil {
				return
			}
		}
	}
	go copyDirection(client, tunnel, true)
	go copyDirection(tunnel, client, false)
	<-done
	_ = client.Close()
	_ = tunnel.Close()
	<-done
}

func handleClientSocket(client net.Conn, upstream ProxyEndpoint, onTraffic func(target string, upload, download int64)) {
	var tunnel net.Conn
	defer func() {
		if tunnel != nil {
			_ = tunnel.Close()
		}
		_ = client.Close()
	}()
	fail := func() {
		_, _ = client.Write([]byte("HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"))
	}
	_ = client.SetDeadline(time.Now().Add(chainHandshakeTimeout))
	head, leftover, err := recvUntil(client, []byte("\r\n\r\n"), 65536)
	if err != nil {
		fail()
		return
	}
	lines := bytes.Split(head, []byte("\r\n"))
	if len(lines) == 0 || len(lines[0]) == 0 {
		return
	}
	requestParts := strings.SplitN(string(lines[0]), " ", 3)
	if len(requestParts) < 3 {
		fail()
		return
	}
	method, target := requestParts[0], requestParts[1]
	isConnect := strings.ToUpper(method) == "CONNECT"
	var targetHost string
	var targetPort int
	if isConnect {
		targetHost, targetPort, err = parseHostPort(target, 443)
	} else {
		parsed, perr := url.Parse(target)
		if perr != nil || parsed.Hostname() == "" {
			fail()
			return
		}
		targetHost = parsed.Hostname()
		targetPort = 443
		if parsed.Scheme != "https" {
			targetPort = 80
		}
		if portText := parsed.Port(); portText != "" {
			if n, nerr := strconv.Atoi(portText); nerr == nil {
				targetPort = n
			}
		}
	}
	if err != nil {
		fail()
		return
	}
	frontURL := FrontProxyURL()
	if frontURL == "" {
		fail()
		return
	}
	front, err := ParseProxyEndpoint(frontURL)
	if err != nil {
		fail()
		return
	}
	tunnel, err = openChainTunnel(front, upstream, targetHost, targetPort)
	if err != nil {
		fail()
		return
	}
	targetLabel := targetHost
	record := func(_ string, upload, download int64) {
		if onTraffic != nil {
			onTraffic(targetLabel, upload, download)
		}
	}
	if isConnect {
		if _, err := client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
			return
		}
		if len(leftover) > 0 {
			if _, err := tunnel.Write(leftover); err != nil {
				return
			}
			record(targetLabel, int64(len(leftover)), 0)
		}
	} else {
		forwarded := rewritePlainHTTPRequest(head, leftover)
		if _, err := tunnel.Write(forwarded); err != nil {
			return
		}
		record(targetLabel, int64(len(forwarded)), 0)
	}
	_ = client.SetDeadline(time.Time{})
	relayBidirectional(client, tunnel, record)
}

// ---------- relay registry ----------

type trafficEntry struct {
	UploadBytes   int64
	DownloadBytes int64
}

type chainRelay struct {
	upstreamURL string
	upstream    ProxyEndpoint
	listener    net.Listener
	port        int

	closeOnce sync.Once
	closed    chan struct{}

	mu            sync.Mutex
	active        int
	lastUsed      time.Time
	uploadBytes   int64
	downloadBytes int64
	connections   int64
	targetTraffic map[string]*trafficEntry
}

func newChainRelay(upstreamURL string) (*chainRelay, error) {
	upstream, err := ParseProxyEndpoint(upstreamURL)
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", chainRelayHost+":0")
	if err != nil {
		return nil, err
	}
	tcpAddr, _ := listener.Addr().(*net.TCPAddr)
	port := 0
	if tcpAddr != nil {
		port = tcpAddr.Port
	}
	r := &chainRelay{
		upstreamURL: upstreamURL, upstream: upstream, listener: listener, port: port,
		closed: make(chan struct{}), lastUsed: time.Now(), targetTraffic: map[string]*trafficEntry{},
	}
	go r.acceptLoop()
	return r, nil
}

func (r *chainRelay) localURL() string {
	return fmt.Sprintf("http://%s:%d", chainRelayHost, r.port)
}

func (r *chainRelay) alive() bool {
	select {
	case <-r.closed:
		return false
	default:
		return true
	}
}

func (r *chainRelay) hasActiveConnections() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active > 0
}

func (r *chainRelay) touch() {
	r.mu.Lock()
	r.lastUsed = time.Now()
	r.mu.Unlock()
}

func (r *chainRelay) idleSeconds() float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return time.Since(r.lastUsed).Seconds()
}

func (r *chainRelay) close() {
	r.closeOnce.Do(func() {
		close(r.closed)
		_ = r.listener.Close()
	})
}

func (r *chainRelay) acceptLoop() {
	for {
		client, err := r.listener.Accept()
		if err != nil {
			return
		}
		r.mu.Lock()
		r.active++
		r.lastUsed = time.Now()
		r.connections++
		r.mu.Unlock()
		relayTrafficMu.Lock()
		relayConnections++
		relayTrafficMu.Unlock()
		go func(conn net.Conn) {
			defer func() {
				r.mu.Lock()
				if r.active > 0 {
					r.active--
				}
				r.lastUsed = time.Now()
				r.mu.Unlock()
			}()
			handleClientSocket(conn, r.upstream, r.recordTraffic)
		}(client)
	}
}

func (r *chainRelay) recordTraffic(target string, upload, download int64) {
	r.mu.Lock()
	r.uploadBytes += upload
	r.downloadBytes += download
	entry := r.targetTraffic[target]
	if entry == nil {
		entry = &trafficEntry{}
		r.targetTraffic[target] = entry
	}
	entry.UploadBytes += upload
	entry.DownloadBytes += download
	r.mu.Unlock()

	relayTrafficMu.Lock()
	relayUploadBytes += upload
	relayDownloadBytes += download
	targetEntry := relayTargets[target]
	if targetEntry == nil {
		targetEntry = &trafficEntry{}
		relayTargets[target] = targetEntry
	}
	targetEntry.UploadBytes += upload
	targetEntry.DownloadBytes += download
	relayTrafficMu.Unlock()
}

var (
	relaysMu        sync.Mutex
	relays          = map[string]*chainRelay{}
	relaysByPort    = map[int]*chainRelay{}
	relayJanitorRun bool

	relayTrafficMu     sync.Mutex
	relayUploadBytes   int64
	relayDownloadBytes int64
	relayConnections   int64
	relayTargets       = map[string]*trafficEntry{}
)

func targetsSnapshot(source map[string]*trafficEntry) map[string]any {
	out := map[string]any{}
	for host, values := range source {
		out[host] = map[string]any{"upload_bytes": values.UploadBytes, "download_bytes": values.DownloadBytes}
	}
	return out
}

// ChainProxyTrafficTotals mirrors core.proxy_chain.proxy_chain_traffic_totals.
func ChainProxyTrafficTotals() map[string]any {
	relayTrafficMu.Lock()
	defer relayTrafficMu.Unlock()
	return map[string]any{
		"upload_bytes":   relayUploadBytes,
		"download_bytes": relayDownloadBytes,
		"total_bytes":    relayUploadBytes + relayDownloadBytes,
		"connections":    relayConnections,
		"targets":        targetsSnapshot(relayTargets),
	}
}

// ChainProxyTrafficSnapshot mirrors core.proxy_chain.proxy_chain_traffic_snapshot.
func ChainProxyTrafficSnapshot() []map[string]any {
	relaysMu.Lock()
	list := make([]*chainRelay, 0, len(relaysByPort))
	for _, relay := range relaysByPort {
		list = append(list, relay)
	}
	relaysMu.Unlock()
	out := make([]map[string]any, 0, len(list))
	for _, relay := range list {
		relay.mu.Lock()
		out = append(out, map[string]any{
			"upstream":       relay.upstreamURL,
			"port":           relay.port,
			"upload_bytes":   relay.uploadBytes,
			"download_bytes": relay.downloadBytes,
			"connections":    relay.connections,
			"active":         relay.active > 0,
			"alive":          relay.alive(),
			"targets":        targetsSnapshot(relay.targetTraffic),
		})
		relay.mu.Unlock()
	}
	return out
}

func evictRelaysLocked() {
	for _, relay := range relays {
		if !relay.alive() || (!relay.hasActiveConnections() && relay.idleSeconds() >= chainRelayIdleSeconds) {
			relay.close()
			delete(relays, relay.upstreamURL)
			delete(relaysByPort, relay.port)
		}
	}
}

func relayJanitorLoop() {
	for {
		time.Sleep(30 * time.Second)
		relaysMu.Lock()
		evictRelaysLocked()
		relaysMu.Unlock()
	}
}

func getRelay(upstreamURL string) (*chainRelay, error) {
	relaysMu.Lock()
	defer relaysMu.Unlock()
	if existing := relays[upstreamURL]; existing != nil && existing.alive() {
		existing.touch()
		return existing, nil
	}
	evictRelaysLocked()
	if len(relays) >= chainMaxCachedRelays {
		idle := []*chainRelay{}
		for _, relay := range relays {
			if !relay.hasActiveConnections() {
				idle = append(idle, relay)
			}
		}
		sort.SliceStable(idle, func(i, j int) bool {
			return idle[i].idleSeconds() > idle[j].idleSeconds()
		})
		removeCount := len(relays) - chainMaxCachedRelays + 1
		if removeCount < 1 {
			removeCount = 1
		}
		for i := 0; i < len(idle) && i < removeCount; i++ {
			relay := idle[i]
			relay.close()
			delete(relays, relay.upstreamURL)
			delete(relaysByPort, relay.port)
		}
	}
	relay, err := newChainRelay(upstreamURL)
	if err != nil {
		return nil, err
	}
	relays[upstreamURL] = relay
	relaysByPort[relay.port] = relay
	if !relayJanitorRun {
		relayJanitorRun = true
		go relayJanitorLoop()
	}
	return relay, nil
}

func chainProxyURLImpl(upstream string) string {
	upstream = strings.TrimSpace(upstream)
	if upstream == "" {
		return upstream
	}
	if IsChainProxyURL(upstream) {
		return upstream
	}
	front := FrontProxyURL()
	if front == "" || front == upstream {
		return upstream
	}
	if _, err := ParseProxyEndpoint(front); err != nil {
		log.Printf("前置代理或上游代理地址无效，跳过链式转发: %v", err)
		return upstream
	}
	if _, err := ParseProxyEndpoint(upstream); err != nil {
		log.Printf("前置代理或上游代理地址无效，跳过链式转发: %v", err)
		return upstream
	}
	relay, err := getRelay(upstream)
	if err != nil {
		log.Printf("启动前置代理链式转发失败，继续直连上游代理: %v", err)
		return upstream
	}
	return relay.localURL()
}

func localRelayPort(rawURL string) (int, bool) {
	text := strings.TrimSpace(rawURL)
	if text == "" {
		return 0, false
	}
	parsed, err := url.Parse(text)
	if err != nil {
		return 0, false
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return 0, false
	}
	host := parsed.Hostname()
	if host != chainRelayHost && host != "localhost" {
		return 0, false
	}
	if parsed.User != nil && (parsed.User.Username() != "" || hasPassword(parsed.User)) {
		return 0, false
	}
	portText := parsed.Port()
	if portText == "" {
		return 0, false
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port == 0 {
		return 0, false
	}
	return port, true
}

func hasPassword(info *url.Userinfo) bool {
	_, ok := info.Password()
	return ok
}

// IsChainProxyURL reports whether url is a live local chain relay address.
func IsChainProxyURL(rawURL string) bool {
	port, ok := localRelayPort(rawURL)
	if !ok {
		return false
	}
	relaysMu.Lock()
	defer relaysMu.Unlock()
	relay := relaysByPort[port]
	return relay != nil && relay.alive()
}

// DescribeChainProxyURL mirrors core.proxy_chain.describe_chain_proxy_url.
func DescribeChainProxyURL(rawURL string) string {
	port, ok := localRelayPort(rawURL)
	if !ok {
		return ""
	}
	relaysMu.Lock()
	relay := relaysByPort[port]
	upstream := ""
	if relay != nil {
		upstream = relay.upstreamURL
	}
	relaysMu.Unlock()
	if upstream == "" {
		return ""
	}
	if IsChainProxyURL(upstream) {
		return "前置代理链"
	}
	return "前置代理 → " + MaskProxyURL(upstream)
}

var _ = io.EOF
