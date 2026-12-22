# PostgreSQL 16 (Alpine, same as before) with the pgvector extension compiled in.
# Staying on Alpine keeps the musl collation of the existing database volume; the
# Debian pgvector/pgvector image would change text sort order and need a REINDEX.
FROM postgres:16.16-alpine3.24@sha256:6d14bd89e560af73e76c1ce98b4f1a655b54df8799135d84e857d2b5e9607da8 AS build
ARG PGVECTOR_VERSION=0.8.7
ARG PGVECTOR_COMMIT=f37c13f68b57d2c3472b2214fbcff699d6d34876
# The clang/llvm version must match the one PostgreSQL was built with (for JIT bitcode).
RUN llvm=$(pg_config --configure | grep -o "llvm[0-9][0-9]*" | head -1) \
 && apk add --no-cache --virtual .build build-base "clang${llvm#llvm}" "$llvm" git \
 && git clone --depth 1 --branch v${PGVECTOR_VERSION} https://github.com/pgvector/pgvector.git /tmp/pgvector \
 && cd /tmp/pgvector \
 && test "$(git rev-parse HEAD)" = "$PGVECTOR_COMMIT" \
 && make OPTFLAGS="" \
 && make install DESTDIR=/out

# P1-2: wal-g archives the write-ahead log and takes base backups, for restores to a point in time
# (docs/guides/backup.md#point-in-time-recovery). Built from its tagged source: the released binaries are for glibc.
# Only the S3 storage is compiled in (and fs, which wal-g always has); no cgo, so no brotli, lzo or libsodium.
FROM golang:1.27.5-alpine3.24@sha256:73ccbb50bd7aee45389a12248d61e76f144a841429551fd6208201b535b09868 AS walg
ARG WALG_VERSION=v3.0.10
ARG WALG_COMMIT=c4f30d45e0ff829df1ca68033992e48c16051fcc
ENV GOTOOLCHAIN=local
# x/net: the release's v0.62.0 has CVE-2026-97044; drop the go get once a release has 0.64 or later.
# Go checks every module against its public checksum database.
RUN apk add --no-cache git \
 && git clone --depth 1 --branch ${WALG_VERSION} https://github.com/wal-g/wal-g.git /src \
 && cd /src \
 && test "$(git rev-parse HEAD)" = "$WALG_COMMIT" \
 && go get golang.org/x/net@v0.65.0 \
 && CGO_ENABLED=0 go build -trimpath -tags "disable_grpc_modules grpcnotrace storage_s3" \
      -ldflags "-s -w -X github.com/wal-g/wal-g/cmd/pg.walgVersion=${WALG_VERSION} -X github.com/wal-g/wal-g/cmd/pg.gitRevision=${WALG_COMMIT}" \
      -o /out/wal-g ./main/pg \
 && /out/wal-g --version

FROM postgres:16.16-alpine3.24@sha256:6d14bd89e560af73e76c1ce98b4f1a655b54df8799135d84e857d2b5e9607da8
# Security updates released after the pinned base image. Deployments pin the built image by digest.
# su-exec replaces gosu, which the base image ships built with an old Go version. The link is in
# another directory, so the old file is really gone from the image and not only covered by the link.
# jq: the restore picks a base backup from wal-g's JSON list.
RUN apk upgrade --no-cache && apk add --no-cache su-exec jq \
 && rm /usr/local/bin/gosu && ln -s /sbin/su-exec /usr/bin/gosu \
 && gosu postgres true
COPY --from=build /out/usr/local/lib/postgresql/ /usr/local/lib/postgresql/
COPY --from=build /out/usr/local/share/postgresql/extension/ /usr/local/share/postgresql/extension/
COPY --from=walg /out/wal-g /usr/local/bin/wal-g
COPY wal-backup.sh /usr/local/bin/wal-backup
COPY pitr-restore.sh /usr/local/bin/pitr-restore
