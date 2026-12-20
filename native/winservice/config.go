package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/netip"
	"regexp"
	"strings"
)

// The user process supplies only a single endpoint and bounded routing options.
// Never load a client's configuration file, provider, plugin or controller URL.
type options struct {
	Port                       int
	IPv6, PinDNS, Split, Sniff bool
	Exclude, Rules             []string
	Proxy                      map[string]any
}

var invalid = errors.New("invalid tunnel request")
var host = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]{0,252}$`)
var process = regexp.MustCompile(`(?i)^[a-z]:\\[^,\x00-\x1f<>|?*"]+\.exe$`)
var awgRange = regexp.MustCompile(`^[0-9]{1,10}(-[0-9]{1,10})?$`)
var key = regexp.MustCompile(`^[a-zA-Z0-9+/]{43}=$`)
var digest = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
var prefix = regexp.MustCompile(`^([a-fA-F0-9]{2}){1,16}$`)

func number(v any, lo, hi int) bool {
	n, ok := v.(float64)
	return ok && n >= float64(lo) && n <= float64(hi) && float64(int(n)) == n
}
func validAWG(v any) bool {
	m, ok := v.(map[string]any)
	if !ok || m["version"] != float64(3) || m["header-protection-key"] == nil {
		return false
	}
	for k, x := range m {
		s, _ := x.(string)
		switch k {
		case "version":
		case "header-protection-key":
			if !key.MatchString(s) {
				return false
			}
		case "jc":
			if !number(x, 0, 128) {
				return false
			}
		case "jmin", "jmax", "s1", "s2", "s3", "s4":
			if !number(x, 0, 1400) {
				return false
			}
		case "h1", "h2", "h3", "h4", "content-padding-addition", "rekey-after-time", "rekey-timeout", "reject-after-time", "keepalive-timeout", "max-handshake-attempts":
			if !awgRange.MatchString(s) {
				return false
			}
		case "random-trailers", "disable-cookies":
			if _, ok := x.(bool); !ok {
				return false
			}
		default:
			return false
		}
	}
	return true
}
func validProxy(p map[string]any) bool {
	server, _ := p["server"].(string)
	if !host.MatchString(server) || !number(p["port"], 1, 65535) || p["name"] != "Zphone-Test" {
		return false
	}
	switch p["type"] {
	case "socks5":
		if server != "127.0.0.1" || !number(p["port"], 1024, 65535) {
			return false
		}
	case "trusttunnel", "mieru", "hysteria2", "wireguard":
	default:
		return false
	}
	for k, v := range p {
		s, _ := v.(string)
		switch k {
		case "type", "name", "server", "port":
		case "sni":
			if !host.MatchString(s) {
				return false
			}
		case "username", "password", "obfs-password":
			if len(s) < 1 || len(s) > 2048 || strings.ContainsRune(s, 0) {
				return false
			}
		case "udp", "quic", "skip-cert-verify":
			if _, ok := v.(bool); !ok {
				return false
			}
		case "fingerprint":
			if !digest.MatchString(s) {
				return false
			}
		case "client-random-prefix":
			if !prefix.MatchString(s) {
				return false
			}
		case "transport":
			if s != "TCP" {
				return false
			}
		case "multiplexing":
			if s != "MULTIPLEXING_LOW" {
				return false
			}
		case "handshake-mode":
			if s != "HANDSHAKE_STANDARD" {
				return false
			}
		case "obfs":
			if s != "salamander" && s != "gecko" {
				return false
			}
		case "ip":
			ip, err := netip.ParseAddr(s)
			if err != nil || !ip.Is4() {
				return false
			}
		case "private-key", "public-key", "pre-shared-key":
			if !key.MatchString(s) {
				return false
			}
		case "allowed-ips":
			a, ok := v.([]any)
			if !ok || len(a) != 1 || a[0] != "0.0.0.0/0" {
				return false
			}
		case "persistent-keepalive":
			if !number(v, 25, 25) {
				return false
			}
		case "mtu":
			if !number(v, 576, 1400) {
				return false
			}
		case "amnezia-wg-option":
			if !validAWG(v) {
				return false
			}
		default:
			return false
		}
	}
	return p["skip-cert-verify"] != true || p["fingerprint"] != nil
}
func validRule(r string) bool {
	if len(r) > 4280 {
		return false
	}
	switch r {
	case "MATCH,Zphone-Test", "MATCH,DIRECT", "PROCESS-PATH-REGEX,^$,REJECT", "IP-CIDR6,::/0,REJECT,no-resolve", "NETWORK,udp,REJECT":
		return true
	}
	if p, ok := strings.CutPrefix(r, "AND,((PROCESS-PATH,"); ok {
		path, end := strings.CutSuffix(p, "),(IP-CIDR6,::/0,no-resolve)),REJECT")
		return end && process.MatchString(path)
	}
	fields := strings.Split(r, ",")
	if len(fields) == 3 {
		switch fields[0] {
		case "DOMAIN", "DOMAIN-SUFFIX":
			return fields[2] == "DIRECT" && host.MatchString(fields[1])
		case "PROCESS-PATH":
			return process.MatchString(fields[1]) && (fields[2] == "DIRECT" || fields[2] == "Zphone-Test" || fields[2] == "REJECT")
		}
	}
	if len(fields) == 4 && fields[2] == "DIRECT" && fields[3] == "no-resolve" {
		ip, err := netip.ParsePrefix(fields[1])
		return err == nil && ((ip.Addr().Is4() && fields[0] == "IP-CIDR") || (ip.Addr().Is6() && fields[0] == "IP-CIDR6"))
	}
	return false
}
func makeConfig(data []byte, controller string) ([]byte, error) {
	var o options
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if !json.Valid(data) || d.Decode(&o) != nil || o.Port < 1024 || o.Port > 65535 || !validProxy(o.Proxy) || len(o.Rules) == 0 || len(o.Rules) > 1200 || len(o.Exclude) > 512 {
		return nil, invalid
	}
	for _, r := range o.Rules {
		if !validRule(r) {
			return nil, invalid
		}
	}
	for _, r := range o.Exclude {
		if _, err := netip.ParsePrefix(r); err != nil {
			return nil, invalid
		}
	}
	dns1 := "https://1.1.1.1/dns-query"
	suffix := ""
	if o.PinDNS {
		suffix = "#Zphone-Test"
	}
	find := "off"
	if o.Split {
		find = "strict"
	}
	tun := map[string]any{"enable": true, "device": "ZphoneTest", "stack": "gvisor", "auto-route": true, "strict-route": true, "auto-detect-interface": true, "dns-hijack": []string{"any:53"}, "mtu": 1400}
	if len(o.Exclude) > 0 {
		tun["route-exclude-address"] = o.Exclude
	}
	cfg := map[string]any{
		"mixed-port": o.Port, "bind-address": "127.0.0.1", "allow-lan": false, "external-controller-pipe": controller,
		"mode": "rule", "log-level": "silent", "ipv6": true, "find-process-mode": find, "profile": map[string]bool{"store-selected": false, "store-fake-ip": false},
		"dns": map[string]any{"enable": true, "ipv6": o.IPv6, "respect-rules": true, "enhanced-mode": "redir-host", "nameserver": []string{dns1 + suffix, "https://1.0.0.1/dns-query" + suffix}, "proxy-server-nameserver": []string{dns1}},
		"tun": tun, "proxies": []any{o.Proxy}, "rules": o.Rules,
	}
	if o.Sniff {
		cfg["sniffer"] = map[string]any{"enable": true, "override-destination": false, "force-dns-mapping": true, "sniff": map[string]any{"HTTP": map[string]any{"ports": []int{80, 8080}}, "TLS": map[string]any{"ports": []int{443, 8443}}, "QUIC": map[string]any{"ports": []int{443}}}}
	}
	return json.Marshal(cfg)
}
