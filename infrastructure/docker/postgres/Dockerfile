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

FROM postgres:16.16-alpine3.24@sha256:6d14bd89e560af73e76c1ce98b4f1a655b54df8799135d84e857d2b5e9607da8
# Security updates released after the pinned base image. Deployments pin the built image by digest.
# su-exec replaces gosu, which the base image ships built with an old Go version. The link is in
# another directory, so the old file is really gone from the image and not only covered by the link.
RUN apk upgrade --no-cache && apk add --no-cache su-exec \
 && rm /usr/local/bin/gosu && ln -s /sbin/su-exec /usr/bin/gosu \
 && gosu postgres true
COPY --from=build /out/usr/local/lib/postgresql/ /usr/local/lib/postgresql/
COPY --from=build /out/usr/local/share/postgresql/extension/ /usr/local/share/postgresql/extension/
