# Runbooks

- [`integrations.md`](integrations.md) — multi-widget provisioning, secret rotation, service grants and disable/restore.
- [`activity-mvp-registration.md`](activity-mvp-registration.md) — регистрация MVP Activity, связь OAuth/установки и проверка сотрудника.
- [`admin-read-api.md`](admin-read-api.md) — optional internal admin read listener, token and actor headers.
- [`admin-commands.md`](admin-commands.md) — команды админки, durable receipts и восстановление.
- [`widget-recovery.md`](widget-recovery.md) — восстановление OAuth, сверка Core и Platform и диагностика ошибок виджетов.
- [`widget-capacity.md`](widget-capacity.md) — widget API limits, fair queue rollout and capacity diagnostics.
- [`amocrm-outbound-budget.md`](amocrm-outbound-budget.md) — исходящие лимиты amoCRM по паре и аккаунту, переопределение для аккаунта и диагностика перегрузки.
- [`migrate-down.md`](migrate-down.md) — guarded full migration rollback.
- [`secrets-rotation.md`](secrets-rotation.md) — ротация application secrets, encryption keys и mTLS identities.
- [`go-vulnerabilities.md`](go-vulnerabilities.md) — Docker govulncheck и проверка обновлений Go-зависимостей.
- [`private-widget-e2e.md`](private-widget-e2e.md) — private integration/browser E2E preconditions and checks.
- [`activity-existing-stack.md`](activity-existing-stack.md) — подключение Activity к уже работающему Core-стеку.
- [`activity-v0.md`](activity-v0.md) — separate service deployment, pilot admission, diagnostics and embedded/gRPC switching.
- [`activity-observability.md`](activity-observability.md) — pilot SLO, scrape overlay, dashboard import and alert rules.
- [`activity-backup-restore.md`](activity-backup-restore.md) — multi-owner dump/restore, RPO/RTO and migration rollback.
- [`activity-module-transfer.md`](activity-module-transfer.md) — moving Activity or CRM Events compute/DB without changing widget origin.
- [`new-product-module.md`](new-product-module.md) — шаблон границ и подключения нового переносимого модуля.

- [Подключение распределения](lead-distribution-connection.md).
- [Виджет распределения](lead-distribution-widget.md).
- [Диагностика распределения](lead-distribution-admin.md).
- [Наблюдение и пилот распределения](lead-distribution-pilot.md).

- [Обновление Core](core-update.md).
- [Контроль задач: запуск и приёмка MVP](task-control-mvp.md).
- [Контроль задач: lifecycle](task-control-lifecycle.md).
- [Контроль задач: приёмка R06](task-control-r06-acceptance.md).
- [Вход в компанию из виджета amoCRM](company-entry.md).
- [Каталог продуктов V1](platform-catalog-v1.md).
- [Выпустить и восстановить Platform V1](platform-v1-release.md).
- [Запустить Platform V1](platform-v1.md).

- [Проверка и восстановление доставки событий виджетов](widget-lifecycle.md).

Runbooks must use sanitized examples and must not contain credentials,
production payloads or environment-specific recovery secrets.
