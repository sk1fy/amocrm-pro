package productplatform

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/serviceapi"
	"github.com/sk1fy/amocrm-pro/internal/servicerpc/platformpb"
	"golang.org/x/sync/singleflight"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type pipelineCatalogEntry struct {
	catalog serviceapi.ObservedPipelineCatalog
	expires time.Time
}

type pipelineCatalogReader struct {
	observer *AccountObserver
	mu       sync.Mutex
	cache    map[sourceScope]pipelineCatalogEntry
	inflight singleflight.Group
}

func newPipelineCatalogReader(observer *AccountObserver) *pipelineCatalogReader {
	return &pipelineCatalogReader{observer: observer, cache: make(map[sourceScope]pipelineCatalogEntry)}
}

func (c *pipelineCatalogReader) source(ctx context.Context, account, after uuid.UUID) (sourceScope, error) {
	for {
		scope, err := nextAccountSource(ctx, c.observer.pool, account, after, false, false)
		if err != nil || !scope.ObservationOnly {
			return scope, err
		}
		after = scope.Installation
	}
}

func (c *pipelineCatalogReader) load(ctx context.Context, account uuid.UUID) (serviceapi.ObservedPipelineCatalog, error) {
	var after uuid.UUID
	for attempt := 0; attempt < 4; attempt++ {
		scope, err := c.source(ctx, account, after)
		if err != nil {
			return serviceapi.ObservedPipelineCatalog{}, err
		}
		catalog, err := c.loadScope(ctx, account, after, scope)
		if status.Code(err) != codes.PermissionDenied && status.Code(err) != codes.FailedPrecondition {
			return catalog, err
		}
		after = scope.Installation
	}
	return serviceapi.ObservedPipelineCatalog{}, errPipelineCatalogUnavailable
}

func (c *pipelineCatalogReader) loadScope(ctx context.Context, account, after uuid.UUID, scope sourceScope) (serviceapi.ObservedPipelineCatalog, error) {
	result := c.inflight.DoChan(fmt.Sprintf("%s/%s/%s/%d/%d", account, scope.Installation, scope.Integration, scope.Generation, scope.AuthorizationSequence), func() (any, error) {
		c.mu.Lock()
		entry := c.cache[scope]
		c.mu.Unlock()
		if time.Now().Before(entry.expires) {
			return entry.catalog, nil
		}
		fetch, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
		defer cancel()
		response, err := c.observer.gateway.ObserveAccount(fetch, &platformpb.ObserveAccountRequest{
			AmoAccountId: scope.AmoAccount, CoreInstallationId: scope.Installation.String(), IntegrationId: scope.Integration.String(),
			Generation: uint64(scope.Generation), AuthorizationSequence: uint64(scope.AuthorizationSequence),
			Component: platformpb.AccountObservationComponent_ACCOUNT_OBSERVATION_COMPONENT_PIPELINE_CATALOG,
		})
		if err != nil {
			return nil, err
		}
		rows := response.GetPipelineCatalog()
		if rows == nil {
			return nil, errPipelineCatalogUnavailable
		}
		catalog, err := decodePipelineCatalog(rows)
		if err != nil {
			return nil, err
		}
		c.mu.Lock()
		if len(c.cache) >= 128 {
			clear(c.cache)
		}
		c.cache[scope] = pipelineCatalogEntry{catalog: catalog, expires: time.Now().Add(5 * time.Minute)}
		c.mu.Unlock()
		return catalog, nil
	})
	select {
	case <-ctx.Done():
		return serviceapi.ObservedPipelineCatalog{}, ctx.Err()
	case value := <-result:
		if value.Err != nil {
			return serviceapi.ObservedPipelineCatalog{}, value.Err
		}
		current, err := c.source(ctx, account, after)
		if err != nil || current != scope {
			return serviceapi.ObservedPipelineCatalog{}, errPipelineCatalogUnavailable
		}
		return value.Val.(serviceapi.ObservedPipelineCatalog), nil
	}
}

var errPipelineCatalogUnavailable = errors.New("pipeline catalog unavailable")

func decodePipelineCatalog(catalog *platformpb.PipelineCatalog) (serviceapi.ObservedPipelineCatalog, error) {
	// Reuse the report's validation for CRM identifiers, names and stage kinds.
	value := decodePipelineReport(&platformpb.PipelineReport{TimeZone: "UTC", Pipelines: catalog.GetPipelines()})
	if value == nil {
		return serviceapi.ObservedPipelineCatalog{}, errPipelineCatalogUnavailable
	}
	result := serviceapi.ObservedPipelineCatalog{Pipelines: make([]serviceapi.PipelineCatalogRow, 0, len(value.Pipelines))}
	for _, pipeline := range value.Pipelines {
		row := serviceapi.PipelineCatalogRow{ID: pipeline.ID, Name: pipeline.Name, Stages: make([]serviceapi.PipelineCatalogStage, 0, len(pipeline.Stages))}
		for _, stage := range pipeline.Stages {
			row.Stages = append(row.Stages, serviceapi.PipelineCatalogStage{ID: stage.ID, Name: stage.Name, Kind: stage.Kind})
		}
		result.Pipelines = append(result.Pipelines, row)
	}
	return result, nil
}

func (m managerHTTP) readPipelineCatalog(w http.ResponseWriter, r *http.Request, env managerEnvelope) {
	account, err := managerUUID(r.PathValue("id"))
	if err != nil || r.URL.RawQuery != "" {
		writeManagerError(w, http.StatusBadRequest, "validation_failed", env.RequestID, 0)
		return
	}
	if _, err := m.store.accountVisibleAt(r.Context(), account); err != nil {
		writeManagerStoreError(w, env.RequestID, err)
		return
	}
	if m.pipelineCatalog == nil {
		writeManagerError(w, http.StatusServiceUnavailable, "upstream_unavailable", env.RequestID, 0)
		return
	}
	catalog, err := m.pipelineCatalog.load(r.Context(), account)
	if err != nil {
		writeManagerError(w, http.StatusServiceUnavailable, "upstream_unavailable", env.RequestID, 0)
		return
	}
	writeLifecycleJSON(w, http.StatusOK, catalog)
}
