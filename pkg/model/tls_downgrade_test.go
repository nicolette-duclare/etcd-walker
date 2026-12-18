package model

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// plainRecorder is a plain-HTTP server that records every request it gets —
// standing in for whatever answers cleartext on the port the user pointed a
// TLS session at.
type plainRecorder struct {
	mu   sync.Mutex
	reqs []*http.Request
}

func (p *plainRecorder) seen() []*http.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]*http.Request(nil), p.reqs...)
}

func newPlainRecorder(t *testing.T) (*plainRecorder, string, string) {
	t.Helper()
	rec := &plainRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.mu.Lock()
		rec.reqs = append(rec.reqs, r.Clone(r.Context()))
		rec.mu.Unlock()
		// Answer like a v2 etcd would, so a downgraded client would have
		// happily connected.
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Etcd-Cluster-Id", "1")
		w.Header().Set("X-Etcd-Index", "1")
		_, _ = w.Write([]byte(`{"action":"get","node":{"dir":true,"nodes":[]}}`))
	}))
	t.Cleanup(srv.Close)
	host, port, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	return rec, host, port
}

// Review finding: with TLS on and the default protocol "auto", a failed v3
// (TLS) probe fell back to the v2 backend, which only speaks plain HTTP — so
// the session silently downgraded to cleartext and sent the basic-auth
// credentials unencrypted to the endpoint TLS was supposed to protect.
func TestAutoWithTLSNeverFallsBackToPlaintextV2(t *testing.T) {
	rec, host, port := newPlainRecorder(t)
	_, err := NewModel(Options{
		Host: host, Port: port, Protocol: "auto",
		Username: "root", Password: "s3cret",
		TLSEnabled: true, TLSSkipVerify: true, TimeoutSeconds: 1,
	})
	if err == nil {
		t.Fatal("NewModel connected: a TLS session must not succeed over plaintext v2")
	}
	if !strings.Contains(err.Error(), "TLS") {
		t.Errorf("error does not explain the TLS refusal: %v", err)
	}
	for _, r := range rec.seen() {
		if _, _, ok := r.BasicAuth(); ok {
			t.Fatalf("credentials were sent in cleartext: %s %s", r.Method, r.URL)
		}
		if strings.HasPrefix(r.URL.Path, "/v2/") {
			t.Fatalf("plaintext v2 request sent with TLS enabled: %s %s", r.Method, r.URL)
		}
	}
}

// Explicit v2 with TLS requested is a contradiction: refuse it up front
// instead of quietly connecting in cleartext.
func TestV2WithTLSIsRefusedWithoutDialing(t *testing.T) {
	rec, host, port := newPlainRecorder(t)
	for _, proto := range []string{"v2", "V2", ""} {
		_, err := NewModel(Options{
			Host: host, Port: port, Protocol: proto,
			Username: "root", Password: "s3cret",
			TLSEnabled: true, TimeoutSeconds: 1,
		})
		if err == nil || !strings.Contains(err.Error(), "TLS is v3 only") {
			t.Errorf("protocol %q with TLS: err = %v, want a TLS-is-v3-only refusal", proto, err)
		}
	}
	if n := len(rec.seen()); n != 0 {
		t.Errorf("%d requests reached the server; the refusal must come before any dial", n)
	}
}

// The guard must not change plain (non-TLS) v2 sessions.
func TestV2WithoutTLSStillConnects(t *testing.T) {
	rec, host, port := newPlainRecorder(t)
	m, err := NewModel(Options{Host: host, Port: port, Protocol: "v2", TimeoutSeconds: 1})
	if err != nil {
		t.Fatalf("plain v2 refused: %v", err)
	}
	if m.ProtocolVersion() != "v2" {
		t.Errorf("protocol = %s", m.ProtocolVersion())
	}
	if len(rec.seen()) == 0 {
		t.Error("no request reached the v2 server")
	}
}

// Half a client keypair is a configuration error, reported as such before any
// dial, instead of silently connecting without a client certificate.
func TestHalfClientKeypairIsRejected(t *testing.T) {
	for _, o := range []Options{
		{TLSEnabled: true, TLSCertFile: "/x/client.crt"},
		{TLSEnabled: true, TLSKeyFile: "/x/client.key"},
	} {
		o.Host, o.Port, o.Protocol = "127.0.0.1", "1", "v3"
		_, err := newV3Backend(o)
		if err == nil || !strings.Contains(err.Error(), "both a client certificate and its key") {
			t.Errorf("cert=%q key=%q: err = %v", o.TLSCertFile, o.TLSKeyFile, err)
		}
	}
}
