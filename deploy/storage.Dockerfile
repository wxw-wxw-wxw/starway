# Source releases are pinned: do not depend on a moving/removed minio:latest.
FROM golang:1.26.4-bookworm AS build
RUN GOBIN=/out go install github.com/minio/minio@RELEASE.2025-10-15T17-29-55Z
RUN GOBIN=/out go install github.com/minio/mc@RELEASE.2025-08-13T08-35-41Z

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl \
    && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/minio /out/mc /usr/local/bin/
COPY deploy/storage-init.sh deploy/bucket-policy.json /opt/starway/
CMD ["minio", "server", "/data"]
