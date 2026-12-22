# Architecture decision records

ADR records a decision and its consequences. Runtime implementation gaps belong
in [`../project-memory/BUGS.md`](../project-memory/BUGS.md); remaining product
scope belongs in GitHub Issues.

| ADR | Status | Decision |
| --- | --- | --- |
| [0001](0001-postgresql-without-redis.md) | Accepted | PostgreSQL without Redis |
| [0002](0002-two-go-binaries-one-module.md) | Accepted | Two runtime binaries in one Go module |
| [0003](0003-docker-only-runtime-and-tooling.md) | Accepted | Docker-only runtime and tooling |
| [0004](0004-widget-browser-and-cleanup-contract.md) | Accepted, implementation gap | Direct widget browser access and bounded cleanup |
| [0005](0005-webhook-workflow-effect-correlation.md) | Accepted | Webhook workflow effect correlation |
| [0006](0006-webhook-payload-retention-and-metrics.md) | Accepted | Raw webhook payload retention and metrics |
| [0007](0007-async-rule-management-principal-and-cas.md) | Accepted | Async rule management principal and CAS |
| [0008](0008-multi-widget-capability-boundary.md) | Accepted | Multi-widget provisioning and capability boundary |
| [0009](0009-service-modules-and-fair-admission.md) | Accepted | Service modules, widget limits and fair queue admission |
| [0010](0010-activity-v0-service-ownership.md) | Accepted | Activity v2: separate owners, logical DBs, jobs and embedded/gRPC deployment |
| [0011](0011-activity-authorization-budget.md) | Accepted | One live actor check per request, bounded role snapshot and live Core revocation |
| [0012](0012-separable-product-module-contract.md) | Accepted | Separable product module contract |
| [0013](0013-event-detail-read-contract.md) | Accepted | CRM Events detail read, filters and cursor compatibility |
| [0014](0014-event-enrichment-contract.md) | Accepted | CRM Events enrichment owner, bounded Gateway reads and provenance |
| [0015](0015-activity-presentation-contract.md) | Accepted | Activity presentation, categories, period coverage vs freshness |
| [0016](0016-technical-history-retention.md) | Accepted | CRM Events technical-history GC and 7-day retry/dedup horizon |
| [0017](0017-oauth-refresh-lease.md) | Accepted | OAuth refresh claim/lease without a SQL transaction across amoCRM HTTP |
| [0018](0018-installation-lifecycle.md) | Accepted | Installation disable/revoke/uninstall, webhook unregister and data-retention split |
| [0019](0019-gateway-outbound-budget.md) | Accepted | One Gateway process owns amoCRM v4 budget; inter-replica limiter only with multiple replicas |
| [0021](0021-production-secrets.md) | Accepted, KMS deferred | Env/file keyring for current single-host; production KMS not chosen without target server |
| [0022](0022-activity-slo-and-observability.md) | Accepted for local/pilot contract | Numerical Activity SLO/SLI, bounded metrics, importable dashboard and alert rules; target Grafana not deployed |
| [0023](0023-product-module-physical-transfer.md) | Accepted as operational rule | Compute-only vs owner-DB move, static addresses, mTLS SAN, drain/fencing; local Docker stand is not the target server |
| [0024](0024-activity-share-panels.md) | Accepted for stage 9 | Shareable Activity panels, viewer principal without amoCRM role lookup, Core public viewer HTTP; widget admin-only unchanged |
| [0025](0025-admin-read-listener.md) | Accepted for admin panel stage 1 | Read-only internal admin HTTP listener; public and management listeners unchanged |
| [0026](0026-admin-read-diagnostics.md) | Accepted | Согласованные факты диагностики admin read, последние доставки и запрет публичного dev-токена вне development |
| [0027](0027-admin-command-receipts.md) | Accepted | Durable admin receipts, native transactional commands, worker diagnostics and safe retries |
| [0028](0028-admin-activity-principal.md) | Accepted | Admin listener issues operator-kind Activity Auth; settings/sync/status grants; actor_id=0 outbox |
| [0029](0029-outbound-budget-account-scope.md) | Accepted | Бюджет по паре [аккаунт, интеграция] 7 rps и потолок аккаунта 50 rps, burst 1, ограниченное ожидание с отказом |
| [0030](0030-go-vulnerability-check.md) | Accepted | Docker govulncheck и обновление уязвимой gRPC-зависимости |
| [0031](0031-admin-sync-reconciliation.md) | Accepted | Обновление sync-квитанций перед транзакцией приёма admin-команды |
| [0032](0032-lead-distribution-ownership-and-access.md) | Proposed | Распределение: владельцы данных, company/installation binding, права двух интерфейсов и технических операций |

- [ADR-0033](0033-distribution-signed-http-connection.md) — Proposed: signed HTTPS bridge подключения распределения, scoped grants и worker listener.
- [ADR-0034](0034-distribution-durable-assignment-evidence.md) — Proposed: durable assignment, global guard и доказательства внешнего результата.

- [ADR-0035](0035-distribution-admin-diagnostics.md) — Accepted locally: safe scoped diagnostics, owner recovery and installation pause.
- [ADR-0036](0036-distribution-expired-admission.md) — Accepted locally: завершение истёкшего intent через атомарную фиксацию отсутствия исполнения.

- [ADR-0037](0037-distribution-digital-pipeline.md) — Accepted: DP ingress,
  ключ группы и повторное использование JWT для чтений.

- [ADR-0038](0038-task-control-hybrid-integration.md) — Accepted (2026-10-15): Контроль задач,
  правила напрямую из TeamOS backend; Core — установка и мониторинг; два режима.

- [ADR 0039: Activity 2.0 product data and browser administration](0039-activity-product-parity.md).
- [0040](0040-activity-mvp-registration.md) — регистрация MVP Activity
  через существующую capability и установку OAuth.
- [0041](0041-activity-tasks-through-gateway.md) — задачи панели Activity
  только через Gateway с общей очередью в PostgreSQL.
- [0042](0042-admin-crm-users-read.md) — пользователи amoCRM для админки
  через listener worker с кэшем в памяти на 5 минут.

- [ADR-0047](0047-company-crm-read-boundary.md). Private company CRM reads, exact mTLS method ACL and atomic snapshots.

- [0048. Проекции компаний и настройка CRM-процесса](0048-platform-company-projections.md).

- [0049. Данные и счётчики очереди установок](0049-manager-installation-queue.md).
- [0050. Контакт активации и сделка по эпизоду установки](0050-installation-activation-and-company-deal.md).
- [0051. Общая воронка для сделок по установкам](0051-shared-installation-deal-settings.md).

- [ADR 0052. Сводка списка клиентов в снимке Platform](0052-manager-client-overview.md).
- [ADR 0053. Метрики каталога виджетов](0053-manager-widget-catalog-overview.md).
- [0054. Подписи событий кабинета менеджеров](0054-manager-feed-presentation.md).

- [0055. Отдельное право на каталог виджетов](0055-manager-catalog-read.md).

- [0056. Суточная сверка аккаунтов](0056-account-daily-observations.md).

- [0057. Назначение ответственного за сделку по установке](0057-installation-deal-owners.md).
- [0058. Пакетная подписка аккаунта](0058-account-subscriptions.md).
- [0059. Цены виджетов и шаг продления теста](0059-manager-product-tariffs.md).

- [0060. Две проверки лимита подписки](0060-subscription-seat-checks.md).
- [0061. Проверка установки при смене эпизода](0061-installation-review-continuity.md).
- [0062. Тариф amoCRM из виджета](0062-widget-account-license.md).
- [0063. Отчёт по звонкам](0063-manager-call-report.md).
- [0064. Фильтры лицензии и портрета](0064-manager-license-portrait-filters.md).
- [0065. Наблюдения установок amoМаркета](0065-amo-market-observations.md).

- [0066. Переавторизация из карточки клиента](0066-client-widget-reauthorization.md).
- [0067. Номера страниц в снимках кабинета менеджеров](0067-manager-snapshot-page-numbers.md).

- [0068. Статистика сделок за период в кабинете менеджеров](0068-manager-pipeline-report.md).
- [0069. Email установщика виджета](0069-installation-installer-email.md).
- [0070. Способ продления в списке клиентов](0070-manager-renewal-from-license-history.md).
- [0071. Доступ партнёра и применение промокода](0071-partner-portal.md).
- [0072. Партнёрская подписка на TOP](0072-partner-subscriptions.md).
- [0073. Каталог и контакты администраторов](0073-partner-catalog-admin-contacts.md).
- [0074. Сведения в кабинете партнёра](0074-partner-scope-inventory.md).
- [0075. Администраторы на обоих тарифах](0075-partner-admin-access.md).
- [0076. Установки, диагностика и активность виджетов](0076-widget-lifecycle.md).
- [0077. Лимиты входящих запросов виджетов в Core](0077-widget-rate-limits.md).
- [0078. Подтверждение отключения виджета](0078-widget-disconnect.md).
- [0079. Первые 90 суток «Динамических полей»](0079-dynamic-fields-trial.md).

- [ADR: явные артефакты выпуска Platform V1](platform-v1-release-artifacts.md).
- [0080. Места партнёров в Platform](0080-partner-places.md).

- [0081. Срок действия дополнительных мест](0081-partner-packages.md).
- [0082. Снимок для событий партнёра](0082-partner-notice-snapshot.md).

- [0083. События Соны из браузера](0083-external-widget-observations.md).
