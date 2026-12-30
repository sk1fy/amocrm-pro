# Workforce в Core. Доставка и переключение распределителя

Распределение `rkrs_lead_distribution` по умолчанию выключено. Миграция Core
49 не создаёт владельцев и не выдаёт доступ. Установка графиков отдельная.
Эта инструкция относится только к Core DB. Выполняйте запросы через `psql`
с включённым `ON_ERROR_STOP` и переменными `installation` (UUID) и `account`
(числовой ID конкретного пилота).

## Подготовка

1. Примените миграции Core до 49 включительно и миграции собственной БД Workforce.
   Обновите API и все workers до начала приёма событий Workforce. Старый parser
   не знает `core-workforce-v1`. Проверьте подключение продукта, корректную
   установку, OAuth, лицензию, права интеграции читать весь этап и менять
   ответственного. [Подписка amoCRM](https://www.amocrm.ru/developers/content/crm_platform/webhooks-api) должна включать `add_lead`, `status_lead`,
   `update_lead`, `responsible_lead`, `delete_lead`, `restore_lead`.
2. Получите из Core точную область пилота. Запрос должен вернуть одну строку.
   Команда `\gset` сохраняет результат в переменные текущего сеанса.

```sql
\set ON_ERROR_STOP on
SELECT i.integration_id AS integration, c.generation, c.authorization_sequence
FROM installations i
JOIN integrations g ON g.id=i.integration_id AND g.status='active'
JOIN platform_lifecycle_integrations m ON m.integration_id=i.integration_id
JOIN platform_lifecycle_cursors c ON c.installation_id=i.id AND NOT c.closed
WHERE i.id=:'installation' AND i.account_id=:'account' AND i.status='active'
  AND m.product_code='rkrs_lead_distribution'
  AND widget_work_enabled(i.id,i.integration_id)
\gset
```

3. Включите capability для **интеграции** и создайте наблюдателя только для
   выбранной установки. Проверьте, что изменение capability для всех установок
   интеграции согласовано. Квитанции создаются только там, где есть владелец.

```sql
INSERT INTO integration_services(integration_id,service_code,enabled)
VALUES (:'integration','workforce-distribution',true)
ON CONFLICT (integration_id,service_code) DO UPDATE SET enabled=true;
```

Запустите штатную сверку подписки `webhook.reconcile` для установки.
После неё следующий запрос проверит наличие всех шести событий.

```sql
BEGIN;
INSERT INTO workforce_owners(installation_id,integration_id,account_id,generation,authorization_sequence,mode)
SELECT id,integration_id,account_id,:'generation',:'authorization_sequence','shadow'
FROM installations
WHERE id=:'installation' AND integration_id=:'integration' AND account_id=:'account'
  AND status='active' AND webhook_status='active'
  AND webhook_settings ?& ARRAY['add_lead','status_lead','update_lead','responsible_lead','delete_lead','restore_lead']
RETURNING owner_id AS shadow_id
\gset
COMMIT;
```

Сохраните группы в виджете, проверьте режим `shadow` и тестовый вход в этап.
Workforce читает CRM и рассчитывает выбор, пропускает отправку PATCH и
показывает результат `shadow`. В этом режиме прежний распределитель может
продолжать работу. Изменения в CRM от прежнего распределителя остаются видимыми.

## Передача права записи

Остановите приём новых назначений у прежнего исполнителя. Дождитесь
завершения его операций и сверки спорных результатов, штатно отзовите активную
привязку. Проверка в Core охватывает `distribution_bindings` и операции этого
Core для всего аккаунта, включая другую интеграцию. Отдельно остановите
независимые внешние обработчики и сценарии, меняющие ответственного.
База Core их не контролирует.

```sql
SELECT id FROM distribution_bindings WHERE account_id=:'account' AND state='active';
SELECT operation_id FROM distribution_lead_guards WHERE account_id=:'account';
SELECT id,lead_id,state FROM workforce_assignment_attempts
WHERE account_id=:'account' AND resolved_at IS NULL;
```

Все три выборки должны быть пусты. Оставьте время на обработку квитанций
наблюдателя. Для переключения укажите актуальный `shadow_id` из предыдущего шага.
При ошибке отмените транзакцию через `ROLLBACK` и проверьте владельцев заново.

```sql
BEGIN;
DELETE FROM workforce_owners
WHERE owner_id=:'shadow_id' AND installation_id=:'installation' AND account_id=:'account'
  AND mode='shadow'
RETURNING owner_id AS retired_id
\gset
INSERT INTO workforce_owners(installation_id,integration_id,account_id,generation,authorization_sequence,mode)
SELECT i.id,i.integration_id,i.account_id,c.generation,c.authorization_sequence,'active'
FROM installations i JOIN platform_lifecycle_cursors c ON c.installation_id=i.id
WHERE i.id=:'installation' AND i.integration_id=:'integration' AND i.account_id=:'account'
  AND i.status='active' AND NOT c.closed AND widget_work_enabled(i.id,i.integration_id)
  AND c.generation=:'generation' AND c.authorization_sequence=:'authorization_sequence'
RETURNING owner_id AS active_id, created_at AS active_since
\gset
COMMIT;
```

Убедитесь, что режим виджета стал `active`. При смене поколения установки или
авторизации нужна новая активация с актуальной областью. Каждый владелец
получает новый UUID. События и решения прежнего владельца нельзя перенести в
новый режим. Запоздалые входы до времени активации и уведомления без времени
или надёжных признаков перехода только инициируют сверку. Восстановление
удалённой сделки (`restore_lead`) обновляет загрузку без выдачи. Исходную загрузку
определяет просмотр всех сделок этапа, включая ручные назначения. Уже
существующие сделки не получают искусственное событие входа. Предел просмотра
составляет 20 страниц по 250 сделок. При превышении предела или неполном
ответе назначение откладывается. Пропуски вебхуков требуют расследования.
Текущий снимок CRM не восстанавливает последовательность переходов.

## Контроль и восстановление

```sql
SELECT state,disposition,count(*),min(created_at) AS oldest
FROM webhook_consumer_receipts
WHERE consumer_id='core-workforce-v1' AND installation_id=:'installation'
GROUP BY state,disposition;
SELECT id,lead_id,state,dispatched_at,response_at,ack_updated_at,observed
FROM workforce_assignment_attempts
WHERE account_id=:'account' AND resolved_at IS NULL;
```

Квитанция доставляется с прежним ID. Аренда длится 45 секунд, вызов ограничен
20 секундами. После 16 неудач квитанция переходит в `blocked`. После устранения
причины можно вернуть в очередь конкретную квитанцию с истощёнными повторами
по переменной `receipt`. При конфликте содержимого сначала разберите причину.

```sql
UPDATE webhook_consumer_receipts
SET state='pending',disposition=NULL,finished_at=NULL,workforce_attempt=0,workforce_ready_at=now()
WHERE id=:'receipt' AND installation_id=:'installation' AND consumer_id='core-workforce-v1'
  AND state='blocked' AND disposition='delivery_exhausted';
```

Перед записью Core проверяет активного получателя, роль и доступ к этапу
для просмотра и редактирования после назначения. Повторный GET проверяет
воронку, этап, ответственного и `updated_at`. У amoCRM между GET и PATCH
остаётся окно для параллельного ручного изменения. Отправляется только
`responsible_user_id`. После фиксации попытки повторный вызов допускает
только чтение. `assigned` требует подтверждения PATCH и последующего GET.
`observed_target` означает совпадение ответственного по GET без доказательства
причины изменения. После десяти минут без подтверждения следующая сверка
пометит операцию `unconfirmed`. Группа продолжит работу, эта сделка останется
под защитой. Для ручной сверки проверьте ID попытки, журнал изменений amoCRM,
время и факт завершения отправителя. При отсутствии доказательств сохраните
блокировку. Не удаляйте квитанции и не повторяйте PATCH вручную.

## Остановка и возврат

Приостановите группы и дождитесь окончания попыток. Для экстренной остановки
новых записей отключите `workforce-distribution` на интеграции с учётом
охвата всех её установок. Уже отправленный PATCH может завершиться позже.
После сверки и при пустом списке незавершённых попыток удалите только
текущего владельца. Убедитесь, что запрос вернул ровно одну запись.

```sql
DELETE FROM workforce_owners
WHERE owner_id=:'active_id' AND installation_id=:'installation' AND account_id=:'account'
RETURNING owner_id;
```

При незавершённой попытке база отклонит удаление. Сначала разберите её с
оператором Core, сохранив свидетельства сверки. Только после успешного
отключения верните прежнего исполнителя. Откат приложения сохраняет схему,
квитанции и результаты. Миграция вниз не предназначена для возврата пилота.
