# Phase 12.4 load and failure test tool. Test clusters only; never part of a release.
# Build context: repository root.
FROM golang:1.26.12-alpine3.24@sha256:f473c015711368d851c672cbbffac9492ca04923772cac4ca142e41a1c18f183 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY pkg ./pkg
COPY loadtest ./loadtest
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/loadtest ./loadtest

FROM alpine:3.24.4@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
RUN apk upgrade --no-cache
COPY --from=build /out/loadtest /usr/local/bin/loadtest
USER 65534:65534
# Waits for commands (kubectl exec); exits on SIGTERM.
ENTRYPOINT ["sh", "-c", "trap 'exit 0' TERM; while :; do sleep 3600 & wait $!; done"]
