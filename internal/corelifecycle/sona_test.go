package corelifecycle

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"github.com/sk1fy/amocrm-pro/internal/sona"
)

func sonaTestPeer(t *testing.T, identity string) (tls.Certificate, []byte, []byte) {
	t.Helper()
	public, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	uri, err := url.Parse(identity)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: identity},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, URIs: []*url.URL{uri},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, public, key)
	if err != nil {
		t.Fatal(err)
	}
	keyBytes, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key},
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyBytes})
}

func sonaTestClient(t *testing.T, peer string, handler http.Handler) *SonaClient {
	t.Helper()
	dir := t.TempDir()
	server, ca, _ := sonaTestPeer(t, peer)
	_, crt, key := sonaTestPeer(t, wire.CoreIdentity)
	for name, content := range map[string][]byte{"tls.crt": crt, "tls.key": key, "ca.crt": ca} {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(crt) {
		t.Fatal("invalid test identity")
	}
	ts := httptest.NewUnstartedServer(handler)
	ts.TLS = &tls.Config{Certificates: []tls.Certificate{server}, MinVersion: tls.VersionTLS13, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert}
	ts.StartTLS()
	t.Cleanup(ts.Close)
	c, err := NewSonaClient(ts.URL, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func TestSonaReceiverMutualTLS(t *testing.T) {
	const origin = "https://fixture-1.amocrm.test"
	id, attempt, externalRequest := uuid.New(), uuid.New(), uuid.NewString()
	body, err := json.Marshal(sona.Event{EventID: id, AttemptID: attempt, Domain: "fixture-1.amocrm.test", AmoAccountID: "101", AmoUserID: "2", ConsentVersion: "sona-rakurs-v2", ObservedAt: time.Now().UTC(), Type: "usage", Data: json.RawMessage(`{"feature":"sona_result_viewed"}`)})
	if err != nil {
		t.Fatal(err)
	}
	cfg := sona.Config{Enabled: true, Origins: []string{origin}, CatalogVersion: "test", WidgetCodes: []string{sona.ProductCode}}
	policy, err := sona.NewPolicy(cfg)
	if err != nil {
		t.Fatal(err)
	}
	client := sonaTestClient(t, wire.PlatformIdentity, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if len(r.TLS.VerifiedChains) == 0 || r.TLS.PeerCertificates[0].URIs[0].String() != wire.CoreIdentity {
			t.Error("not Core")
		}
		for _, key := range []string{"Authorization", "Cookie", "X-Platform-Actor", "X-Admin-Actor"} {
			if r.Header.Get(key) != "" {
				t.Errorf("forwarded %s", key)
			}
		}
		if rid := r.Header.Get("X-Request-ID"); rid == externalRequest || uuid.Validate(rid) != nil {
			t.Error("missing private request ID")
		}
		switch r.URL.Path {
		case sona.InternalPath:
			ev, err := policy.ReadEvent(w, r, time.Now())
			if err != nil || ev.EventID != id || r.Header.Get("Origin") != origin {
				t.Errorf("invalid private delivery: %v", err)
			}
			w.WriteHeader(202)
			_ = json.NewEncoder(w).Encode(sona.Receipt{EventID: id, Result: "accepted"})
		case sona.StatusPath:
			if r.Method != "GET" || r.URL.RawQuery != "account_id=101" {
				t.Error("bad status target")
			}
			_, _ = w.Write([]byte(`{"last_received_at":"2026-01-01T00:00:00Z","widget_version":"1.0.7"}`))
		default:
			t.Error("unexpected route")
		}
	}))
	h, err := sona.NewReceiver(cfg, client, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, sona.PublicPath, strings.NewReader(string(body)))
	r.Header.Set("Origin", origin)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Request-ID", externalRequest)
	r.Header.Set("X-Platform-Actor", "not-trusted")
	r.Header.Set("X-Admin-Actor", "not-trusted")
	r.Header.Set("Cookie", "unrelated=value")
	r.Header.Set("Authorization", "not-trusted")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 202 || !strings.Contains(w.Body.String(), id.String()) {
		t.Fatalf("receipt status=%d", w.Code)
	}
	d, err := h.Diagnostics(t.Context(), 101)
	if err != nil || d.LastReceivedAt == nil || d.WidgetVersion == nil || *d.WidgetVersion != "1.0.7" {
		t.Fatal("invalid status")
	}
	wrong := sonaTestClient(t, "spiffe://amocrm-pro/other", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("reached wrong peer") }))
	if _, err = wrong.SonaStatus(t.Context(), 0); !errors.Is(err, sona.ErrUnavailable) {
		t.Fatal("accepted wrong peer identity")
	}
}

func TestSonaPrivateResponseMustConfirmExactEvent(t *testing.T) {
	id := uuid.New()
	for _, tt := range []struct {
		status int
		reply  string
		want   error
	}{
		{202, `{"event_id":"` + uuid.NewString() + `","result":"accepted"}`, sona.ErrUnavailable},
		{202, `{"event_id":"` + id.String() + `","result":"accepted","contact":"not public"}`, sona.ErrUnavailable},
		{202, `{"event_id":"` + id.String() + `","result":"unknown"}`, sona.ErrUnavailable},
		{202, `{"event_id":"` + id.String() + `","result":"accepted"}{}`, sona.ErrUnavailable},
		{200, `{"event_id":"` + id.String() + `","result":"accepted"}`, sona.ErrUnavailable},
		{409, `{"error":{"code":"event_conflict"}}`, sona.ErrConflict},
		{422, `{"error":{"code":"invalid_event"}}`, sona.ErrInvalidEvent},
		{500, `{"error":{"code":"private_failure"}}`, sona.ErrUnavailable},
	} {
		client := sonaTestClient(t, wire.PlatformIdentity, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(tt.status)
			_, _ = w.Write([]byte(tt.reply))
		}))
		if _, err := client.SendSona(t.Context(), "https://fixture-1.amocrm.test", id, nil); !errors.Is(err, tt.want) {
			t.Errorf("status %d returned %v, want %v", tt.status, err, tt.want)
		}
	}
}
