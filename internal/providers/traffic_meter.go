package providers

import (
	"bytes"
	"crypto/tls"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ClassifyProxyRoute mirrors core.traffic_meter.classify_proxy_route.
func ClassifyProxyRoute(proxyURL, requestedMode string) (string, bool) {
	text := strings.TrimSpace(proxyURL)
	mode := strings.ToLower(strings.TrimSpace(requestedMode))
	frontURL := strings.TrimSpace(FrontProxyURL())
	if mode == "proxy_service" || mode == "service" {
		return "proxy_service", text != "" && IsChainProxyURL(text)
	}
	if text == "" || mode == "direct" || mode == "none" || mode == "off" {
		return "direct", false
	}
	if mode == "front_proxy" || mode == "front" {
		return "front_proxy", false
	}
	if frontURL != "" && text == frontURL {
		return "front_proxy", false
	}
	if IsChainProxyURL(text) {
		return "proxy_service", true
	}
	return "manual", false
}

// Classify2FAEgress mirrors core.traffic_meter.classify_2fa_egress.
func Classify2FAEgress(resolvedMode, resolvedProxy, registrationProxyMode string) (string, bool) {
	mode := strings.ToLower(strings.TrimSpace(resolvedMode))
	if mode == "direct" {
		return "direct", false
	}
	if mode == "front_proxy" {
		return "front_proxy", false
	}
	if strings.TrimSpace(resolvedProxy) == "" {
		return "direct", false
	}
	return ClassifyProxyRoute(resolvedProxy, registrationProxyMode)
}

type stageTargetTraffic struct {
	UploadBytes   int64
	DownloadBytes int64
}

// StageTrafficMeter mirrors core.traffic_meter.StageTrafficMeter: a per-stage
// local HTTP/CONNECT proxy relay with isolated byte counters.
type StageTrafficMeter struct {
	upstreamProxy string
	label         string
	endpoint      *ProxyEndpoint
	listener      net.Listener
	closed        chan struct{}
	closeOnce     sync.Once

	mu              sync.Mutex
	uploadBytes     int64
	downloadBytes   int64
	connectionCount int64
	targetTraffic   map[string]*stageTargetTraffic
}

// NewStageTrafficMeter starts a local metering relay that forwards via upstreamProxy
// (or connects directly when upstreamProxy is empty).
func NewStageTrafficMeter(upstreamProxy, label string) (*StageTrafficMeter, error) {
	upstream := strings.TrimSpace(upstreamProxy)
	var endpoint *ProxyEndpoint
	if upstream != "" {
		parsed, err := ParseProxyEndpoint(upstream)
		if err != nil {
			return nil, err
		}
		endpoint = &parsed
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	m := &StageTrafficMeter{
		upstreamProxy: upstream,
		label:         label,
		endpoint:      endpoint,
		listener:      ln,
		closed:        make(chan struct{}),
		targetTraffic: map[string]*stageTargetTraffic{},
	}
	go m.acceptLoop()
	return m, nil
}

// LocalURL returns the local proxy URL clients should use.
func (m *StageTrafficMeter) LocalURL() string {
	if m == nil || m.listener == nil {
		return ""
	}
	return "http://" + m.listener.Addr().String()
}

// Close stops the listener; in-flight connections end naturally or on peer close.
func (m *StageTrafficMeter) Close() {
	if m == nil {
		return
	}
	m.closeOnce.Do(func() {
		close(m.closed)
		if m.listener != nil {
			_ = m.listener.Close()
		}
	})
}

// Snapshot mirrors StageTrafficMeter.snapshot().
func (m *StageTrafficMeter) Snapshot() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	upload := m.uploadBytes
	download := m.downloadBytes
	targets := make(map[string]any, len(m.targetTraffic))
	for host, entry := range m.targetTraffic {
		targets[host] = map[string]any{
			"upload_bytes": entry.UploadBytes, "download_bytes": entry.DownloadBytes,
		}
	}
	return map[string]any{
		"upload_bytes": upload, "download_bytes": download, "total_bytes": upload + download,
		"connections": m.connectionCount, "targets": targets,
	}
}

func (m *StageTrafficMeter) acceptLoop() {
	for {
		client, err := m.listener.Accept()
		if err != nil {
			select {
			case <-m.closed:
				return
			default:
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			return
		}
		m.mu.Lock()
		m.connectionCount++
		m.mu.Unlock()
		go m.serveClient(client)
	}
}

func (m *StageTrafficMeter) recordTraffic(target string, upload, download int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.uploadBytes += upload
	m.downloadBytes += download
	entry := m.targetTraffic[target]
	if entry == nil {
		entry = &stageTargetTraffic{}
		m.targetTraffic[target] = entry
	}
	entry.UploadBytes += upload
	entry.DownloadBytes += download
}

func (m *StageTrafficMeter) openTunnel(host string, port int) (net.Conn, error) {
	if m.endpoint == nil {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), chainHandshakeTimeout)
		if err != nil {
			return nil, err
		}
		return conn, nil
	}
	endpoint := *m.endpoint
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(endpoint.Host, strconv.Itoa(endpoint.Port)), chainHandshakeTimeout)
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(chainHandshakeTimeout))
	var sock net.Conn = conn
	if endpoint.Scheme == "https" {
		tlsConn := tls.Client(conn, &tls.Config{ServerName: endpoint.Host, MinVersion: tls.VersionTLS12})
		if herr := tlsConn.Handshake(); herr != nil {
			_ = conn.Close()
			return nil, herr
		}
		sock = tlsConn
	}
	if err := proxyConnect(sock, endpoint, host, port); err != nil {
		_ = sock.Close()
		return nil, err
	}
	_ = sock.SetDeadline(time.Time{})
	return sock, nil
}

func (m *StageTrafficMeter) serveClient(client net.Conn) {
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
	tunnel, err = m.openTunnel(targetHost, targetPort)
	if err != nil {
		fail()
		return
	}
	label := targetHost
	record := func(_ string, upload, download int64) {
		m.recordTraffic(label, upload, download)
	}
	if isConnect {
		if _, err := client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
			return
		}
		if len(leftover) > 0 {
			if _, err := tunnel.Write(leftover); err != nil {
				return
			}
			record(label, int64(len(leftover)), 0)
		}
	} else {
		forwarded := rewritePlainHTTPRequest(head, leftover)
		if _, err := tunnel.Write(forwarded); err != nil {
			return
		}
		record(label, int64(len(forwarded)), 0)
	}
	_ = client.SetDeadline(time.Time{})
	relayBidirectional(client, tunnel, record)
}

var _ = fmt.Sprintf
