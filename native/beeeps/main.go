package main

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
)

const alpn = "beeeps/1"
const echoALPN = "beeeps/1-echo"
const reflexALPN = "beeeps/1-reflex"

func supported(name string) bool { return name == alpn || name == echoALPN || name == reflexALPN }

type profile struct {
	Role, Addr, CA, Cert, Key, Group string
	Allowed, Exits                   []string
	Rounds                           int
	ServerName, Listen, Password     string
	TCP, UDP                         []string
	Benchmark                        bool
	VoiceQA                          bool
}

func (p profile) secure() (*tls.Config, error) {
	pair, err := tls.X509KeyPair([]byte(p.Cert), []byte(p.Key))
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(p.CA)) {
		return nil, errors.New("invalid CA")
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13,
		Certificates: []tls.Certificate{pair}, NextProtos: []string{reflexALPN, echoALPN, alpn}, SessionTicketsDisabled: true}
	switch p.Role {
	case "server":
		if len(p.Allowed) == 0 {
			return nil, errors.New("no test peers")
		}
		cfg.ClientAuth = tls.RequireAndVerifyClientCert
		cfg.ClientCAs = roots
		cfg.CurvePreferences = []tls.CurveID{tls.X25519MLKEM768}
		if p.Benchmark {
			cfg.CurvePreferences = append(cfg.CurvePreferences, tls.X25519)
		}
		cfg.VerifyConnection = func(c tls.ConnectionState) error {
			if len(c.VerifiedChains) == 0 || !supported(c.NegotiatedProtocol) {
				return errors.New("unverified peer")
			}
			sum := sha256.Sum256(c.PeerCertificates[0].Raw)
			for _, v := range p.Allowed {
				if v == hex.EncodeToString(sum[:]) {
					return nil
				}
			}
			return errors.New("unknown peer")
		}
	case "client", "probe", "denied":
		cfg.RootCAs = roots
		cfg.ServerName = p.ServerName
		if cfg.ServerName == "" {
			return nil, errors.New("missing server name")
		}
		switch p.Group {
		case "", "hybrid":
			cfg.CurvePreferences = []tls.CurveID{tls.X25519MLKEM768}
		case "classic":
			if !p.Benchmark || p.Role == "client" {
				return nil, errors.New("control only")
			}
			cfg.CurvePreferences = []tls.CurveID{tls.X25519}
		default:
			return nil, errors.New("bad group")
		}
	default:
		return nil, errors.New("bad role")
	}
	return cfg, nil
}

func main() {
	if len(os.Args) != 2 {
		os.Exit(2)
	}
	var p profile
	var input io.Reader = os.Stdin
	if os.Args[1] != "-" {
		f, err := os.Open(os.Args[1])
		if err != nil {
			os.Exit(2)
		}
		defer f.Close()
		input = f
	}
	dec := json.NewDecoder(io.LimitReader(input, 65536))
	dec.DisallowUnknownFields()
	if dec.Decode(&p) != nil {
		os.Exit(2)
	}
	if p.Role != "client" {
		runLab(p)
		return
	}
	cfg, err := p.secure()
	if err != nil {
		os.Exit(2)
	}
	if proxy(p, cfg) != nil {
		os.Exit(4)
	}
}
