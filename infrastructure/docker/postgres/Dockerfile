# PostgreSQL 16 (Alpine, same as before) with the pgvector extension compiled in.
# Staying on Alpine keeps the musl collation of the existing database volume; the
# Debian pgvector/pgvector image would change text sort order and need a REINDEX.
FROM postgres:16-alpine AS build
ARG PGVECTOR_VERSION=0.8.0
# The clang/llvm version must match the one PostgreSQL was built with (for JIT bitcode).
RUN llvm=$(pg_config --configure | grep -o "llvm[0-9][0-9]*" | head -1) \
 && apk add --no-cache --virtual .build build-base "clang${llvm#llvm}" "$llvm" git \
 && git clone --depth 1 --branch v${PGVECTOR_VERSION} https://github.com/pgvector/pgvector.git /tmp/pgvector \
 && cd /tmp/pgvector \
 && make OPTFLAGS="" \
 && make install DESTDIR=/out

FROM postgres:16-alpine
COPY --from=build /out/usr/local/lib/postgresql/ /usr/local/lib/postgresql/
COPY --from=build /out/usr/local/share/postgresql/extension/ /usr/local/share/postgresql/extension/
