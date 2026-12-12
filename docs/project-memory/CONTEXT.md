# Project context

Устойчивый snapshot проекта. Это не backlog: текущие scope и status находятся
в GitHub Issues. При расхождении источником реализованного поведения являются
код, миграции и runtime-конфигурация; источником архитектурного намерения — ADR.

## Snapshot

- Исходный snapshot: 2026-09-19, commit `4a977a4`.
- Сверка 12.12.2026. Версия Go закреплена в [go.mod](../../go.mod).
  PostgreSQL 17 Alpine. Миграции Core, Activity и CRM Events находятся
  в `migrations/`, `migrations/activity/` и `migrations/crmevents/`.
  Номер Core `000013` намеренно свободен. Миграции Platform лежат
  отдельно в `migrations-platform/`. Состояние среды проверяйте при выпуске.
- Activity и CRM Events поддерживают embedded и отдельный gRPC deployment;
  Core сохраняет durable outbox и управляет внешними amoCRM-вызовами.
- Admin listener поддерживает внутренние чтение и durable commands, включая
  Activity principal; он включается только парой `ADMIN_HTTP_ADDRESS` +
  `ADMIN_API_TOKEN`.
- Исходящий amoCRM API v4 бюджет ограничен по паре account/integration (7 rps,
  burst 1) и суммарно по account (50 rps, burst 1); один Gateway остаётся
  владельцем process-local limiter. См. [ADR-0029](../adr/0029-outbound-budget-account-scope.md).
- Redis отсутствует по ADR-0001.
- Стадия: functional MVP реализован; production hardening и проверка целевой
  среды не завершены.

## Runtime boundaries

- `amocrm-api` — OAuth, widget API, webhook ingress и public liveness;
- отдельный API management listener — readiness и metrics;
- отдельный API admin listener — внутренние чтение и durable commands `/admin/v1/*`, только если заданы `ADMIN_HTTP_ADDRESS` и `ADMIN_API_TOKEN`; диагностика/uninstall выполняют внешние вызовы через worker (ADR-0027);
- `amocrm-worker` — PostgreSQL jobs, amoCRM API, workflows и cleanup;
- `amocrm-migrate` — короткоживущая migration utility;
- PostgreSQL — system of record, inbox, queue, replay/idempotency и audit.

API и worker являются раздельными deployment units одного Go-модуля. Все
проектные Go/PostgreSQL операции выполняются через Docker/Make.

## Implemented capabilities

### Multi-widget provisioning

- Audited operator CLI supports create/update/disable/enable, client secret
  rotation and explicit service grants.
- Env bootstrap is create-only; API restart preserves operator changes.
- `lead-status` capability is checked before action admission and immediately
  before worker mutation, including webhook workflows.
- New integrations are fail-closed; migration 000007 grants the existing product
  to integrations already present during upgrade.
- OAuth/JWT/capability cross-integration tests cover two widgets in one account.
- Lead-status is an isolated product module with explicit HTTP/jobs/results/events
  registration and compatibility tests for existing durable work.
- Widget API uses bounded per-process integration/installation quotas before
  token consumption. Workers rotate integration lanes and cap live leases across
  replicas; capacity tests cover 100,000 versus eight jobs and eight claimants.
- Service backlog/ready age/execution metrics have bounded labels. See
  [ADR-0009](../adr/0009-service-modules-and-fair-admission.md).
- Full lifecycle and remaining production hardening are still open.

### OAuth and amoCRM client

- hashed one-time OAuth state и code exchange;
- atomic installation/credentials/reconcile/audit persistence;
- AES-256-GCM keyring с versioned AAD;
- encrypted integration secret и access/refresh tokens;
- version-fenced refresh, один retry после `401`, `reauth_required` после
  повторного `401`;
- allowlisted HTTPS account domains и redirect refusal;
- специализированные API v4 методы account/users/leads/webhooks;
- process-local outbound rate limiting по паре account/integration с отдельным
  потолком account и ограниченным ожиданием.

### Widget API

- strict HS256 claims validation и maximum token lifetime;
- primary `X-Auth-Token` и compatible `Authorization: Bearer`, с fail-closed
  rejection при одновременной или multi-valued подаче;
- tenant lookup только по `client_uuid + account_id` из verified JWT;
- atomic jti consumption, Idempotency-Key outcome и job enqueue;
- actor/resource ownership в typed job columns;
- bootstrap, ping, lead status action, rule configure и actor-scoped job status;
- live amoCRM admin re-check перед privileged mutation;
- tenant-bound CORS и exact origin/issuer binding.

### Webhooks and workflows

- secret per-installation webhook URL и account verification;
- bounded form-urlencoded ingress с durable commit до `204`;
- process-local ingress limiters с bounded tenant cache;
- normalized inbox events, durable tombstones и replay protection;
- configurable 30-day default raw delivery/inbox retention;
- lead-status widget and webhook-origin workflows;
- source-state fence, GET/compare/PATCH convergence и durable outbound effects;
- semantic self-effect correlation и loop prevention;
- async lead-status rule configuration с revision CAS and durable receipt.

### Jobs and operations

- PostgreSQL `SKIP LOCKED` queue, leases, heartbeat and attempt fencing;
- retry/backoff, permanent failure, dead state and panic recovery;
- bounded expired-lease reaping independent from ready claim size;
- capacity evidence at 1 000 and 100 000 expired jobs;
- exact ready/scheduled/expired backlog gauges;
- bounded replica-safe maintenance under PostgreSQL advisory lock;
- guarded destructive migration rollback and operator runbook.

## Confirmed gaps

1. Реальный installed-private-widget E2E для `X-Auth-Token` ещё не выполнен;
   автоматизированная совместимость реализована в `BUG-010` / #55.
2. Production SSH, live roles/listeners/`APP_ENV`, reverse-proxy OAuth
   ingress and KMS boundary remain unverified (CORE-06 / BASE-01).
3. Remote amoCRM OAuth token revocation API is not called; uninstall uses
   a scoped OAuth provider with refresh. A lost refresh outcome requires
   successful persistence by the original owner or reauthorization.
4. Target-environment Grafana/Alertmanager, production backup roles/keys and
   live widget pilot remain open. Local SLO contract, importable dashboard,
   alert rules and synthetic multi-owner restore are in
   [runbooks](../runbooks/README.md) и deploy/activity.
   Follow-up fixes add behavioural Prometheus rule tests and restore preflight
   to `activity-ci`. Full restore requires a coordinated, quiesced backup set;
   accepted commands are not automatically replayed. Events cutover updates
   both Core API and Activity clients. See [backup/restore](../runbooks/activity-backup-restore.md).
5. Widget settings UX beyond the current JSON error envelope remains a
   product/UI remainder, not a Core contract hole.

## Invariants

- Не добавлять Redis без отдельного ADR и измеряемой необходимости.
- Webhook ingress не выполняет внешних calls и отвечает `2xx` только после
  durable PostgreSQL commit.
- Секреты, JWT, OAuth tokens, raw production payloads и PII не размещаются в
  repository, Issues, logs или fixtures.
- API и worker сохраняют независимый lifecycle и deployment boundary.
- Исторические checkpoints не используются как текущий resume order.

## Navigation

- Current architecture: [`../architecture.md`](../architecture.md)
- Phase mapping and recovery: [`ROADMAP.md`](ROADMAP.md)
- Defects: [`BUGS.md`](BUGS.md)
- Program status: [GitHub Issue #12](https://github.com/sk1fy/amocrm-pro/issues/12)
- Сохранённые результаты: [verification](../verification/README.md)
