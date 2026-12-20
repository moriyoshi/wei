package e2e

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.starlark.net/starlark"

	"github.com/moriyoshi/wei/client"
)

// doHTTP performs a request and returns {status, headers, body, json}.
func doHTTP(ctx context.Context, hc *http.Client, method, url, body string, headers map[string]string) (*starlark.Dict, error) {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	hdr := starlark.NewDict(len(resp.Header))
	for k, v := range resp.Header {
		_ = hdr.SetKey(starlark.String(strings.ToLower(k)), starlark.String(strings.Join(v, ", ")))
	}
	out := dictOf("status", resp.StatusCode, "body", string(data))
	_ = out.SetKey(starlark.String("headers"), hdr)
	var js starlark.Value = starlark.None
	if len(bytes.TrimSpace(data)) > 0 && strings.Contains(resp.Header.Get("Content-Type"), "json") {
		if v, err := jsonToStarlark(data); err == nil {
			js = v
		}
	}
	_ = out.SetKey(starlark.String("json"), js)
	return out, nil
}

func headerMap(d *starlark.Dict) (map[string]string, error) {
	out := map[string]string{}
	if d == nil {
		return out, nil
	}
	for _, it := range d.Items() {
		k, ok1 := starlark.AsString(it[0])
		v, ok2 := starlark.AsString(it[1])
		if !ok1 || !ok2 {
			return nil, errors.New("headers map strings to strings")
		}
		out[k] = v
	}
	return out, nil
}

// connectionLevel reports an error from reaching the server, as opposed to
// anything the server said: only these are worth retrying.
func connectionLevel(err error) bool {
	var ne net.Error
	var op *net.OpError
	return errors.As(err, &op) || (errors.As(err, &ne) && ne.Timeout()) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || strings.Contains(err.Error(), "connection reset")
}

func netBuiltins() []builtinDef {
	return []builtinDef{
		{Name: "http", Usage: `http(method, url, body="", headers=None, timeout=30, unix="")`, CanFail: true,
			Doc: "Makes one HTTP request from the runner and returns {status, headers, body, json}. A status of 400 or more is a result, not a failure (assert on it); only not getting an answer fails. `unix` sends it over that Unix socket (the URL's host is then ignored).",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var method, url, body, unix string
				var headers *starlark.Dict
				timeout := number(30)
				if err := starlark.UnpackArgs("http", args, kwargs, "method", &method, "url", &url, "body?", &body, "headers?", &headers, "timeout?", &timeout, "unix?", &unix); err != nil {
					return nil, err
				}
				h, err := headerMap(headers)
				if err != nil {
					return nil, err
				}
				ctx, cancel := ctxTimeout(s.ctx, time.Duration(float64(timeout)*float64(time.Second)))
				defer cancel()
				return doHTTP(ctx, plainHTTP(unix), method, url, body, h)
			}},
		{Name: "http_get", Usage: `http_get(url, retries=5, timeout=10, headers=None)`, CanFail: true,
			Doc: "GET from the runner. A refused or reset connection is retried (a forwarded port may take a moment); an HTTP status never is. Returns the same dict as http().",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var url string
				var headers *starlark.Dict
				retries := 5
				timeout := number(10)
				if err := starlark.UnpackArgs("http_get", args, kwargs, "url", &url, "retries?", &retries, "timeout?", &timeout, "headers?", &headers); err != nil {
					return nil, err
				}
				h, err := headerMap(headers)
				if err != nil {
					return nil, err
				}
				var last error
				for i := 0; i <= retries; i++ {
					ctx, cancel := ctxTimeout(s.ctx, time.Duration(float64(timeout)*float64(time.Second)))
					v, err := doHTTP(ctx, plainHTTP(""), "GET", url, "", h)
					cancel()
					if err == nil {
						return v, nil
					}
					last = err
					if !connectionLevel(err) {
						break
					}
					if err := sleepCtx(s.ctx, time.Second); err != nil {
						return nil, err
					}
				}
				return nil, last
			}},
		{Name: "port_listening", Usage: "port_listening(port)",
			Doc: "Whether something accepts TCP connections on 127.0.0.1:port, on the runner's machine.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var p int
				if err := starlark.UnpackArgs("port_listening", args, kwargs, "port", &p); err != nil {
					return nil, err
				}
				c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", fmt.Sprint(p)), 2*time.Second)
				if err == nil {
					c.Close()
				}
				return starlark.Bool(err == nil), nil
			}},
		{Name: "wait_ready", Usage: "wait_ready(timeout=120)", API: true, CanFail: true,
			Doc: "Waits until the daemon answers and reports Incus ready (host.incus_ready), and returns server(). env_reset(daemon_config=...) returns as soon as the daemon answers, because a configuration that cannot work (bootstrap without btrfs) never becomes ready; use this when the scenario needs it to.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				timeout := number(120)
				if err := starlark.UnpackArgs("wait_ready", args, kwargs, "timeout?", &timeout); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				deadline := time.Now().Add(time.Duration(float64(timeout) * float64(time.Second)))
				last := ""
				for {
					v, err := ac.c.Server(s.ctx)
					switch {
					case err != nil:
						last = err.Error()
					case !v.Host.IncusReady:
						last = "Incus is not ready: " + v.Host.IncusError
					default:
						return goToStarlark(v)
					}
					if time.Now().After(deadline) {
						return nil, fmt.Errorf("not ready after %vs: %s", float64(timeout), last)
					}
					if err := sleepCtx(s.ctx, 500*time.Millisecond); err != nil {
						return nil, err
					}
				}
			}},
		{Name: "api_request", Usage: `api_request(method, path, body=None, raw_body="", headers=None, timeout=30)`, API: true, CanFail: true,
			Doc: "A raw request to the provisioning API, for checking what the contract says about requests the typed builtins would not send (malformed JSON, unknown fields, wrong methods). `path` is relative to /wei/1.0. Returns {status, headers, body, json}; `body` is encoded as JSON, `raw_body` is sent as it is.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var method, path, raw string
				var body starlark.Value = starlark.None
				var headers *starlark.Dict
				timeout := number(30)
				if err := starlark.UnpackArgs("api_request", args, kwargs, "method", &method, "path", &path, "body?", &body, "raw_body?", &raw, "headers?", &headers, "timeout?", &timeout); err != nil {
					return nil, err
				}
				h, err := headerMap(headers)
				if err != nil {
					return nil, err
				}
				if body != starlark.None {
					g, err := fromStarlark(body)
					if err != nil {
						return nil, err
					}
					b, _ := json.Marshal(g)
					raw = string(b)
				}
				if raw != "" {
					if _, ok := h["Content-Type"]; !ok {
						h["Content-Type"] = "application/json"
					}
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				ctx, cancel := ctxTimeout(s.ctx, time.Duration(float64(timeout)*float64(time.Second)))
				defer cancel()
				return doHTTP(ctx, ac.hc, method, ac.base+path, raw, h)
			}},
		{Name: "api_client", Usage: `api_client(name, address, cert=None, server_cert="")`, CanFail: true,
			Doc: "Makes another client of the provisioning API, for use with client=\"name\" on the API builtins: the HTTPS route through incusd (/os/wei/1.0) with an Incus client certificate. `address` is host:port, `cert` a dict from client_cert() (None presents none), `server_cert` the PEM of incusd's certificate, which is pinned (empty accepts any: for checking an untrusted caller is refused).",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var name, addr, serverCert string
				var cert *starlark.Dict
				if err := starlark.UnpackArgs("api_client", args, kwargs, "name", &name, "address", &addr, "cert?", &cert, "server_cert?", &serverCert); err != nil {
					return nil, err
				}
				if name == "default" || name == "" {
					return nil, errors.New("the default client is the Unix socket; give this one a name")
				}
				var cfg *tls.Config
				switch {
				case cert != nil && serverCert != "":
					c, err := client.TLSConfig([]byte(dictString(cert, "cert_pem")), []byte(dictString(cert, "key_pem")), []byte(serverCert))
					if err != nil {
						return nil, err
					}
					cfg = c
				default:
					cfg = &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}
					if cert != nil {
						pair, err := tls.X509KeyPair([]byte(dictString(cert, "cert_pem")), []byte(dictString(cert, "key_pem")))
						if err != nil {
							return nil, err
						}
						cfg.Certificates = []tls.Certificate{pair}
					}
				}
				rec := &recorder{base: &http.Transport{TLSClientConfig: cfg, DisableCompression: true}}
				hc := &http.Client{Transport: rec}
				ac := &apiClient{name: name, rec: rec, hc: hc, base: "https://" + addr + "/os/wei/1.0",
					c: client.NewHTTPS(addr, cfg, client.WithHTTPClient(hc))}
				s.mu.Lock()
				s.clients[name] = ac
				s.mu.Unlock()
				return starlark.String(name), nil
			}},
		{Name: "client_cert", Usage: "client_cert(name)", Needs: "",
			Doc: "Makes a self-signed client certificate and key (ECDSA P-384) in a temp_dir(). Returns {cert_pem, key_pem, cert_file, fingerprint}; fingerprint is the SHA-256 Incus shows. Trusting it with Incus is the scenario's business (`incus config trust add-certificate`), and so is removing the entry (on_cleanup).",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var name string
				if err := starlark.UnpackArgs("client_cert", args, kwargs, "name", &name); err != nil {
					return nil, err
				}
				key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
				if err != nil {
					return nil, err
				}
				tpl := &x509.Certificate{
					SerialNumber: big.NewInt(time.Now().UnixNano()),
					Subject:      pkix.Name{CommonName: "wei-e2e-" + name},
					NotBefore:    time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
					KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
				}
				der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
				if err != nil {
					return nil, err
				}
				kb, err := x509.MarshalECPrivateKey(key)
				if err != nil {
					return nil, err
				}
				certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
				keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb})
				dir, err := s.tmp.mkdir(tempBase(), "cert")
				if err != nil {
					return nil, err
				}
				file := filepath.Join(dir, "client.crt")
				if err := os.WriteFile(file, certPEM, 0o644); err != nil {
					return nil, err
				}
				sum := sha256.Sum256(der)
				return dictOf("cert_pem", string(certPEM), "key_pem", string(keyPEM), "cert_file", file, "fingerprint", hex.EncodeToString(sum[:])), nil
			}},
	}
}

func plainHTTP(unix string) *http.Client {
	tr := &http.Transport{DisableCompression: true}
	if unix != "" {
		tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", unix)
		}
	}
	return &http.Client{Transport: tr, Timeout: 5 * time.Minute}
}
