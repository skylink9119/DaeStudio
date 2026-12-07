package prober

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"daed-next/internal/model"
)

var (
	cgnatPrefix      = netip.MustParsePrefix("100.64.0.0/10")
	nat64Prefix      = netip.MustParsePrefix("64:ff9b::/96")
	sixToFourPrefix  = netip.MustParsePrefix("2002::/16")
	teredoPrefix     = netip.MustParsePrefix("2001::/32")
	reservedV4Prefix = netip.MustParsePrefix("240.0.0.0/4")
	benchV4Prefix    = netip.MustParsePrefix("198.18.0.0/15")
	ietfProtoPrefix  = netip.MustParsePrefix("192.0.0.0/24")
	testNet1Prefix   = netip.MustParsePrefix("192.0.2.0/24")
	testNet2Prefix   = netip.MustParsePrefix("198.51.100.0/24")
	testNet3Prefix   = netip.MustParsePrefix("203.0.113.0/24")
	docIPv6Prefix    = netip.MustParsePrefix("2001:db8::/32")
)

func isDisallowedProbeAddr(addr netip.Addr, allowReserved bool) bool {
	addr = addr.Unmap()
	if !addr.IsValid() ||
		addr.IsLoopback() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() {
		return true
	}
	// Manually added nodes are user-supplied and must be probeable even when they
	// live in private or CGNAT space (e.g. Tailscale 100.64.0.0/10 entries).
	if allowReserved {
		return false
	}
	return addr.IsPrivate() ||
		cgnatPrefix.Contains(addr) ||
		nat64Prefix.Contains(addr) ||
		sixToFourPrefix.Contains(addr) ||
		teredoPrefix.Contains(addr) ||
		reservedV4Prefix.Contains(addr) ||
		benchV4Prefix.Contains(addr) ||
		ietfProtoPrefix.Contains(addr) ||
		testNet1Prefix.Contains(addr) ||
		testNet2Prefix.Contains(addr) ||
		testNet3Prefix.Contains(addr) ||
		docIPv6Prefix.Contains(addr)
}

// isLocalProbeAddress reports whether the probe target is on a local/private
// network (RFC1918, ULA, CGNAT or link-local). Latency to such targets can be
// legitimately below the 2ms transparent-proxy heuristic, so they must not be
// flagged as "suspect".
func isLocalProbeAddress(addr netip.Addr) bool {
	addr = addr.Unmap()
	return addr.IsPrivate() || addr.IsLinkLocalUnicast() || cgnatPrefix.Contains(addr)
}

func resolvePublicProbeIPs(ctx context.Context, rawHost string, allowReserved bool) ([]netip.Addr, error) {
	host := strings.Trim(strings.TrimSpace(rawHost), "[]")
	if idx := strings.IndexByte(host, '%'); idx >= 0 {
		host = host[:idx]
	}
	if host == "" || strings.EqualFold(host, "localhost") {
		return nil, fmt.Errorf("禁止探测本机或无效地址")
	}
	var addrs []netip.Addr
	if literal, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{literal}
	} else {
		lookupCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		var err error
		addrs, err = net.DefaultResolver.LookupNetIP(lookupCtx, "ip", host)
		cancel()
		if err != nil || len(addrs) == 0 {
			return nil, fmt.Errorf("域名解析失败: %v", err)
		}
	}
	var v4, v6 []netip.Addr
	for _, ip := range addrs {
		u := ip.Unmap()
		if isDisallowedProbeAddr(u, allowReserved) {
			return nil, fmt.Errorf("禁止探测内网或保留地址")
		}
		if u.Is4() {
			v4 = append(v4, u)
		} else {
			v6 = append(v6, u)
		}
	}
	return append(v4, v6...), nil
}

func entryTLS(n model.Node) (bool, string) {
	u, _ := url.Parse(n.URI)
	var q url.Values
	if u != nil {
		q = u.Query()
	}
	sni := q.Get("sni")
	if sni == "" {
		sni = q.Get("servername")
	}
	if sni == "" {
		sni = q.Get("peer")
	}
	if n.Protocol == "vmess" {
		payload := strings.TrimPrefix(n.URI, "vmess://")
		if idx := strings.IndexByte(payload, '#'); idx >= 0 {
			payload = payload[:idx]
		}
		for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
			data, e := enc.DecodeString(strings.TrimRight(payload, "="))
			var spec struct{ TLS, SNI, Host string }
			if e == nil && json.Unmarshal(data, &spec) == nil {
				if spec.SNI != "" {
					sni = spec.SNI
				} else {
					sni = spec.Host
				}
				tlsLow := strings.ToLower(strings.TrimSpace(spec.TLS))
				return tlsLow == "tls" || tlsLow == "reality" || tlsLow == "1" || tlsLow == "true", sni
			}
		}
	}
	secure := strings.ToLower(strings.TrimSpace(q.Get("security")))
	proto := strings.ToLower(strings.TrimSpace(n.Protocol))
	return secure == "tls" || secure == "reality" || secure == "xtls" ||
		strings.EqualFold(q.Get("tls"), "1") || strings.EqualFold(q.Get("tls"), "true") ||
		proto == "https" || proto == "trojan" || proto == "anytls" || proto == "naive+https" ||
		(secure == "" && n.Port == 443 && proto == "vless"), sni
}

func recordLatency(r Result, d time.Duration, local bool) Result {
	if !local && d < 2*time.Millisecond {
		r.Status = "suspect"
		r.Error = "公网耗时低于 2 ms，疑似透明代理拦截"
		return r
	}
	ms := int(d.Milliseconds())
	r.Status = "ok"
	r.Alive = true
	r.LatencyMs = ms
	return r
}

func probeQUICUDP(ctx context.Context, ip netip.Addr, port int, timeout time.Duration, dialer *net.Dialer) (time.Duration, error) {
	target := net.JoinHostPort(ip.String(), strconv.Itoa(port))
	conn, err := dialer.DialContext(ctx, "udp", target)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))

	pkt := make([]byte, 1200)
	pkt[0] = 0xc0
	pkt[1], pkt[2], pkt[3], pkt[4] = 0x0a, 0x0a, 0x0a, 0x0a
	pkt[5] = 8
	_, _ = rand.Read(pkt[6:14])
	pkt[14] = 8
	_, _ = rand.Read(pkt[15:23])

	t0 := time.Now()
	if _, err := conn.Write(pkt); err != nil {
		return 0, err
	}
	buf := make([]byte, 1500)
	n, err := conn.Read(buf)
	elapsed := time.Since(t0)
	if err != nil || n == 0 {
		return 0, fmt.Errorf("UDP/QUIC 无响应或超时: %v", err)
	}
	// A QUIC Version Negotiation response swaps the client source/destination
	// connection IDs and lists one or more supported four-byte versions.
	if n < 27 || (n-23)%4 != 0 || buf[0]&0x80 == 0 || !bytes.Equal(buf[1:5], []byte{0, 0, 0, 0}) ||
		buf[5] != 8 || !bytes.Equal(buf[6:14], pkt[15:23]) || buf[14] != 8 || !bytes.Equal(buf[15:23], pkt[6:14]) {
		return 0, fmt.Errorf("未收到匹配的 QUIC 版本协商响应")
	}
	return elapsed, nil
}

func probeEntry(parent context.Context, n model.Node, timeout time.Duration, mark int) Result {
	r := Result{ID: n.ID, CheckedAt: time.Now().Format(time.RFC3339), Method: "tcp", Status: "error"}
	if strings.TrimSpace(n.Address) == "" || n.Port <= 0 || n.Port > 65535 {
		r.Error = "无效节点地址或端口"
		return r
	}
	if timeout <= 0 {
		timeout = 3500 * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	// Manual nodes are explicit user input, so reserved/CGNAT entries (Tailscale,
	// private proxies) must stay probeable. Subscription nodes remain restricted.
	ips, err := resolvePublicProbeIPs(ctx, n.Address, strings.TrimSpace(n.SubID) == "")
	if err != nil {
		r.Error = err.Error()
		return r
	}
	return probeResolved(ctx, n, ips, &net.Dialer{Control: markControl(mark)}, r)
}

func probeResolved(ctx context.Context, n model.Node, ips []netip.Addr, dialer *net.Dialer, base Result) Result {
	deadline, _ := ctx.Deadline()
	result := base
	for i, ip := range ips {
		if ctx.Err() != nil {
			result.Error = ctx.Err().Error()
			break
		}
		budget := time.Until(deadline) / time.Duration(len(ips)-i)
		attempt, cancel := context.WithTimeout(ctx, budget)
		result = probeAddress(attempt, n, ip, budget, dialer, base)
		cancel()
		if result.Status != "error" {
			break
		}
	}
	return result
}

func remoteTLSAlert(err error) bool {
	var alert tls.AlertError
	var op *net.OpError
	// TCP TLS wraps the private tls.alert in a remote net.OpError.
	if errors.As(err, &op) {
		return op.Op == "remote error" && strings.HasPrefix(op.Err.Error(), "tls:")
	}
	return errors.As(err, &alert)
}

func probeAddress(ctx context.Context, n model.Node, ip netip.Addr, timeout time.Duration, dialer *net.Dialer, r Result) Result {

	switch strings.ToLower(strings.TrimSpace(n.Protocol)) {
	case "hysteria", "hysteria2", "hy2", "tuic", "juicity":
		r.Method = "quic"
		d, qErr := probeQUICUDP(ctx, ip, n.Port, timeout, dialer)
		if qErr != nil {
			r.Error = qErr.Error()
			return r
		}
		return recordLatency(r, d, isLocalProbeAddress(ip))
	}

	useTLS, sni := entryTLS(n)
	if useTLS {
		r.Method = "tls"
	}
	start := time.Now()
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), strconv.Itoa(n.Port)))
	if err != nil {
		r.Error = err.Error()
		return r
	}
	defer conn.Close()
	if useTLS {
		if sni == "" {
			sni = strings.Trim(n.Address, "[]")
		}
		if net.ParseIP(sni) != nil {
			sni = ""
		}
		c := tls.Client(conn, &tls.Config{
			ServerName:         sni,
			InsecureSkipVerify: true,
			NextProtos:         []string{"h2", "http/1.1"},
		})
		tlsStart := time.Now()
		if err = c.HandshakeContext(ctx); err != nil {
			if remoteTLSAlert(err) {
				r = recordLatency(r, time.Since(tlsStart), isLocalProbeAddress(ip))
				if r.Alive {
					r.Method = "tls-alert"
				}
				return r
			}
			r.Error = fmt.Sprintf("TLS 握手失败：%v", err)
			return r
		}
		return recordLatency(r, time.Since(tlsStart), isLocalProbeAddress(ip))
	}
	return recordLatency(r, time.Since(start), isLocalProbeAddress(ip))
}
