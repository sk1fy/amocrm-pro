package sona

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
)

type mockPlatform struct {
	result string
	err    error
	calls  int
	length int
}

func (p *mockPlatform) SendSona(ctx context.Context, origin string, id uuid.UUID, raw []byte) (string, error) {
	p.calls++
	p.length = len(raw)
	if _, ok := ctx.Deadline(); !ok || origin != fixtureOrigin || id.String() != fixtureID {
		return "", errors.New("bad scope")
	}
	return p.result, p.err
}
func (p *mockPlatform) SonaStatus(context.Context, int64) (Status, error) {
	return Status{}, p.err
}
func testReceiver(t *testing.T, platform *mockPlatform) *Receiver {
	t.Helper()
	r, err := NewReceiver(fixtureConfig(), platform, nil, prometheus.NewRegistry())
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func postRequest() *http.Request {
	raw := fixtureBody("activation.started", `{"name":"Анна","phone":"+70000000000"}`)
	r := httptest.NewRequest(http.MethodPost, PublicPath, strings.NewReader(raw))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", fixtureOrigin)
	return r
}
func runHandler(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestCORS(t *testing.T) {
	platform := &mockPlatform{result: "accepted"}
	h := testReceiver(t, platform)
	for _, tt := range []struct {
		origin, method, headers string
		allowed                 bool
	}{
		{fixtureOrigin, "POST", "content-type", true},
		{fixtureOrigin, "POST", "Content-Type", true},
		{fixtureOrigin, "POST", "", false},
		{fixtureOrigin, "PUT", "content-type", false},
		{fixtureOrigin, "POST", "Content-Type, Authorization", false},
		{"null", "POST", "Content-Type", false},
		{"https://foreign.amocrm.test", "POST", "Content-Type", false},
	} {
		r := httptest.NewRequest(http.MethodOptions, PublicPath, nil)
		r.Header.Set("Origin", tt.origin)
		r.Header.Set("Access-Control-Request-Headers", tt.headers)
		r.Header.Set("Access-Control-Request-Method", tt.method)
		w := runHandler(h, r)
		if w.Body.Len() != 0 || w.Header().Get("Access-Control-Allow-Credentials") != "" || w.Header().Get("Vary") != "Origin" {
			t.Fatal("preflight leaked body or credentials")
		}
		if tt.allowed {
			if w.Code != 204 || w.Header().Get("Access-Control-Allow-Origin") != fixtureOrigin || w.Header().Get("Access-Control-Allow-Headers") != "Content-Type" || w.Header().Get("Access-Control-Allow-Methods") != "POST" {
				t.Errorf("preflight: %d %+v", w.Code, w.Header())
			}
		} else if w.Code != 403 || w.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("invalid preflight: %d %+v", w.Code, w.Header())
		}
	}
	for _, origins := range [][]string{nil, {"null"}, {"http://fixture-1.amocrm.test"}, {fixtureOrigin, fixtureOrigin}, {fixtureOrigin + ", " + fixtureOrigin}} {
		r := postRequest()
		r.Header["Origin"] = origins
		w := runHandler(h, r)
		if w.Code != 403 || w.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("bad origin accepted: %v", origins)
		}
	}
	for _, mutate := range []func(*http.Request){
		func(r *http.Request) { r.URL.RawQuery = "test=0" },
		func(r *http.Request) { r.URL.ForceQuery = true },
		func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
		func(r *http.Request) { r.Header.Set("Content-Type", "application/json; charset=cp1251") },
		func(r *http.Request) { r.Header.Add("Content-Type", "application/json") },
		func(r *http.Request) { r.Header.Set("Content-Encoding", "gzip") },
	} {
		r := postRequest()
		mutate(r)
		w := runHandler(h, r)
		if w.Code != 400 || w.Header().Get("Access-Control-Allow-Origin") != fixtureOrigin {
			t.Fatalf("invalid request = %d", w.Code)
		}
	}
	if platform.calls != 0 {
		t.Fatal("preflight or denied request reached Platform")
	}
}

func TestLimitsAndReceipt(t *testing.T) {
	platform := &mockPlatform{result: "accepted"}
	h := testReceiver(t, platform)
	for _, size := range []int{MaxBody, MaxBody + 1} {
		raw := fixtureBody("usage", `{"feature":"sona_result_viewed"}`)
		r := httptest.NewRequest(http.MethodPost, PublicPath, strings.NewReader(raw+strings.Repeat(" ", size-len(raw))))
		r.ContentLength = -1
		r.Header = postRequest().Header
		w := runHandler(h, r)
		if size == MaxBody && w.Code != 202 || size > MaxBody && w.Code != 413 {
			t.Errorf("%d bytes: %d", size, w.Code)
		}
	}
	if platform.length != MaxBody || platform.calls != 1 {
		t.Fatal("invalid size forwarded")
	}
	for _, tt := range []struct {
		result string
		err    error
		status int
		want   string
	}{
		{"accepted", nil, 202, "accepted"}, {"duplicate", nil, 202, "duplicate"}, {"stale", nil, 202, "stale"},
		{"", ErrInvalidEvent, 422, "invalid_event"}, {"", ErrConflict, 409, "event_conflict"},
		{"", ErrForbidden, 403, "forbidden"}, {"", ErrRateLimited, 429, "rate_limited"},
		{"", errors.New("private failure"), 503, "unavailable"}, {"bad", nil, 503, "unavailable"},
	} {
		platform.err, platform.result = tt.err, tt.result
		w := runHandler(h, postRequest())
		if w.Code != tt.status || w.Header().Get("Access-Control-Expose-Headers") != "Retry-After" ||
			w.Header().Get("Access-Control-Allow-Origin") != fixtureOrigin || w.Header().Get("Access-Control-Allow-Credentials") != "" {
			t.Fatalf("response=%d headers=%v", w.Code, w.Header())
		}
		if (tt.status == 429 || tt.status == 503) && w.Header().Get("Retry-After") == "" {
			t.Fatal("no retry delay")
		}
		var response map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if tt.status == 202 {
			if len(response) != 2 || response["event_id"] != fixtureID || response["result"] != tt.want {
				t.Errorf("unexpected receipt %s", w.Body.String())
			}
		} else if strings.TrimSpace(w.Body.String()) != fmt.Sprintf(`{"error":{"code":"%s"}}`, tt.want) {
			t.Errorf("unexpected error response %s", w.Body.String())
		}
	}
	diag, err := h.Diagnostics(context.Background(), 0)
	if err != nil || diag.Rejected != 7 || !diag.Enabled {
		t.Fatalf("diagnostics=%+v err=%v", diag, err)
	}
}

func TestPartialSnapshotAndWireID(t *testing.T) {
	platform := &mockPlatform{result: "accepted"}
	registry := prometheus.NewRegistry()
	h, err := NewReceiver(fixtureConfig(), platform, nil, registry)
	if err != nil {
		t.Fatal(err)
	}
	wireID := strings.ToUpper(fixtureID)
	body := strings.Replace(fixtureBody("users", `{"complete":false,"items":[]}`), fixtureID, wireID, 1)
	for _, result := range []string{"accepted", "duplicate", "stale"} {
		platform.result = result
		req := httptest.NewRequest(http.MethodPost, PublicPath, strings.NewReader(body))
		req.Header = postRequest().Header
		w := runHandler(h, req)
		if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), wireID) {
			t.Fatalf("wire ID missing from %s receipt", result)
		}
	}
	metrics, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range metrics {
		if m.GetName() == "amocrm_sona_partial_snapshots_total" {
			if len(m.Metric) != 1 || m.Metric[0].GetCounter().GetValue() != 1 {
				t.Fatalf("unexpected partial snapshot count: %v", m.Metric)
			}
			return
		}
	}
	t.Fatal("missing partial snapshot metric")
}

func TestLimitScopes(t *testing.T) {
	now := time.Now()
	r := postRequest()
	r.RemoteAddr = "192.0.2.1:51000"
	r.Header.Set("X-Real-IP", "192.0.2.66")
	r.Header.Set("X-Forwarded-For", "192.0.2.99")
	l := newLimiter(nil)
	if l.clientIP(r) != "192.0.2.1" {
		t.Fatal("trusted arbitrary headers")
	}
	l.proxies = []netip.Prefix{netip.MustParsePrefix("192.0.2.1/32")}
	if l.clientIP(r) != "192.0.2.66" {
		t.Fatal("trusted proxy lost client")
	}
	r.Header.Add("X-Real-IP", "192.0.2.67")
	if l.clientIP(r) != "192.0.2.1" {
		t.Fatal("ambiguous trusted proxy header")
	}
	for i := range 24 {
		r.RemoteAddr = fmt.Sprintf("192.0.2.%d:51000", i+2)
		if !l.allow(r, fixtureOrigin, now) {
			t.Fatal("early origin limit")
		}
	}
	if l.allow(r, fixtureOrigin, now) {
		t.Fatal("origin budget exceeded")
	}
	l = newLimiter(nil)
	for i := range 40 {
		if !l.allow(r, fmt.Sprint(i), now) {
			t.Fatal("early IP limit")
		}
	}
	if l.allow(r, "fresh", now) {
		t.Fatal("IP budget exceeded")
	}
	l = newLimiter(nil)
	for i := range 150 {
		r.RemoteAddr = fmt.Sprintf("192.0.2.%d:51000", i+2)
		if !l.allow(r, fmt.Sprint(i), now) {
			t.Fatal("early global limit")
		}
	}
	if l.allow(r, "fresh", now) {
		t.Fatal("global budget exceeded")
	}
	if !l.allow(r, "fresh", now.Add(time.Minute)) || len(l.entries) != 2 {
		t.Fatal("buckets did not expire")
	}
}

func TestDisabledAndBusy(t *testing.T) {
	h, err := NewReceiver(Config{}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if w := runHandler(h, postRequest()); w.Code != 403 {
		t.Error("disabled receiver accepted event")
	}
	if _, err := NewReceiver(fixtureConfig(), nil, nil, nil); err == nil {
		t.Error("enabled without mTLS client")
	}
	platform := &mockPlatform{result: "accepted"}
	h = testReceiver(t, platform)
	h.inflight = make(chan struct{})
	w := runHandler(h, postRequest())
	if w.Code != 429 || w.Header().Get("Retry-After") == "" || platform.calls != 0 {
		t.Fatal("capacity limit failed")
	}
}
