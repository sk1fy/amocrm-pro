# Локальный запуск и перенос Workforce

Без дополнительных файлов `WORKFORCE_MODE=off`. Для пилота используйте отдельный
проект Compose и ровно один файл размещения. Основной `docker-compose.yml` даёт
Core API, worker, PostgreSQL и мигратор Core. Общий файл Workforce добавляет
отдельный PostgreSQL 17, том, мигратор и выдачу прав. Сеть adminlink остаётся
внутри проекта. Пароли разработки и `sslmode=disable` допустимы только на
изолированном локальном стенде. Порты БД Workforce и gRPC наружу не публикуются.

| Режим | API вызывает | Исполнитель очереди и владелец пула Workforce | Доступ в amoCRM и Platform |
| --- | --- | --- | --- |
| embedded | worker:9094 | worker | worker |
| grpc | workforce:9093 | workforce | worker:9094 через WorkforceGateway |

В обоих режимах сохраняйте одну реплику worker и одного исполнителя очереди.
`WORKFORCE_DB_MAX_CONNS` по умолчанию равен 5. API не получает DSN Workforce.
В режиме grpc у standalone есть лишь свой DSN и mTLS identity. Секреты OAuth,
ключи шифрования, ключ подписи доступа и DSN Core остаются у Core.

## Подготовить доступ

Нужны Go, OpenSSL с Ed25519, Compose с поддержкой `!override` и тестовая
[Platform](platform-v1.md) с настроенной доставкой lifecycle и HTTPS перед
публичным listener. Выполните команды из корня проекта в чистом окружении
без рабочих DSN и ключей. Замените домены примера. Укажите точные HTTPS origins
без пути, доступные из контейнеров, с доверенной цепочкой TLS.

```sh
export WORKFORCE_DEV_DIR="$PWD/tmp/workforce"
export WORKFORCE_UID="$(id -u)" WORKFORCE_GID="$(id -g)"
export WORKFORCE_PLATFORM_ACCESS_ORIGIN=https://platform.example.invalid
export PLATFORM_DEV_CERTS_DIR="$PWD/tmp/platform-certs"
export PLATFORM_ACTIVATION_ORIGIN=https://platform-internal.example.invalid:8443
export PLATFORM_DELIVERY_ORIGIN="$PLATFORM_ACTIVATION_ORIGIN"
export PUBLIC_BASE_URL=https://hooks.example.invalid
export CORE_PLATFORM_ACCESS_PROOF_KID=workforce-dev
export WORKFORCE_DB_NAME=amocrm_workforce
```

В `$PLATFORM_DEV_CERTS_DIR/core` нужен уже выпущенный для Platform комплект `ca.crt`, `tls.crt`, `tls.key`. Его получают только API и worker. Укажите доступный из контейнеров адрес внутреннего mTLS listener Platform с именем из SAN. Публичный адрес проверки лицензии указывается отдельно. Для чистого локального стенда сертификаты обеих сторон Platform создаются командой `go run ./cmd/service-certs --platform "$PLATFORM_DEV_CERTS_DIR"` до запуска Platform. Для готового стенда используйте его существующий комплект.

Один раз создайте новый комплект в пустом каталоге. Не перезаписывайте ключ,
пока Platform проверяет его по текущему kid.

```sh
(
  set -eu
  umask 077
  mkdir -p "$PWD/tmp"
  mkdir "$WORKFORCE_DEV_DIR"
  mkdir "$WORKFORCE_DEV_DIR/core" "$WORKFORCE_DEV_DIR/platform"
  go run ./cmd/service-certs "$WORKFORCE_DEV_DIR/identities"
  openssl genpkey -algorithm ED25519 -out "$WORKFORCE_DEV_DIR/core/access-proof.key"
  openssl pkey -in "$WORKFORCE_DEV_DIR/core/access-proof.key" -pubout \
    -out "$WORKFORCE_DEV_DIR/platform/access-proof.pub"
)
```

Смонтируйте на Platform только каталог `$WORKFORCE_DEV_DIR/platform` в
`/access-keys:ro` с правом чтения пользователя Platform. Добавьте в карту
`PLATFORM_ACCESS_PROOF_PUBLIC_KEYS` запись
`{"workforce-dev":"/access-keys/access-proof.pub"}`, сохранив остальные ключи.
Перезапустите тестовую Platform. Закрытый ключ PKCS#8 доступен только worker.
Он подписывает запрос `GET /v1/access/{account}/{product}`. При отсутствии
действующего срока, отказе Platform или ошибке проверки доступ закрыт.
Таймаут запроса составляет 2 секунды. Синхронизируйте часы.

Сертификаты для RPC действуют 30 дней. API получает identity `core`, worker
получает `gateway` с SAN `worker`, standalone получает `workforce`. При ротации
замените все три комплекта согласованно с перезапуском процессов. Для другого
сервера нужны свой CA, корректные DNS SAN и SPIFFE URI, маршрутизация, firewall
и TLS к PostgreSQL. Не переносите локальные ключи на другой хост.

## Запустить и проверить

Функция ниже выбирает один набор файлов. При установленном плагине можно
заменить `docker-compose` на `docker compose`. Оставьте свободными локальные
порты Core или задайте переменные портов из основного файла.

```sh
workforce_compose() {
  local placement="$1"
  shift
  docker-compose --env-file /dev/null -p amocrm-workforce \
    -f docker-compose.yml -f docker-compose.workforce.yml \
    -f "docker-compose.workforce-$placement.yml" "$@"
}
workforce_compose embedded config --quiet
workforce_compose grpc config --quiet
workforce_compose embedded up -d --build
workforce_compose embedded ps -a
```

Дождитесь успешного завершения `migrate`, `migrate-workforce` и `workforce-grants`.
Миграции Core включают 48 и 49. Мигратор продукта от имени `workforce_owner`
читает только `/migrations/workforce`. Скрипт [grants.sql](../../deploy/workforce/grants.sql)
даёт `workforce_runtime` явные права на таблицы приложения. Изменять схему,
читать `schema_migrations` и подключаться к Core через этот DSN нельзя.
[init.sql](../../deploy/workforce/init.sql) предназначен только для первого
запуска пустого выделенного кластера.

```sh
curl -fsS "http://127.0.0.1:${API_MANAGEMENT_PORT:-8082}/components/workforce/ready"
curl -fsS "http://127.0.0.1:${WORKER_HEALTH_PORT:-8081}/components/workforce/ready"
curl -fsS "http://127.0.0.1:${WORKER_HEALTH_PORT:-8081}/components/workforce"
```

Readiness проверяет доступность компонентов. Лицензию проверяйте отдельно
свежим JWT виджета на [bootstrap](../../api/workforce-openapi.yaml) каждого
подключённого продукта. Проверьте сопоставление `rkrs_work_schedule` с
`workforce-schedule` и `rkrs_lead_distribution` с `workforce-distribution`,
активную установку и срок на Platform. Миграции сами не активируют распределение.
Начните с [shadow в Core](workforce-core.md) и проверьте [очередь](workforce-queue.md).
При отозванном доступе запрос должен завершиться отказом.

## Переключить размещение и вернуть обратно

Закройте входящий трафик, дождитесь завершения назначений и проверьте спорные
результаты по инструкции Core. Сделайте согласованную копию БД по разделу ниже.
Оставьте неизменными проект Compose, тома, версии схем, владельцев активаций
и адрес API виджета. Для перехода на grpc используйте тот же исходный код.

```sh
workforce_compose embedded stop api worker
workforce_compose grpc up -d --build
workforce_compose grpc exec -T workforce wget -qO- http://127.0.0.1:8093/ready
workforce_compose grpc exec -T workforce wget -qO- http://127.0.0.1:8093/components
```

Дождитесь готовности обоих RPC-направлений. Повторите проверки API и worker,
сравните версии настроек, состояния очереди и результат повтора сохранённой
команды с тем же ID. На `:8093` также есть `/live` и `/metrics`. Счётчик
`workforce_queue_ticks_total` находится у текущего исполнителя. Верните трафик
после проверок. При недоступности standalone автоматического перехода нет.

Для возврата снова остановите трафик и дождитесь завершения операций.
Уберите остановленный контейнер standalone, сохранив том БД.

```sh
workforce_compose grpc stop api workforce worker
workforce_compose grpc rm -f workforce
workforce_compose embedded up -d --build
```

Повторите те же проверки. Не используйте `down -v`, миграции вниз или
параллельный запуск двух исполнителей для смены размещения.

## Резервная копия и восстановление

Остановите все источники записи, включая внешние процессы Core. При закрытом
входящем трафике остановите процессы текущего режима, оставив обе БД запущенными.
Для grpc в примере задайте `mode=grpc` и остановите также `workforce`.
Используйте утилиты из соответствующих контейнеров БД. Укажите в
`core_db` текущее имя БД Core из DSN, включая смену имени после восстановления.

```sh
mode=embedded
core_db=amocrm
if [ "$mode" = grpc ]; then
  workforce_compose "$mode" stop api workforce worker
else
  workforce_compose "$mode" stop api worker
fi
backup="$(mktemp -d "$WORKFORCE_DEV_DIR/backup.XXXXXXXX")"
(
  set -eu
  umask 077
  workforce_compose "$mode" exec -T postgres \
    pg_dump -Fc -U "${POSTGRES_USER:-amocrm}" -d "$core_db" > "$backup/core.dump"
  workforce_compose "$mode" exec -T workforce-postgres \
    pg_dump -Fc -U workforce_owner -d "$WORKFORCE_DB_NAME" > "$backup/workforce.dump"
  for archive in "$backup"/*.dump; do
    workforce_compose "$mode" exec -T workforce-postgres pg_restore -l < "$archive" >/dev/null
  done
)
```

Сохраните обе копии в защищённом хранилище с версией кода, значением
`WORKFORCE_DB_NAME` и временем остановки. Отдельно сохраните ключи шифрования
Core. Для проверки восстановления создайте новые БД. Следующий пример
рассчитан на штатный локальный DSN Core из базового Compose. При ошибке
остановитесь, оставьте исходные БД без изменений.

```sh
(
  set -eu
  workforce_compose "$mode" exec -T workforce-postgres \
    createdb -U wf_admin -O workforce_owner wf_restore
  workforce_compose "$mode" exec -T workforce-postgres \
    pg_restore --exit-on-error --no-owner --no-acl -U workforce_owner \
    -d wf_restore < "$backup/workforce.dump"
  workforce_compose "$mode" exec -T postgres createdb -U amocrm core_restore
  workforce_compose "$mode" exec -T postgres \
    pg_restore --exit-on-error --no-owner -U amocrm -d core_restore < "$backup/core.dump"
  export WORKFORCE_DB_NAME=wf_restore
  workforce_compose "$mode" run --rm --no-deps workforce-grants
  workforce_compose "$mode" exec -T workforce-postgres \
    psql -X -v ON_ERROR_STOP=1 -U workforce_runtime -d wf_restore \
    -c 'SELECT state,count(*) FROM workforce_entries GROUP BY state'
)
```

Сверьте версии миграций, команды и публикации, UUID владельцев, квитанции,
незавершённые назначения и актуальное состояние amoCRM. Восстановление
снимка не отменяет PATCH в CRM. Если после снимка шли записи, до включения
исполнителя разберите расхождения с Core и журналом CRM, исключите повторную
отправку и проверьте актуальность OAuth и lifecycle. Не очищайте leases,
квитанции или идентификаторы команд. Для проверочного восстановления
оставьте исходные DSN. Для согласованного переключения на восстановленную
пару экспортируйте оба значения в окружении запуска и сохраните их для
следующих запусков.

```sh
export WORKFORCE_DB_NAME=wf_restore
export DATABASE_URL='postgres://amocrm:amocrm@postgres:5432/core_restore?sslmode=disable'
workforce_compose "$mode" up -d --build
```

Повторите проверки готовности, доступа и очереди перед открытием трафика.
