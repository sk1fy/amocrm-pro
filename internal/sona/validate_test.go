package sona

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

const (
	fixtureOrigin = "https://fixture-1.amocrm.test"
	fixtureID     = "9e8cbfd3-6bf5-4c52-be4a-ee3c7bbb52d2"
	attemptID     = "91d089b8-4a98-41f8-b4ef-4926ca954def"
)

func fixtureConfig() Config {
	return Config{Enabled: true, Origins: []string{fixtureOrigin}, CatalogVersion: "demo-2026-12-22", WidgetCodes: []string{ProductCode, "demo_public_notes", "demo_public_filters"}}
}

func fixturePolicy(t *testing.T) *Policy {
	t.Helper()
	p, err := NewPolicy(fixtureConfig())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestConfiguration(t *testing.T) {
	env := map[string]string{}
	getenv := func(s string) string { return env[s] }
	load := func() (*Policy, error) {
		c, err := LoadConfig(getenv)
		if err != nil {
			return nil, err
		}
		return NewPolicy(c)
	}
	p, err := load()
	if err != nil || p.AllowsOrigin(fixtureOrigin) {
		t.Fatal("must default closed")
	}
	env["SONA_ENABLED"] = "true"
	env["SONA_WIDGET_CODES"] = "sona_a5x, demo_public_notes"
	env["SONA_CATALOG_VERSION"] = "demo-1"
	if _, err = load(); err == nil {
		t.Fatal("requires a pilot origin or public zone")
	}
	env["SONA_ALLOWED_ORIGINS"] = fixtureOrigin
	env["SONA_ALLOWED_ZONES"] = "amocrm.ru,kommo.com"
	p, err = load()
	if err != nil {
		t.Fatal(err)
	}
	for _, origin := range []string{fixtureOrigin, "https://a-1.amocrm.ru", "https://one.kommo.com"} {
		if !p.AllowsOrigin(origin) {
			t.Errorf("forbidden %q", origin)
		}
	}
	for _, origin := range []string{"", "null", "https://fixture-2.amocrm.test", "https://example.amocrm.com", "http://a.amocrm.ru", "https://nested.a.amocrm.ru", "https://a.amocrm.ru:443", "https://a.amocrm.ru/", "https://a.amocrm.ru.example.invalid", "https://a@b.amocrm.ru", "https://amocrm.ru", "https://a-.amocrm.ru", "https://A.amocrm.ru"} {
		if p.AllowsOrigin(origin) {
			t.Errorf("allowed %q", origin)
		}
	}
	for k, v := range map[string]string{"SONA_ENABLED": "sometimes", "SONA_ALLOWED_ZONES": "*", "SONA_ALLOWED_ORIGINS": "https://*.amocrm.ru", "SONA_WIDGET_CODES": "a,a", "SONA_CATALOG_VERSION": ""} {
		old := env[k]
		env[k] = v
		if _, err = load(); err == nil {
			t.Errorf("accepted invalid %s", k)
		}
		env[k] = old
	}
}

func fixtureBody(kind, data string) string {
	return fmt.Sprintf(`{"event_id":"%s","attempt_id":"%s","type":%q,"amo_account_id":"12345678","amo_user_id":"10001","domain":"fixture-1.amocrm.test","observed_at":"2026-01-01T00:00:00Z","consent_version":"sona-rakurs-v2","data":%s}`, fixtureID, attemptID, kind, data)
}

func TestContractExamples(t *testing.T) {
	p := fixturePolicy(t)
	raw, err := os.ReadFile("../../api/testdata/sona/examples.json")
	if err != nil {
		t.Fatal(err)
	}
	var messages []json.RawMessage
	if err = json.Unmarshal(raw, &messages); err != nil || len(messages) != 8 {
		t.Fatalf("fixtures: %v", err)
	}
	at := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	for i, msg := range messages {
		r := httptest.NewRequest(http.MethodPost, InternalPath, bytes.NewReader(msg))
		r.Header.Set("Origin", fixtureOrigin)
		r.Header.Set("Content-Type", "application/json; charset=utf-8")
		ev, err := p.ReadEvent(httptest.NewRecorder(), r, at)
		if err != nil {
			t.Fatalf("example %d: %v", i, err)
		}
		canonical, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		again, err := p.decode(canonical, fixtureOrigin, at)
		if err != nil || !bytes.Equal(again.Data, ev.Data) || again.EventID != ev.EventID {
			t.Errorf("unstable canonicalization for %s", ev.Type)
		}
	}
}

func TestStrictContract(t *testing.T) {
	p := fixturePolicy(t)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	raw := fixtureBody("activation.started", `{"name":"Анна","phone":"+70000000000"}`)
	for _, test := range []struct {
		from, to string
		want     error
	}{
		{fixtureID, attemptID, ErrInvalidEvent},
		{fixtureID, "9e8cbfd3-6bf5-3c52-be4a-ee3c7bbb52d2", ErrInvalidEvent},
		{fixtureID, "9e8cbfd3-6bf5-4c52-0e4a-ee3c7bbb52d2", ErrInvalidEvent},
		{"12345678", "0", ErrInvalidEvent},
		{"12345678", "9223372036854775808", ErrInvalidEvent},
		{"12345678", "9223372036854775807", nil},
		{"10001", "001", ErrInvalidEvent},
		{`"10001"`, "10001", ErrInvalidEvent},
		{"fixture-1", "fixture-2", ErrForbidden},
		{"00:00:00Z", "00:05:00Z", nil},
		{"00:00:00Z", "00:05:00.001Z", ErrInvalidEvent},
		{"00:00:00Z", "01:00:00+01:00", ErrInvalidEvent},
		{"00:00:00Z", "00:00:00+00:00", nil},
		{"sona-rakurs-v2", "sona-rakurs-v1", ErrInvalidEvent},
		{"event_id", "Event_id", ErrInvalidEvent},
		{`"type":`, `"type":"account","type":`, ErrInvalidRequest},
		{`"name":`, `"n\u0061me":"second","name":`, ErrInvalidRequest},
		{`"name":`, `"extra":true,"name":`, ErrInvalidEvent},
		{`"data":`, `"extra":true,"data":`, ErrInvalidEvent},
		{`"Анна"`, "null", ErrInvalidEvent},
		{"Анна", "bad\x80", ErrInvalidRequest},
		{"Анна", strings.Repeat("Ф", 512), nil},
		{"Анна", strings.Repeat("Ф", 513), ErrInvalidEvent},
		{"Анна", `A\nB`, ErrInvalidEvent},
		{"Анна", " Анна", ErrInvalidEvent},
		{"+70000000000", "+10000000000", ErrInvalidEvent},
		{"activation.started", "unknown", ErrInvalidEvent},
		{raw, raw + " {}", ErrInvalidRequest},
		{raw, "", ErrInvalidRequest},
		{raw, "[" + raw + "]", ErrInvalidEvent},
	} {
		body := strings.Replace(raw, test.from, test.to, 1)
		_, err := p.decode([]byte(body), fixtureOrigin, at)
		if !errors.Is(err, test.want) {
			t.Errorf("replace %.30q: %v, want %v", test.from, err, test.want)
		}
	}
}

func TestEventFields(t *testing.T) {
	p := fixturePolicy(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		kind, body string
		valid      bool
	}{
		{"installation.observed", `{"stage":"installed","mode":"existing"}`, true},
		{"installation.observed", `{"stage":"need_otp","mode":"new"}`, false},
		{"installation.observed", `{"stage":"installed","mode":"new","version":null}`, false},
		{"account", `{"name":"Компания","timezone":"Not/AZone"}`, false},
		{"account", `{"name":"Компания","timezone":"UTC"}`, true},
		{"users", `{"complete":false,"items":[{"id":"12","name":"Тест"}]}`, true},
		{"users", `{"complete":true,"items":[{"id":"12","name":"Тест","is_active":true}]}`, false},
		{"users", `{"complete":true,"items":[]}`, true},
		{"users", `{"complete":false,"items":[{"id":"12","name":"Тест","email":"abc"}]}`, false},
		{"users", `{"complete":false,"items":[{"id":"12","name":"А"},{"id":"12","name":"Б"}]}`, false},
		{"users", `{"complete":false,"items":[{"id":"12","name":"А","is_admin":null}]}`, false},
		{"widgets", `{"complete":false,"items":[],"catalog_version":"mismatch"}`, false},
		{"widgets", `{"complete":false,"items":[{"code":"unknown","is_active_in_account":true}],"catalog_version":"demo-2026-12-22"}`, false},
		{"widgets", `{"complete":false,"items":[{"code":"sona_a5x","is_active_in_account":false},{"code":"sona_a5x","is_active_in_account":true}],"catalog_version":"demo-2026-12-22"}`, false},
		{"widgets", `{"complete":true,"items":[{"code":"sona_a5x"}],"catalog_version":"demo-2026-12-22"}`, false},
		{"license", `{}`, false},
		{"license", `{"tariff_id":0}`, false},
		{"license", `{"tariff_id":"100"}`, false},
		{"license", `{"tariff_id":9007199254740992}`, false},
		{"license", `{"tariff_id":9007199254740991,"paid_till":253402300799}`, true},
		{"license", `{"trial_end":253402300800}`, false},
		{"license", `{"paid_till":-2}`, false},
		{"license", `{"tariff_name":"Рабочий"}`, false},
		{"license", `{"tariffName":"` + strings.Repeat("Я", 257) + `"}`, false},
		{"license", `{"pay_type":"` + strings.Repeat("А", 33) + `"}`, false},
		{"license", `{"pay_type":"` + strings.Repeat("А", 32) + `"}`, true},
		{"usage", `{"feature":"opened"}`, false},
		{"source_error", `{"component":"calls","reason":"timeout"}`, false},
		{"source_error", `{"component":"users","reason":"malformed"}`, false},
	} {
		_, err := p.decode([]byte(fixtureBody(tc.kind, tc.body)), fixtureOrigin, now)
		if tc.valid != (err == nil) {
			t.Errorf("%s %.40s: %v", tc.kind, tc.body, err)
		}
	}
}

func TestSnapshotSizes(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cfg := fixtureConfig()
	cfg.WidgetCodes = make([]string, 4000)
	for i := range cfg.WidgetCodes {
		cfg.WidgetCodes[i] = fmt.Sprintf("demo_%d", i)
	}
	p, err := NewPolicy(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for kind, limit := range map[string]int{"users": 1000, "widgets": 4000} {
		items := make([]string, limit+1)
		for i := range items {
			if kind == "users" {
				items[i] = fmt.Sprintf(`{"id":"%d","name":"Тест"}`, i+1)
			} else {
				items[i] = fmt.Sprintf(`{"code":"demo_%d","is_active_in_account":true}`, i)
			}
		}
		for _, count := range []int{limit, limit + 1} {
			meta := `"complete":false`
			if kind == "widgets" {
				meta += `,"catalog_version":"` + cfg.CatalogVersion + `"`
			}
			data := fmt.Sprintf(`{%s,"items":[%s]}`, meta, strings.Join(items[:count], ","))
			_, err := p.decode([]byte(fixtureBody(kind, data)), fixtureOrigin, now)
			if count == limit && err != nil || count > limit && !errors.Is(err, ErrInvalidEvent) {
				t.Errorf("%s with %d entries: %v", kind, count, err)
			}
		}
	}
}
