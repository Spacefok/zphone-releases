package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/tailscale/go-winio"
	"golang.org/x/sys/windows"
)

const sample = `{"port":38008,"proxy":{"type":"socks5","name":"Zphone-Test","server":"127.0.0.1","port":32219,"udp":false},"rules":["NETWORK,udp,REJECT","MATCH,Zphone-Test"]}`

func TestPolicy(t *testing.T) {
	for _, s := range []string{"external-controller", "tun", "hosts", "providers", "executable", "arguments", "dns"} {
		if _, err := makeConfig([]byte(`{"`+s+`":"test",`+sample[1:]), "ctl"); err == nil {
			t.Fatal(s)
		}
	}
	for _, s := range []string{`"type":"unknown"`, `"type":"socks5","extra":"path"`, `"type":"socks5","quic":{}`} {
		if _, err := makeConfig(bytes.ReplaceAll([]byte(sample), []byte(`"type":"socks5"`), []byte(s)), "ctl"); err == nil {
			t.Fatal(s)
		}
	}
	for _, r := range []string{"/configs", "/restart", "/connections?x=3", delay + url.QueryEscape("http://localhost/"), "/dns/query?name=example.com&type=A&session=1"} {
		if allowedRoute(r) {
			t.Fatal(r)
		}
	}
	for _, r := range []string{"/connections", proxy, delay + url.QueryEscape("https://www.gstatic.com/generate_204"), "/dns/query?name=example.com&type=AAAA", "/dns/query?name=example.com&type=A"} {
		if !allowedRoute(r) {
			t.Fatal(r)
		}
	}
	if _, err := installedPath(); err == nil {
		t.Fatal("uninstalled test path accepted")
	}
}

// Compare the privileged projection with the existing client using only synthetic inputs.
func TestProtocolConfigs(t *testing.T) {
	js := `
 import {coreConfig,PROTOCOLS} from './shared/profiles.mjs';
 import {serviceOptions} from './desktop/service-client.mjs';
 const key=Buffer.alloc(32,7).toString('base64');
 for (const protocol of PROTOCOLS)for(const mode of ['include','exclude','all']){
  const profile={protocol,server:'192.0.2.10',port:2443,username:'test',password:'fake-password',sni:'example.com',ip:'10.0.0.2',privateKey:key,publicKey:key,presharedKey:key,mtu:1300,awg:{version:3,'header-protection-key':key,jc:3,h1:'10-15'}};
  const split=mode==='all'?{mode,apps:[]}:{mode,apps:[{id:'C:\\Example (64)\\app.exe',name:'app'}],domains:['*.example.com'],networks:['10.0.0.0/8']};
  const config=coreConfig(profile,{port:31888,apiPort:31889,secret:'x'.repeat(48),mode:'vpn',split,beeeps:{port:31900,password:'x'.repeat(32)},naivePort:31901});
  const options=serviceOptions(config);
  delete config.secret;delete config['external-controller'];
  config['external-controller-pipe']='\\\\.\\pipe\\unit';
  console.log(JSON.stringify({protocol,mode,config,options}));
 }`
	gen := exec.Command("node", "--input-type=module", "-e", js)
	gen.Dir = "../.."
	rows, err := gen.CombinedOutput()
	if err != nil {
		t.Fatalf("fixtures: %s", rows)
	}
	count := 0
	scan := bufio.NewScanner(bytes.NewReader(rows))
	for scan.Scan() {
		var pair struct {
			Protocol, Mode  string
			Config, Options json.RawMessage
		}
		if err = json.Unmarshal(scan.Bytes(), &pair); err != nil {
			t.Fatal(err)
		}
		cfg, err := makeConfig(pair.Options, `\\.\pipe\unit`)
		if err != nil {
			t.Fatal(pair.Protocol, pair.Mode, err)
		}
		var expected, actual any
		json.Unmarshal(pair.Config, &expected)
		json.Unmarshal(cfg, &actual)
		a, _ := json.Marshal(expected)
		b, _ := json.Marshal(actual)
		if !bytes.Equal(a, b) {
			t.Fatalf("projection mismatch: %s %s", pair.Protocol, pair.Mode)
		}
		core := exec.Command("../../runtime/windows/mihomo.exe", "-t", "-d", t.TempDir(), "-f", "-")
		core.Stdin = bytes.NewReader(cfg)
		if out, err := core.CombinedOutput(); err != nil {
			t.Fatalf("%s %s %s", pair.Protocol, pair.Mode, out)
		}
		count++
	}
	if count != 18 {
		t.Fatal(count)
	}
}

func TestLocalControllerWithoutTunnel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	name := fmt.Sprintf(`\\.\pipe\ZphoneCoreTest-%d`, os.Getpid())
	cfg, err := makeConfig([]byte(sample), name)
	if err != nil {
		t.Fatal(err)
	}
	var input map[string]any
	if err = json.Unmarshal(cfg, &input); err != nil {
		t.Fatal(err)
	}
	delete(input, "tun")
	delete(input, "dns")
	delete(input, "mixed-port")
	cfg, err = json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	core := exec.CommandContext(ctx, "../../runtime/windows/mihomo.exe", "-d", t.TempDir(), "-f", "-")
	core.Stdin = bytes.NewReader(cfg)
	core.Env = []string{"SystemRoot=" + os.Getenv("SystemRoot"), "LISTEN_NAMEDPIPE_SDDL=D:P(A;;GA;;;" + user.User.Sid.String() + ")"}
	if err = core.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); core.Wait() }()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return winio.DialPipeContext(ctx, name)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: time.Second}
	for i := 0; i < 30; i++ {
		if _, err = get(ctx, client, proxy); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err = get(ctx, client, "/connections"); err != nil {
		t.Fatal(err)
	}
}

func TestPipe(t *testing.T) {
	name := fmt.Sprintf(`\\.\pipe\ZphoneUnit-%d`, os.Getpid())
	// This test listener is the logged-in user, not the Windows service.
	// Grant its owner FILE_CREATE_PIPE_INSTANCE for Accept on this test pipe only.
	ln, err := winio.ListenPipe(name, &winio.PipeConfig{SecurityDescriptor: acl + "(A;;0x4;;;OW)"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	got := make(chan bool, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			t.Log(err)
			got <- false
			return
		}
		defer c.Close()
		var pid uint32
		ok := windows.GetNamedPipeClientProcessId(pipeHandle(c), &pid) == nil && pid == uint32(os.Getpid())
		got <- ok
		io.Copy(io.Discard, c)
	}()
	c, err := winio.DialPipeAccessImpLevel(ctx, name, clientAccess, winio.PipeImpLevelIdentification)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if authenticServer(c) {
		t.Fatal("non-service accepted")
	}
	if !<-got {
		t.Fatal("peer PID not found")
	}
}

// A stand-in reads stdin, creates a ready marker and waits. It cannot start a TUN.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "mihomo.exe" && os.Getenv("LISTEN_NAMEDPIPE_SDDL") == systemOnly {
		io.Copy(io.Discard, os.Stdin)
		os.WriteFile("ready", []byte("ok"), 0600)
		time.Sleep(15 * time.Second)
		os.Exit(1)
	}
	os.Exit(m.Run())
}
func TestShutdown(t *testing.T) {
	dir := t.TempDir()
	exe, _ := os.Executable()
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "mihomo.exe"), data, 0700); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"stop", "disconnect", "shutdown"} {
		ctx, cancel := context.WithCancel(context.Background())
		a, b := net.Pipe()
		done := make(chan struct{})
		go func() { serve(ctx, a, dir); a.Close(); close(done) }()
		fmt.Fprintln(b, sample)
		ready := filepath.Join(dir, "service-state", "ready")
		for i := 0; i < 100; i++ {
			if _, err = os.Stat(ready); err == nil {
				break
			}
			time.Sleep(30 * time.Millisecond)
		}
		if err = os.Remove(ready); err != nil {
			cancel()
			t.Fatal("stand-in did not start", err)
		}
		switch action {
		case "stop":
			fmt.Fprintln(b, `{"stop":true}`)
		case "disconnect":
			b.Close()
		case "shutdown":
			cancel()
		}
		select {
		case <-done:
		case <-time.After(4 * time.Second):
			cancel()
			t.Fatal(action, "did not reap child")
		}
		cancel()
		b.Close()
	}
}
