package amocrm

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestCallReportReadsFixedCalendarMonths(t *testing.T) {
	steps := map[string]struct {
		through string
		body    string
	}{
		"01.08.2026": {"31.08.2026", `{"response":{"reports":{"total":{"total":{"calls_count":101,"calls_time":6089}}}}}`},
		"01.09.2026": {"30.09.2026", `{"reports":{"total":{"total":{"calls_count":0,"calls_time":0}}}}`},
		"01.10.2026": {"31.10.2026", `{"reports":{"total":{"total":{"calls_count":"104","calls_time":"6269"}}}}`},
	}
	gotDates := make(chan string, len(steps))
	client := observationTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v4/account" {
			if r.Method != http.MethodGet || r.URL.Query().Get("with") != "datetime_settings" {
				t.Error("wrong account identity request")
			}
			_, _ = fmt.Fprint(w, `{"id":42,"name":"Fixture","subdomain":"fixture","_embedded":{"datetime_settings":{"timezone":"Europe/Moscow"}}}`)
			return
		}
		from := r.URL.Query().Get("filter_date_from")
		step, ok := steps[from]
		if r.URL.Path != "/ajax/stats/calls/" || r.Method != http.MethodGet || !ok ||
			r.URL.Query().Get("filter_date_to") != step.through ||
			r.Header.Get("Authorization") != "Bearer old" || r.Header.Get("X-Requested-With") != "XMLHttpRequest" ||
			r.Header.Get("Referer") == "" || r.ContentLength != 0 {
			t.Errorf("invalid analytics request: %s %s", r.Method, r.URL.RequestURI())
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		gotDates <- from
		_, _ = fmt.Fprint(w, step.body)
	})
	at := time.Date(2026, time.October, 31, 21, 0, 0, 0, time.UTC)
	got, err := client.ObserveCallReport(t.Context(), uuid.New(), 42, "fixture.amocrm.ru", at)
	if err != nil || got.TimeZone != "Europe/Moscow" || len(got.Months) != 3 || len(gotDates) != 3 {
		t.Fatalf("unexpected call report: %+v, %v", got, err)
	}
	for index, expected := range [3][2]int64{{101, 6089}, {0, 0}, {104, 6269}} {
		if m := got.Months[index]; m.Count != expected[0] || m.Seconds != expected[1] {
			t.Errorf("month %d: %+v", index, m)
		}
	}
	if err := client.DoJSON(t.Context(), uuid.New(), http.MethodPost, "/ajax/stats/calls/", nil, nil); err == nil {
		t.Fatal("generic amoCRM client accepted the fixed analytics route")
	}
}

func TestCallAnalyticsRejectsUnknownMonthlyTotals(t *testing.T) {
	for _, raw := range []string{
		`{}`, `{"calls_count":1}`, `{"calls_count":1,"calls_time":null}`,
		`{"calls_count":0,"calls_time":1}`, `{"calls_count":1,"calls_time":-1}`,
		`{"calls_count":1.5,"calls_time":1}`, `{"calls_count":9007199254740992,"calls_time":0}`,
	} {
		_, _, err := decodeCallAnalyticsTotal([]byte(`{"reports":{"total":{"total":` + raw + `}}}`))
		if !errors.Is(err, ErrIncompleteResponse) {
			t.Errorf("unknown monthly aggregate accepted: %q, %v", raw, err)
		}
	}
}

func TestCallAnalyticsRecognizesEmptyReportPage(t *testing.T) {
	raw := []byte(`{"response":{"reports":[],"items":[],"filter":{"date":{"from_name":"filter_date_from","to_name":"filter_date_to"}}}}`)
	count, seconds, err := decodeCallAnalyticsTotal(raw)
	if err != nil || count != 0 || seconds != 0 {
		t.Fatalf("confirmed empty report: %d %d %v", count, seconds, err)
	}
	for _, raw := range []string{
		`{"response":{"items":[],"filter":{"date":{"from_name":"filter_date_from","to_name":"filter_date_to"}}}}`,
		`{"response":{"reports":[],"items":[{}],"filter":{"date":{"from_name":"filter_date_from","to_name":"filter_date_to"}}}}`,
		`{"response":{"reports":[],"items":[]}}`,
	} {
		if _, _, err := decodeCallAnalyticsTotal([]byte(raw)); !errors.Is(err, ErrIncompleteResponse) {
			t.Errorf("incomplete report %s: %v", raw, err)
		}
	}
}
