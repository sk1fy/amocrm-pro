package oauth

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	"github.com/sk1fy/amocrm-pro/internal/jobs"
	"github.com/sk1fy/amocrm-pro/internal/testkit"
)

func TestRefreshFailureDiagnosticsAndSingleExchange(t *testing.T) {
	tests := []struct {
		name          string
		err           error
		status        string
		category      string
		statusCode    int
		retryable     bool
		wantRetry     bool
		wantRetryWait time.Duration
		auditAction   string
		auditReason   string
	}{
		{
			name: "invalid grant", status: "reauth_required", category: amocrm.OAuthCategoryInvalidGrant,
			statusCode: 400, retryable: false,
			err: &amocrm.APIError{Kind: amocrm.ErrorValidation, StatusCode: 400,
				Category: amocrm.OAuthCategoryInvalidGrant, InvalidRefreshToken: true},
			auditAction: "oauth.refresh_rejected", auditReason: "refresh_definitively_rejected",
		},
		{
			name: "invalid client", status: "active", category: amocrm.OAuthCategoryInvalidClient,
			statusCode: 401, retryable: false,
			err: &amocrm.APIError{Kind: amocrm.ErrorUnauthorized, StatusCode: 401,
				Category: amocrm.OAuthCategoryInvalidClient},
			auditAction: "oauth.refresh_rejected", auditReason: "refresh_invalid_client",
		},
		{
			name: "ambiguous unauthorized", status: "reauth_required", category: amocrm.OAuthCategoryAmbiguousUnauthorized,
			statusCode: 401, retryable: false,
			err: &amocrm.APIError{Kind: amocrm.ErrorUnauthorized, StatusCode: 401,
				Category: amocrm.OAuthCategoryAmbiguousUnauthorized},
			auditAction: "oauth.refresh_failed", auditReason: "refresh_ambiguous_unauthorized",
		},
		{
			name: "temporary provider failure", status: "active", category: amocrm.OAuthCategoryTemporary,
			statusCode: 503, retryable: true,
			err: &amocrm.APIError{Kind: amocrm.ErrorTemporary, StatusCode: 503,
				Category: amocrm.OAuthCategoryTemporary, Retryable: true},
			auditAction: "oauth.refresh_failed", auditReason: "refresh_temporary_uncertain",
		},
		{
			name: "network failure", status: "active", category: amocrm.OAuthCategoryNetwork,
			statusCode: 0, retryable: true,
			err:         &amocrm.OAuthTransportError{Operation: "refresh", Err: errors.New("synthetic network failure")},
			auditAction: "oauth.refresh_failed", auditReason: "refresh_network_uncertain",
		},
		{
			name: "rate limited honors retry after", status: "active", category: amocrm.OAuthCategoryRateLimited,
			statusCode: 429, retryable: true, wantRetry: true, wantRetryWait: 3 * time.Second,
			err: &amocrm.APIError{Kind: amocrm.ErrorRateLimited, StatusCode: 429,
				Category: amocrm.OAuthCategoryRateLimited, Retryable: true, RetryAfter: 3 * time.Second},
			auditAction: "oauth.refresh_failed", auditReason: "refresh_rate_limited",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			pool := testkit.Postgres(t)
			testkit.Reset(t, pool)
			keys := oauthTestKeyRing(t)
			installationID := oauthTestInstallation(t, pool, keys, -1)
			var calls atomic.Int32
			provider := NewTokenProvider(pool, keys, &oauthTestGateway{
				refresh: func(context.Context, string, string, string, string, string) (Token, error) {
					calls.Add(1)
					return Token{}, test.err
				},
			})
			started := time.Now()
			_, firstErr := provider.Token(context.Background(), installationID)
			if firstErr == nil {
				t.Fatal("expected refresh failure")
			}
			if strings.Contains(firstErr.Error(), "refresh-initial") || strings.Contains(firstErr.Error(), "tenant.amocrm.ru") ||
				strings.Contains(firstErr.Error(), "synthetic-client-secret") {
				t.Fatalf("unsafe diagnostic: %q", firstErr.Error())
			}
			failure := jobs.Classify(firstErr, 1)
			if failure.Retryable != test.retryable {
				t.Fatalf("retryable = %v, want %v (%v)", failure.Retryable, test.retryable, firstErr)
			}
			if test.wantRetry && failure.RetryAfter < 2500*time.Millisecond {
				t.Fatalf("Retry-After lost: %s", failure.RetryAfter)
			}
			var status, category, auditAction, auditReason string
			var auditCategory string
			var statusCode *int
			var version int64
			var uncertain bool
			var retryAfter *time.Time
			if err := pool.QueryRow(context.Background(), `
				SELECT i.status, c.last_failure_category, c.last_failure_status, c.last_failure_token_version,
					c.refresh_uncertain, c.refresh_retry_after
				FROM installations i JOIN oauth_credentials c ON c.installation_id=i.id WHERE i.id=$1`,
				installationID).Scan(&status, &category, &statusCode, &version, &uncertain, &retryAfter); err != nil {
				t.Fatalf("scan diagnostic after %v: %v", firstErr, err)
			}
			if status != test.status || category != test.category || version != 1 ||
				(statusCode != nil && *statusCode != test.statusCode) ||
				(test.statusCode == 0 && statusCode != nil) {
				t.Fatalf("stored diagnostic status=%s category=%s code=%v version=%d", status, category, statusCode, version)
			}
			if test.wantRetry {
				if retryAfter == nil || retryAfter.Before(time.Now()) || uncertain {
					t.Fatalf("rate limit state uncertain=%v retry_after=%v", uncertain, retryAfter)
				}
			} else if !uncertain {
				t.Fatal("rejected exchange was not fenced from a repeat")
			}
			if err := pool.QueryRow(context.Background(), `
				SELECT action, metadata->>'reason', metadata->>'category'
				FROM audit_log WHERE installation_id=$1 AND action IN ('oauth.refresh_failed','oauth.refresh_rejected')
				ORDER BY id DESC LIMIT 1`, installationID).Scan(&auditAction, &auditReason, &auditCategory); err != nil {
				t.Fatal(err)
			}
			if auditAction != test.auditAction || auditReason != test.auditReason || auditCategory != test.category {
				t.Fatalf("audit = %s/%s/%s", auditAction, auditReason, auditCategory)
			}
			var auditText string
			if err := pool.QueryRow(context.Background(), `SELECT metadata::text FROM audit_log WHERE installation_id=$1 ORDER BY id DESC LIMIT 1`, installationID).Scan(&auditText); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(auditText, "refresh-initial") || strings.Contains(auditText, "synthetic-client-secret") {
				t.Fatalf("audit leaked credential: %s", auditText)
			}
			for range 8 {
				_, repeatErr := provider.Token(context.Background(), installationID)
				if repeatErr == nil {
					t.Fatal("repeat token call succeeded")
				}
				if test.wantRetry {
					var failure *OAuthFailure
					if !errors.As(repeatErr, &failure) || failure.RetryAfter <= 0 {
						t.Fatalf("cooldown did not report Retry-After: %#v", repeatErr)
					}
				}
			}
			if calls.Load() != 1 {
				t.Fatalf("refresh exchanged %d times; single-use token was repeated", calls.Load())
			}
			if elapsed := time.Since(started); elapsed > 5*time.Second {
				t.Fatalf("rejected refresh waited too long: %s", elapsed)
			}
			if test.wantRetry {
				var remaining time.Duration
				if retryAfter != nil {
					remaining = time.Until(*retryAfter)
				}
				if remaining < 2*time.Second || remaining > 4*time.Second {
					t.Fatalf("unexpected Retry-After window: %s", remaining)
				}
			}
		})
	}
}
