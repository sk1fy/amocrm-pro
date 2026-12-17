package corelifecycle

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sk1fy/amocrm-pro/internal/jobs"
)

func TestDeliveryRetryAfter(t *testing.T) {
	now := time.Date(2026, time.November, 17, 10, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		status int
		value  string
		delay  time.Duration
	}{
		{http.StatusTooManyRequests, "19", 19 * time.Second},
		{http.StatusServiceUnavailable, now.Add(time.Minute).Format(http.TimeFormat), time.Minute},
		{http.StatusTooManyRequests, "18446744073709551616", 10 * time.Minute},
	} {
		header := http.Header{}
		header.Set("Retry-After", test.value)
		response := &http.Response{StatusCode: test.status, Header: header}
		failure := jobs.Classify(deliveryResponseError(response, now), 1)
		if !failure.Retryable || failure.RetryAfter != test.delay {
			t.Fatalf("Retry-After %q yielded %+v", test.value, failure)
		}
	}
}

func TestDeliveryRouteRollback(t *testing.T) {
	for _, resource := range []string{"platform_lifecycle_diagnostic", "platform_usage", "platform_lifecycle"} {
		for _, body := range []string{"404 page not found", `{"error":{"code":"scope_unmapped"}}`} {
			response := &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(body))}
			got := jobs.Classify(deliveryRouteError(response, time.Now(), resource), 1)
			want := resource != "platform_lifecycle" && strings.HasPrefix(body, "404")
			if got.Retryable != want {
				t.Fatalf("%s %s: %+v", resource, body, got)
			}
		}
	}
}
