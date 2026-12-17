# Current architecture

Этот документ описывает реализованную архитектуру. При расхождении
приоритет имеют текущий код, миграции и runtime-конфигурация.
Исходные design proposals доступны в истории Git.

Для Activity актуально задание v2 (2026-09-06) и
[ADR-0010](adr/0010-activity-v0-service-ownership.md): отдельные logical DB Core,
Activity, CRM Events; узкие local/gRPC порты; Core outbox и service-owned jobs.
Ниже базовая топология Core; опциональный режим Activity и его проверенные границы
описаны в [runbook](runbooks/activity-v0.md) и
[итоговой приёмке](verification/stages1-9-2026-09-12/README.md).
Core не владеет историей CRM Events.

## Runtime topology

```text
Browser widget                 amoCRM
      |                     /          \
      | HTTPS              OAuth      Webhooks
      v                       \          /
                        amocrm-api
                             |
                    durable PostgreSQL commit
                             |
                        amocrm-worker
                             |
                       amoCRM API v4
```

Сервисы собираются из одного Go-модуля, но запускаются независимо:

- `amocrm-api` принимает OAuth callback, widget requests, webhooks и
  публичный HTTP панелей Activity (`/api/v1/activity/view/*` по ключу
  ссылки, `/api/v1/activity/panels*` по management token); виджет JWT
  для просмотра по ссылке не используется ([ADR-0024](adr/0024-activity-share-panels.md));
- `amocrm-worker` выполняет jobs, amoCRM API calls, workflow и cleanup;
- `amocrm-migrate` является короткоживущей deployment utility;
- PostgreSQL 17 — единственное durable runtime-хранилище.

Redis отсутствует по [ADR-0001](adr/0001-postgresql-without-redis.md).

## Data ownership

Основные durable сущности:

- `integrations` — client UUID, encrypted client secret, redirect URI и настройки;
- `installations` — tenant/account mapping, domain и lifecycle status;
- `oauth_credentials` — encrypted access/refresh tokens и `token_version`;
- `webhook_deliveries` / `inbox_events` — raw delivery и normalized events;
- `webhook_event_tombstones` — replay identity после удаления raw payload;
- `jobs` / `job_attempts` — PostgreSQL queue, leases и история попыток;
- `workflow_runs` / `outbound_effects` — workflow identity и side-effect history;
- `used_widget_tokens` / `idempotency_keys` — replay и request idempotency;
- `audit_log` — redacted correlated audit trail.

## OAuth flow

1. Operator provisions integrations using the CLI. Environment bootstrap is
   create-only and cannot overwrite operator changes or reactivate a disabled widget.
2. `/oauth/amocrm/start` creates a hashed one-time state and redirects to amoCRM.
3. `/oauth/amocrm/callback` consumes state, exchanges code and reads account data.
4. Installation, encrypted credentials, webhook intent, audit and reconcile job
   are committed atomically.
5. Worker reconciles the desired webhook subscription.

Обновление OAuth использует аренду и проверку версии. Транзакция
завершается до обращения к amoCRM. Порядок конкурентного обновления
описан в [ADR 0017](adr/0017-oauth-refresh-lease.md).
Worker очищает техническую историю по правилам
[ADR 0016](adr/0016-technical-history-retention.md).

Отдельная [Platform](runbooks/platform-v1.md) принимает события Core,
строит проекции для кабинетов и хранит данные каталога и подписок.
Её [выпуск](runbooks/platform-v1-release.md) включает собственные миграции.

## Widget request flow

Intended browser flow:

```text
this.$authorizedAjax()
  -> disposable amoCRM JWT
  -> tenant/user verification
  -> shared integration/installation rate limits
  -> active tenant and service capability check
  -> atomic jti + Idempotency-Key + job commit
  -> 202 with job_id
  -> worker execution
  -> actor-scoped job status
```

Claims bind a request to `client_uuid`, `account_id`, `user_id`, issuer and
audience. Tenant identity never comes from the action JSON body.

The [widget admission decision](adr/0077-widget-rate-limits.md) sets local
per-process defaults of 15 requests/s per installation and 150 per integration.
See the [capacity runbook](runbooks/widget-capacity.md#configuration) for
burst limits and environment overrides.

The middleware accepts amoCRM's primary `X-Auth-Token` contract and retains
`Authorization: Bearer` for non-browser compatibility. Supplying both headers
fails closed before verification or replay consumption. Tenant-bound CORS
allows `X-Auth-Token`; real installed-widget evidence remains tracked in
[#55](https://github.com/sk1fy/amocrm-pro/issues/55).

## Webhook flow

1. amoCRM posts form-urlencoded payload to a per-installation secret URL.
2. API applies global/per-installation process-local limits, body limit and
   account verification.
3. Delivery and parse job commit before API returns `204`.
4. Worker parses one delivery into normalized inbox events and processing jobs.
5. Tombstones prevent historical replay after raw payload retention expires.

No external call occurs in webhook ingress.

## Jobs and effects

Workers rotate integrations using persistent `job_queue_lanes`, with a shared
live-lease cap across replicas and priority ordering within each integration.
Claims use `FOR UPDATE SKIP LOCKED`, leases and attempt fencing. Handlers classify permanent/retryable failures, heartbeat active work,
recover expired leases in bounded batches and prevent stale workers from
finalizing reclaimed jobs.

The lead-status workflow performs GET/compare/PATCH. Outbound intent is durable
before PATCH, retries compare remote state, and matching incoming webhooks mark
the effect observed rather than starting a loop.

Capability grants live in `integration_services`. New integrations require an
explicit service selection; migration 000007 preserves the existing lead-status
contract for integrations already in the database. API admission and worker
mutation serialize against revocation, including webhook-origin workflows. See
[ADR-0008](adr/0008-multi-widget-capability-boundary.md) and the
[operator runbook](runbooks/integrations.md).

Cleanup removes consumed and unused OAuth states after expiry plus the configured
safety margin in bounded batches, with `oauth_state` cleanup metrics.

The `leadstatus` module owns product HTTP commands, jobs, rules, effects and
results. Composition roots register its handlers and transactional webhook event
router; platform packages do not import the module. Existing URLs, job payloads
and idempotency receipts remain compatible. Widget API limits run after JWT and
issuer verification, before replay/idempotency consumption, and return JSON 429
with CORS-exposed `Retry-After`. See [ADR-0009](adr/0009-service-modules-and-fair-admission.md)
and the [capacity runbook](runbooks/widget-capacity.md) for rollout constraints,
process-local quota scope, bounded metrics and reproducible capacity evidence.

## Network and operational boundaries

- Public API listener: OAuth, widget, webhook and `/live`.
- API management listener: `/live`, PostgreSQL `/ready` and `/metrics`.
- API admin listener (optional): чтение и durable commands `/admin/v1/*` on
  `ADMIN_HTTP_ADDRESS`, Bearer token, not public; Compose
  publishes only `127.0.0.1`.
- Worker listener: internal health and metrics only.
- Account domains are restricted to supported amoCRM/Kommo HTTPS suffixes.
- Runtime redirects are disabled for external amoCRM clients.
- All builds, tests, migrations and PostgreSQL operations use Docker/Make.

## Known incomplete areas

- real installed-private-widget browser E2E evidence;
- complete webhook rotate/unregister and acceptance of automatic widget closure
  after a signed disconnect signal, tracked in [ADR-0076](adr/0076-widget-lifecycle.md);
- widget settings endpoint and stable JSON errors;
- production Grafana/Alertmanager, target-server backup/restore, live widget
  pilot and KMS; local SLO/dashboard/alert artifacts and synthetic multi-owner
  restore exist (stage 8 verification), they do not replace the target environment.
