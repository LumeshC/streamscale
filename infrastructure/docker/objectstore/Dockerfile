# versitygw (S3-compatible object store): the released source, compiled again with a Go version and an x/net
# that have the latest security fixes, plus Alpine's security updates. Once a newer release is built with
# fixed versions, the build stage can go. Change VERSION together with the image below.
FROM golang:1.27.4-alpine3.24@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build
ARG VERSION=v1.12.0
ENV CGO_ENABLED=0 GOTOOLCHAIN=local
WORKDIR /src
# Go checks the source and every module against its public checksum database.
RUN go mod download "github.com/versity/versitygw@$VERSION" && \
    cp -r "$(go env GOMODCACHE)/github.com/versity/versitygw@$VERSION/." . && chmod -R u+w . && \
    go get golang.org/x/net@v0.65.0 && \
    go build -trimpath -ldflags "-s -w -X main.Version=$VERSION" -o /versitygw ./cmd/versitygw

FROM versity/versitygw:v1.12.0@sha256:6c597c8e9f7aa4ea25ebc1c414349949d1b385a08eac84705e1ec2a876bb8158
RUN apk upgrade --no-cache
COPY --from=build /versitygw /usr/local/bin/versitygw
