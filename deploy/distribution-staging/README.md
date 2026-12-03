# Конфигурация распределения на staging

Шаблоны перенесены из серверного аудита 06.10.2026. Это дополнительные
слои к основным compose-файлам, а не самостоятельный стек. Переменные
описаны в [VARIABLES.md](VARIABLES.md); живые значения хранятся вне Git.

Для чистого стенда задайте переменные из [VARIABLES.md](VARIABLES.md) и
[инструкции входа в компанию](../../docs/runbooks/company-entry.md). Проверьте
конфигурацию worker перед запуском:

```sh
docker compose -f docker-compose.yml -f docker-compose.v0.yml \
  -f deploy/company-entry/core-company-entry.yaml \
  -f deploy/distribution-staging/core-distribution.local.yaml config --quiet
```

С тем же набором файлов запускайте worker. Для существующей установки используйте
её действующий overlay company-entry с прежними ключами и адресами. Включите
[публичные маршруты входа](../company-entry/public.locations.conf) в HTTPS-хост
Core и [маршрут проверки пользователя](../company-entry/private.locations.conf)
в приватный HTTPS-хост, доступный TeamOS. Публичный и приватный nginx-шаблоны
распределения находятся в этой папке. Настройка company описана в
[TeamOS backend](https://github.com/sk1fy/team-os-backend/blob/main/deploy/distribution-staging/README.md).

Для nginx разрешено подставлять только перечисленные в VARIABLES.md
переменные: без списка envsubst затронет собственные переменные nginx.
Сначала выполните compose config и nginx -t с сертификатами нужной среды.
Сохраните loopback-порты и ACL приватного моста.

Для новой среды создаются отдельные ключи и сертификаты. При обновлении
существующей среды сохраняйте её ключи шифрования и версии key ring:
не генерируйте их заново во время переноса исходников. Для замены ключей
нужна отдельная согласованная ротация. Миграции уже применены в staging;
проверки up/down выполняются только на изолированных тестовых БД.

Полный комплект Core/nginx находится в amocrm-pro/deploy/distribution-staging,
слой TeamOS — в team-os-backend/deploy/distribution-staging.
