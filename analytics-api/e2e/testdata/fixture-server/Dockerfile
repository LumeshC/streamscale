# Build context: repository root.
FROM golang:1.23-alpine AS build
WORKDIR /src
COPY analytics-api/e2e/testdata/fixture-server/main.go ./main.go
RUN CGO_ENABLED=0 go build -o /fixture-server ./main.go

FROM alpine:3.20
COPY --from=build /fixture-server /usr/local/bin/fixture-server
COPY testdata/extraction /fixtures
ENV FIXTURE_DIR=/fixtures
EXPOSE 80
ENTRYPOINT ["/usr/local/bin/fixture-server"]
