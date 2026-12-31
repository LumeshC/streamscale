# Build context: repository root.
FROM golang:1.26.12-alpine3.24@sha256:f473c015711368d851c672cbbffac9492ca04923772cac4ca142e41a1c18f183 AS build
WORKDIR /src
COPY analytics-api/e2e/testdata/fixture-server/*.go analytics-api/e2e/testdata/fixture-server/guide_sites.json ./
RUN CGO_ENABLED=0 go build -o /fixture-server main.go sites.go guide.go

FROM alpine:3.24.4@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
COPY --from=build /fixture-server /usr/local/bin/fixture-server
COPY testdata/extraction /fixtures
ENV FIXTURE_DIR=/fixtures
EXPOSE 80
ENTRYPOINT ["/usr/local/bin/fixture-server"]
