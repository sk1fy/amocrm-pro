package corelifecycle

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/jobs"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

func platformClient(origin, identityDir, path string) (*url.URL, *http.Client, error) {
	endpoint, err := url.Parse(origin)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil ||
		endpoint.ForceQuery || endpoint.RawQuery != "" || endpoint.Fragment != "" || (endpoint.Path != "" && endpoint.Path != "/") {
		return nil, nil, errors.New("Platform delivery requires a private HTTPS origin")
	}
	endpoint.Path = path
	ca, err := os.ReadFile(filepath.Join(identityDir, "ca.crt"))
	if err != nil {
		return nil, nil, errors.New("could not read Platform delivery CA")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return nil, nil, errors.New("invalid Platform delivery CA")
	}
	cert, err := tls.LoadX509KeyPair(filepath.Join(identityDir, "tls.crt"), filepath.Join(identityDir, "tls.key"))
	if err != nil {
		return nil, nil, errors.New("could not load Core delivery identity")
	}
	client := &http.Client{
		Timeout:       8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{MaxIdleConnsPerHost: 8, IdleConnTimeout: time.Minute,
			TLSClientConfig: &tls.Config{
				MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, RootCAs: roots,
				VerifyConnection: func(state tls.ConnectionState) error {
					if len(state.VerifiedChains) == 0 || len(state.PeerCertificates) == 0 ||
						len(state.PeerCertificates[0].URIs) != 1 || state.PeerCertificates[0].URIs[0].String() != wire.PlatformIdentity {
						return errors.New("Platform delivery peer identity mismatch")
					}
					return nil
				},
			}},
	}
	return endpoint, client, nil
}

func DeliveryHandler(store *Store, origin, identityDir string) (jobs.Handler, error) {
	endpoint, client, err := platformClient(origin, identityDir, wire.EventsPath)
	if err != nil {
		return nil, err
	}

	var deliver jobs.Handler
	deliver = func(ctx context.Context, job jobs.Job) (json.RawMessage, error) {
		var payload struct {
			EventID uuid.UUID `json:"event_id"`
		}
		if job.InstallationID == nil || job.ResourceID == nil || job.ResourceType == nil ||
			(*job.ResourceType != recoveryResource && *job.ResourceType != "platform_lifecycle" && *job.ResourceType != "platform_lifecycle_diagnostic" && *job.ResourceType != "platform_usage") ||
			json.Unmarshal(job.Payload, &payload) != nil ||
			payload.EventID == uuid.Nil || *job.ResourceID != payload.EventID.String() {
			return nil, jobs.Permanent("invalid_lifecycle_delivery", errors.New("invalid Platform delivery job scope"))
		}
		var raw []byte
		var product string
		var legacy bool
		requestEndpoint := endpoint.String()
		if *job.ResourceType == recoveryResource {
			var loadErr error
			raw, product, legacy, loadErr = store.guardedEvent(ctx, *job.InstallationID, payload.EventID)
			if loadErr != nil {
				return nil, loadErr
			}
			if legacy && raw == nil {
				return json.Marshal(wire.Receipt{EventID: payload.EventID, State: "applied"})
			}
			if !wire.RecoveryProduct(product) {
				return nil, ErrAccessProofDenied
			}
			target := *endpoint
			target.Path = wire.GuardedEventsPath
			requestEndpoint = target.String()
		} else if job.ResourceType != nil && *job.ResourceType == "platform_lifecycle_diagnostic" {
			err := store.pool.QueryRow(ctx, `
				SELECT body FROM platform_lifecycle_diagnostic_ledger WHERE event_id=$1 AND installation_id=$2`, payload.EventID, job.InstallationID).Scan(&raw)
			if err != nil {
				return nil, err
			}
			target := *endpoint
			target.Path = wire.DiagnosticsPath
			requestEndpoint = target.String()
		} else if job.ResourceType != nil && *job.ResourceType == "platform_usage" {
			err := store.pool.QueryRow(ctx, `
				SELECT body FROM widget_feature_usage WHERE event_id=$1 AND installation_id=$2`, payload.EventID, job.InstallationID).Scan(&raw)
			if err != nil {
				return nil, err
			}
			target := *endpoint
			target.Path = wire.UsagePath
			requestEndpoint = target.String()
		} else {
			// A normal callback can overtake the first staged job. Deliver
			// that exact prefix first, without releasing superseded credentials.
			var prerequisite *uuid.UUID
			err := store.pool.QueryRow(ctx, `SELECT current_event.body,
 (SELECT first_event.event_id FROM platform_lifecycle_ledger first_event
 WHERE first_event.installation_id=current_event.installation_id AND first_event.sequence=1
 AND first_event.reason='legacy_import' AND current_event.sequence>1
 AND NOT EXISTS(SELECT FROM platform_lifecycle_deliveries d WHERE d.event_id=first_event.event_id))
 FROM platform_lifecycle_ledger current_event
 WHERE current_event.event_id=$1 AND current_event.installation_id=$2 AND current_event.reason<>'legacy_import'`, payload.EventID, job.InstallationID).Scan(&raw, &prerequisite)
			if err != nil {
				return nil, err
			}
			if prerequisite != nil {
				kind, id := recoveryResource, prerequisite.String()
				body, _ := json.Marshal(map[string]uuid.UUID{"event_id": *prerequisite})
				if _, err := deliver(ctx, jobs.Job{InstallationID: job.InstallationID, ResourceType: &kind, ResourceID: &id, Payload: body}); err != nil {
					return nil, err
				}
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, requestEndpoint, bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if product != "" {
			req.Header.Set("X-Recovery-Product", product)
		}
		response, err := client.Do(req)
		if err != nil {
			return nil, errors.New("Platform lifecycle delivery unavailable")
		}
		defer response.Body.Close()
		if err := deliveryRouteError(response, time.Now(), *job.ResourceType); err != nil {
			return nil, err
		}
		body, err := io.ReadAll(io.LimitReader(response.Body, wire.MaxBody+1))
		var receipt wire.Receipt
		if err != nil || wire.Decode(body, &receipt) != nil || receipt.EventID != payload.EventID {
			return nil, errors.New("invalid Platform lifecycle receipt")
		}
		expected := "recorded"
		if product != "" {
			expected = "applied"
		}
		if receipt.State != expected {
			return nil, errors.New("invalid Platform lifecycle receipt")
		}
		if legacy {
			if err := store.finishLegacy(ctx, *job.InstallationID, payload.EventID, product); err != nil {
				return nil, err
			}
		}
		if job.ResourceType != nil && *job.ResourceType == "platform_usage" {
			if _, err := store.pool.Exec(ctx, `UPDATE widget_feature_usage SET delivered_at=COALESCE(delivered_at,now()) WHERE event_id=$1`, payload.EventID); err != nil {
				return nil, err
			}
			return json.Marshal(receipt)
		}
		if job.ResourceType != nil && *job.ResourceType == "platform_lifecycle_diagnostic" {
			if _, err := store.pool.Exec(ctx, `UPDATE platform_lifecycle_diagnostic_ledger SET delivered_at=COALESCE(delivered_at,now()) WHERE event_id=$1`, payload.EventID); err != nil {
				return nil, err
			}
			return json.Marshal(receipt)
		}
		if _, err := store.pool.Exec(ctx, `
			INSERT INTO platform_lifecycle_deliveries(event_id) VALUES($1) ON CONFLICT DO NOTHING`,
			payload.EventID); err != nil {
			return nil, err
		}
		return json.Marshal(receipt)
	}
	return deliver, nil
}

// Distinguish an unavailable new route on rollback from a real scope
// rejection by a compatible consumer. The latter needs reconciliation.
func deliveryRouteError(response *http.Response, now time.Time, resource string) error {
	if response.StatusCode == http.StatusNotFound && (resource == "platform_usage" || resource == "platform_lifecycle_diagnostic") {
		var parsed struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if response.Body == nil || json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&parsed) != nil || parsed.Error.Code != "scope_unmapped" {
			return jobs.Retryable("platform_lifecycle_unavailable", time.Minute, errors.New("Platform intake route unavailable"))
		}
	}
	return deliveryResponseError(response, now)
}

func deliveryResponseError(response *http.Response, now time.Time) error {
	switch response.StatusCode {
	case http.StatusAccepted:
		return nil
	case http.StatusConflict:
		return jobs.Permanent("platform_lifecycle_conflict", errors.New("Platform lifecycle conflict requires reconciliation"))
	case http.StatusBadRequest, http.StatusForbidden, http.StatusUnauthorized, http.StatusNotFound:
		return jobs.Permanent("platform_lifecycle_rejected", fmt.Errorf("Platform rejected lifecycle delivery: HTTP %d", response.StatusCode))
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return jobs.Retryable("platform_lifecycle_unavailable", retryAfter(response.Header.Get("Retry-After"), now),
			errors.New("Platform lifecycle receipt unavailable"))
	default:
		return errors.New("Platform lifecycle receipt unavailable")
	}
}

func retryAfter(raw string, now time.Time) time.Duration {
	const maxDelay = 10 * time.Minute
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if strings.Trim(raw, "0123456789") == "" {
		seconds, err := strconv.ParseUint(raw, 10, 64)
		if errors.Is(err, strconv.ErrRange) || seconds > uint64(maxDelay/time.Second) {
			return maxDelay
		}
		return time.Duration(seconds) * time.Second
	}
	if date, err := http.ParseTime(raw); err == nil && date.After(now) {
		return min(date.Sub(now), maxDelay)
	}
	return 0
}

func (s *Store) Replay(ctx context.Context, installation uuid.UUID, first, last int64) error {
	if installation == uuid.Nil || first < 1 || last < first || last > wire.MaxPosition || last-first >= 100 {
		return errors.New("replay requires one installation and 1 to 100 consecutive positions")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `
		SELECT l.event_id,l.reason FROM platform_lifecycle_ledger l
		JOIN installations i ON i.id=l.installation_id
		JOIN platform_lifecycle_scope s ON s.integration_id=i.integration_id AND s.account_id=i.account_id
		WHERE l.installation_id=$1 AND l.sequence BETWEEN $2 AND $3 ORDER BY l.sequence`, installation, first, last)
	if err != nil {
		return err
	}
	var events []uuid.UUID
	guarded := map[uuid.UUID]bool{}
	for rows.Next() {
		var id uuid.UUID
		var reason string
		if err := rows.Scan(&id, &reason); err != nil {
			rows.Close()
			return err
		}
		guarded[id] = reason == LegacyImportReason
		events = append(events, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if int64(len(events)) != last-first+1 {
		return errors.New("replay range is absent from the scoped Core ledger")
	}
	for _, event := range events {
		if err := s.enqueueEvent(ctx, tx, installation, event, guarded[event]); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// ReplayDiagnostic queues only a missing acknowledgement. The original
// event ID, check, timestamps and body are immutable. No OAuth or uninstall is run.
func (s *Store) ReplayDiagnostic(ctx context.Context, installation, event uuid.UUID) error {
	return s.replayUnacknowledged(ctx, installation, event, "platform_lifecycle_diagnostic")
}

// ReplayUsage redelivers the original proof even after retry exhaustion.
func (s *Store) ReplayUsage(ctx context.Context, installation, event uuid.UUID) error {
	return s.replayUnacknowledged(ctx, installation, event, "platform_usage")
}

func (s *Store) replayUnacknowledged(ctx context.Context, installation, event uuid.UUID, resource string) error {
	if installation == uuid.Nil || event == uuid.Nil {
		return errors.New("installation and event are required")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var delivered bool
	query := `SELECT delivered_at IS NOT NULL FROM platform_lifecycle_diagnostic_ledger
	WHERE installation_id=$1 AND event_id=$2 FOR UPDATE`
	if resource == "platform_usage" {
		query = `SELECT delivered_at IS NOT NULL FROM widget_feature_usage
	WHERE installation_id=$1 AND event_id=$2 FOR UPDATE`
	}
	if err = tx.QueryRow(ctx, query, installation, event).Scan(&delivered); err != nil {
		return err
	}
	if delivered {
		return tx.Commit(ctx)
	}
	var pending bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM jobs WHERE installation_id=$1 AND type=$2
	 AND resource_type=$4 AND resource_id=$3 AND status IN ('queued','processing','retry'))`,
		installation, JobType, event.String(), resource).Scan(&pending); err != nil {
		return err
	}
	if !pending {
		_, err = s.jobs.EnqueueTx(ctx, tx, jobs.EnqueueParams{InstallationID: &installation, Type: JobType,
			ResourceType: resource, ResourceID: event.String(), Payload: map[string]any{"event_id": event}, MaxAttempts: 8})
		if err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
