# syntax=docker/dockerfile:1.7

ARG GO_VERSION=1.26.12
ARG ALPINE_VERSION=3.21

FROM golang:${GO_VERSION}-alpine AS dependencies

ENV CGO_ENABLED=0 \
    GOFLAGS=-mod=readonly

WORKDIR /src

RUN apk add --no-cache ca-certificates git

COPY go.mod go.sum ./

RUN go mod download

FROM dependencies AS source

ARG BUILD_REVISION=unknown

RUN echo "$BUILD_REVISION" > /build-revision

COPY . .

FROM source AS openapi-test

RUN go test -count=1 ./api

FROM dependencies AS test-base

ARG BUILD_REVISION=unknown

RUN echo "$BUILD_REVISION" > /build-revision

ENV CGO_ENABLED=1

RUN apk add --no-cache build-base

COPY . .

FROM test-base AS integration-test

ENTRYPOINT ["go", "test"]
# Packages share a resettable test database and a global advisory lock. Run
# packages sequentially; concurrency/race scenarios inside each suite remain on.
CMD ["-race", "-p=1", "-count=1", "-v", "./cmd/api", "./internal/services/leadstatus", "./internal/corepolicy", "./internal/companyentry", "./internal/distribution", "./internal/activitybridge", "./internal/widgetlimit", "./internal/integrations", "./internal/jobs", "./internal/maintenance", "./internal/oauth", "./internal/taskcontrol", "./internal/platform/migrations", "./internal/platform/postgres", "./internal/transport/httpserver", "./internal/webhook", "./internal/widgetapi", "./internal/widgetauth", "./internal/widgetcors", "./internal/adminread", "./internal/admincommand", "./internal/admincrm", "./internal/companycrm", "./cmd/worker"]

FROM alpine:${ALPINE_VERSION} AS runtime

ARG BUILD_REVISION=unknown
LABEL org.opencontainers.image.revision=$BUILD_REVISION

RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S -g 10001 app \
    && adduser -S -D -H -u 10001 -G app app

WORKDIR /app

USER app

FROM source AS migrate-build

# Declare in each build stage for classic Docker builder compatibility.
ARG BUILD_REVISION=unknown

RUN go build -trimpath -ldflags="-s -w -X github.com/sk1fy/amocrm-pro/internal/buildinfo.Revision=${BUILD_REVISION}" -o /out/amocrm-migrate ./cmd/migrate

FROM runtime AS migrate

COPY --from=migrate-build --chown=app:app /out/amocrm-migrate /usr/local/bin/amocrm-migrate
COPY --from=migrate-build --chown=app:app /src/migrations /migrations

ENV MIGRATIONS_DIR=/migrations

ENTRYPOINT ["/usr/local/bin/amocrm-migrate"]
CMD ["up"]

FROM runtime AS platform-migrate

COPY --from=migrate-build --chown=app:app /out/amocrm-migrate /usr/local/bin/amocrm-migrate
COPY --from=migrate-build --chown=app:app /src/migrations-platform /migrations

ENV MIGRATIONS_DIR=/migrations \
    MIGRATION_TARGET=platform

ENTRYPOINT ["/usr/local/bin/amocrm-migrate"]
CMD ["up"]

FROM source AS platform-lifecycle-build

ARG BUILD_REVISION=unknown

RUN go build -trimpath -ldflags="-s -w -X github.com/sk1fy/amocrm-pro/internal/buildinfo.Revision=${BUILD_REVISION}" -o /out/platform-lifecycle ./cmd/platform-lifecycle

FROM runtime AS platform-lifecycle

COPY --from=platform-lifecycle-build --chown=app:app /out/platform-lifecycle /usr/local/bin/platform-lifecycle

ENTRYPOINT ["/usr/local/bin/platform-lifecycle"]

FROM source AS platform-build

ARG BUILD_REVISION=unknown

RUN go build -trimpath -ldflags="-s -w -X github.com/sk1fy/amocrm-pro/internal/buildinfo.Revision=${BUILD_REVISION}" -o /out/amocrm-platform ./cmd/platform

FROM runtime AS platform

COPY --from=platform-build --chown=app:app /out/amocrm-platform /usr/local/bin/amocrm-platform

EXPOSE 8080 8443

HEALTHCHECK --interval=2s --timeout=2s --start-period=5s --retries=6 \
    CMD wget -q -O /dev/null http://127.0.0.1:8080/ready || exit 1

ENTRYPOINT ["/usr/local/bin/amocrm-platform"]

FROM source AS integrations-build

# Declare in each build stage for classic Docker builder compatibility.
ARG BUILD_REVISION=unknown

RUN go build -trimpath -ldflags="-s -w -X github.com/sk1fy/amocrm-pro/internal/buildinfo.Revision=${BUILD_REVISION}" -o /out/amocrm-integrations ./cmd/integrations

FROM runtime AS integrations

COPY --from=integrations-build --chown=app:app /out/amocrm-integrations /usr/local/bin/amocrm-integrations

ENTRYPOINT ["/usr/local/bin/amocrm-integrations"]

FROM source AS api-build

# Declare in each build stage for classic Docker builder compatibility.
ARG BUILD_REVISION=unknown

RUN go build -trimpath -ldflags="-s -w -X github.com/sk1fy/amocrm-pro/internal/buildinfo.Revision=${BUILD_REVISION}" -o /out/amocrm-api ./cmd/api

FROM runtime AS api

COPY --from=api-build --chown=app:app /out/amocrm-api /usr/local/bin/amocrm-api

EXPOSE 8080 8082 8083

ENTRYPOINT ["/usr/local/bin/amocrm-api"]

FROM source AS worker-build

# Declare in each build stage for classic Docker builder compatibility.
ARG BUILD_REVISION=unknown

RUN go build -trimpath -ldflags="-s -w -X github.com/sk1fy/amocrm-pro/internal/buildinfo.Revision=${BUILD_REVISION}" -o /out/amocrm-worker ./cmd/worker \
    && go build -trimpath -o /out/amo-market-catalog ./cmd/amo-market-catalog

FROM runtime AS worker

COPY --from=worker-build --chown=app:app /out/amocrm-worker /out/amo-market-catalog /usr/local/bin/

EXPOSE 8081

HEALTHCHECK --interval=10s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -q -O /dev/null http://127.0.0.1:8081/live || exit 1

ENTRYPOINT ["/usr/local/bin/amocrm-worker"]

FROM source AS component-build

# Declare in each build stage for classic Docker builder compatibility.
ARG BUILD_REVISION=unknown

RUN go build -trimpath -o /out/task-control-grant ./cmd/task-control-grant \
    && go build -trimpath -ldflags="-s -w -X github.com/sk1fy/amocrm-pro/internal/buildinfo.Revision=${BUILD_REVISION}" -o /out/task-control-runtime-descriptor ./cmd/task-control-runtime-descriptor \
    && go build -trimpath -ldflags="-s -w -X github.com/sk1fy/amocrm-pro/internal/buildinfo.Revision=${BUILD_REVISION}" -o /out/activity ./cmd/activity \
    && go build -trimpath -ldflags="-s -w -X github.com/sk1fy/amocrm-pro/internal/buildinfo.Revision=${BUILD_REVISION}" -o /out/crm-events ./cmd/crm-events \
    && go build -trimpath -ldflags="-s -w -X github.com/sk1fy/amocrm-pro/internal/buildinfo.Revision=${BUILD_REVISION}" -o /out/distribution-grant ./cmd/distribution-grant \
    && go build -trimpath -ldflags="-s -w -X github.com/sk1fy/amocrm-pro/internal/buildinfo.Revision=${BUILD_REVISION}" -o /out/activity-control ./cmd/activity-control \
    && go build -trimpath -ldflags="-s -w -X github.com/sk1fy/amocrm-pro/internal/buildinfo.Revision=${BUILD_REVISION}" -o /out/service-certs ./cmd/service-certs

FROM runtime AS activity
COPY --from=component-build --chown=app:app /out/activity /usr/local/bin/activity
EXPOSE 9091 8091
ENTRYPOINT ["/usr/local/bin/activity"]

FROM runtime AS crm-events
COPY --from=component-build --chown=app:app /out/crm-events /usr/local/bin/crm-events
EXPOSE 9092 8092
ENTRYPOINT ["/usr/local/bin/crm-events"]

FROM runtime AS service-certs
COPY --from=component-build --chown=app:app /out/service-certs /usr/local/bin/service-certs
ENTRYPOINT ["/usr/local/bin/service-certs"]

FROM runtime AS activity-control
COPY --from=component-build --chown=app:app /out/activity-control /usr/local/bin/activity-control
ENTRYPOINT ["/usr/local/bin/activity-control"]

FROM runtime AS task-control-grant
COPY --from=component-build --chown=app:app /out/task-control-grant /usr/local/bin/task-control-grant
ENTRYPOINT ["/usr/local/bin/task-control-grant"]

FROM runtime AS distribution-grant
COPY --from=component-build --chown=app:app /out/distribution-grant /usr/local/bin/distribution-grant
ENTRYPOINT ["/usr/local/bin/distribution-grant"]

FROM runtime AS task-control-runtime-descriptor
COPY --from=component-build --chown=app:app /out/task-control-runtime-descriptor /usr/local/bin/task-control-runtime-descriptor
ENTRYPOINT ["/usr/local/bin/task-control-runtime-descriptor"]

# Explicit private-stand target. The standard worker has no test-only policy or replay CLI.
FROM source AS worker-stand-build
ARG BUILD_REVISION=unknown
RUN go build -tags rakurs_test_stand -trimpath -ldflags="-s -w -X github.com/sk1fy/amocrm-pro/internal/buildinfo.Revision=${BUILD_REVISION}" -o /out/stand/ ./cmd/worker ./cmd/test-disconnect

FROM worker AS worker-stand
COPY --from=worker-stand-build --chown=app:app /out/stand/worker /usr/local/bin/amocrm-worker
COPY --from=worker-stand-build --chown=app:app /out/stand/test-disconnect /usr/local/bin/test-disconnect

FROM source AS workforce-build
ARG BUILD_REVISION=unknown
RUN go build -trimpath -ldflags="-s -w -X github.com/sk1fy/amocrm-pro/internal/buildinfo.Revision=${BUILD_REVISION}" -o /out/workforce ./cmd/workforce

FROM runtime AS workforce
COPY --from=workforce-build --chown=app:app /out/workforce /usr/local/bin/workforce
EXPOSE 9093 8093
HEALTHCHECK --interval=5s --timeout=3s --start-period=5s --retries=6 \
    CMD wget -q -O /dev/null http://127.0.0.1:8093/ready || exit 1
ENTRYPOINT ["/usr/local/bin/workforce"]

FROM test-base AS test

RUN files="$(gofmt -l .)"; \
    if [ -n "$files" ]; then \
        printf 'The following Go files need formatting:\n%s\n' "$files"; \
        exit 1; \
    fi
RUN go vet ./...
RUN go test -race -count=1 ./...
