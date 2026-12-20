package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/tailscale/go-winio"
)

type query struct {
	ID    uint32
	Route string
}
type result struct {
	ID   uint32 `json:"id"`
	OK   bool   `json:"ok"`
	Data any    `json:"data,omitempty"`
}

var dnsRoute = regexp.MustCompile(`^/dns/query\?name=[A-Za-z0-9.-]{1,253}&type=(?:A|AAAA)$`)

const proxy = "/proxies/Zphone-Test"
const delay = proxy + "/delay?timeout=8000&expected=200-299&url="

func allowedRoute(route string) bool {
	if route == proxy || route == "/connections" || dnsRoute.MatchString(route) {
		return true
	}
	for _, target := range []string{"https://www.gstatic.com/generate_204", "https://cp.cloudflare.com/generate_204", "https://www.apple.com/library/test/success.html"} {
		if route == delay+url.QueryEscape(target) {
			return true
		}
	}
	return false
}

// The controller is SYSTEM-only. Expose read-only status, not configuration,
// generic HTTP requests, full connection lists or the core control socket.
func get(ctx context.Context, client *http.Client, route string) (any, error) {
	if !allowedRoute(route) {
		return nil, invalid
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+route, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, invalid
	}
	var data struct {
		Delay  int `json:"delay"`
		Status int
		Answer []struct {
			Type int `json:"type"`
		}
		UploadTotal   int64      `json:"uploadTotal"`
		DownloadTotal int64      `json:"downloadTotal"`
		Connections   []struct{} `json:"connections"`
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&data); err != nil {
		return nil, err
	}
	return data, nil
}

func serve(parent context.Context, c net.Conn, dir string) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer context.AfterFunc(ctx, func() { c.Close() })()
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	scan := bufio.NewScanner(c)
	scan.Buffer(nil, 1<<20)
	if !scan.Scan() {
		return
	}
	var token [24]byte
	if _, err := rand.Read(token[:]); err != nil {
		return
	}
	controller := `\\.\pipe\ZphoneVpnCore-` + hex.EncodeToString(token[:])
	cfg, err := makeConfig(scan.Bytes(), controller)
	if err != nil {
		return
	}
	c.SetReadDeadline(time.Time{})
	// The installer fixes this directory under Program Files. No client path,
	// environment, controller port or command line is used for the child.
	home := filepath.Join(dir, "service-state")
	if os.MkdirAll(home, 0700) != nil {
		return
	}
	cmd := exec.CommandContext(ctx, filepath.Join(dir, "mihomo.exe"), "-d", home, "-f", "-")
	cmd.Dir = home
	cmd.Env = []string{"SystemRoot=" + os.Getenv("SystemRoot"), "LISTEN_NAMEDPIPE_SDDL=" + systemOnly}
	cmd.Stdin = bytes.NewReader(cfg)
	if cmd.Start() != nil {
		return
	}
	stopped := make(chan struct{})
	go func() { cmd.Wait(); cancel(); close(stopped) }()
	defer func() { cancel(); <-stopped }()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		connect, stop := context.WithTimeout(ctx, 350*time.Millisecond)
		defer stop()
		return winio.DialPipeContext(connect, controller)
	}}
	client := &http.Client{Timeout: 10 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer transport.CloseIdleConnections()
	var write sync.Mutex
	slots := make(chan struct{}, 8)
	for scan.Scan() {
		if scan.Text() == `{"stop":true}` {
			return
		}
		var q query
		if len(scan.Bytes()) > 1024 || json.Unmarshal(scan.Bytes(), &q) != nil || q.ID == 0 || !allowedRoute(q.Route) {
			return
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		go func(q query) {
			defer func() { <-slots }()
			data, err := get(ctx, client, q.Route)
			write.Lock()
			defer write.Unlock()
			c.SetWriteDeadline(time.Now().Add(3 * time.Second))
			if json.NewEncoder(c).Encode(result{q.ID, err == nil, data}) != nil {
				cancel()
			}
		}(q)
	}
}
