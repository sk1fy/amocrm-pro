# Документация

Реализованное поведение сверяется с кодом, миграциями и конфигурацией.
ADR фиксируют архитектурные решения; GitHub Issues — scope и backlog.
Датированный отчёт подтверждает только указанную в нём ревизию и окружение.

## С чего начать

- [Архитектура](architecture.md) — процессы, владельцы и основные потоки.
- [Контекст](project-memory/CONTEXT.md) — факты и ограничения.
- [Восстановление работы](project-memory/ROADMAP.md) — фазы и GitHub Issues.
- [Дефекты](project-memory/BUGS.md) — исправления и незавершённая приёмка.
- [ADR](adr/README.md) — принятые решения.
- [Runbooks](runbooks/README.md) — запуск, эксплуатация и интеграция.
- [Спецификации](specs/README.md) — продуктовые и интеграционные контракты.
- [Fixtures](fixtures/) — синтетические примеры для спецификаций и тестов.
- [Публичный API](../api/openapi.yaml).
- [Внутренний API админки](../api/admin-openapi.yaml).
- [Server observability](../deploy/observability/server/README.md).

## Platform V1

- [Контракт](platform-v1-contract.md).
- [Жизненный цикл виджетов](adr/0076-widget-lifecycle.md).
- [Проверка и восстановление доставки событий виджетов](runbooks/widget-lifecycle.md).
- [Локальный запуск и конфигурация](runbooks/platform-v1.md).
- [Company CRM read connector](company-crm-operations.md).
- [Company CRM OpenAPI](../api/company-crm-openapi.yaml).

## Распределение

- [Спецификация](specs/lead-distribution-v1/README.md).
- [Локальная приёмка и внешние проверки](specs/lead-distribution-v1/11-local-acceptance.md).
- [Диагностика админки](runbooks/lead-distribution-admin.md).
- [Наблюдение и подготовка пилота](runbooks/lead-distribution-pilot.md).

## Контроль задач

- [ADR-0038](adr/0038-task-control-hybrid-integration.md) — Core проверяет JWT/установку; правила выдаёт TeamOS.
- [КТ-01.03: настройка и проверки](https://github.com/sk1fy/team-os-backend/blob/main/docs/integrations/task-control-connection.md).

## Проверки и ограничения

- [Сохранённые результаты](verification/README.md).
- [Измерения и аудит безопасности](audits/README.md).

## Поддержка документации

Аудит структуры и локальных ссылок: 22.10.2026. Завершённые планы,
ранние проектные схемы и макеты удалены. Их прежние версии доступны
в истории Git.
Сохранены действующие контракты, инструкции, архитектурные решения,
внешние условия приёмки и измерения, используемые ADR.

Новые результаты небольших изменений фиксировать в PR/Issue/CI.
Отдельный отчёт сохранять, когда он содержит необходимые измерения,
условия приёмки или ограничения, которых нет в действующей документации.
Сырые логи, временные снимки, патчи и checksum-манифесты в `docs/` не хранить.

- [Контроль задач: обновление сервера и приёмка MVP](runbooks/task-control-mvp.md)

- [Вход в компанию из виджетов amoCRM](runbooks/company-entry.md).

- [Проекции Company CRM в Platform](platform-company-operations.md).
