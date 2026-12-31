# Apache Kafka with the Alpine security updates released after this image. Kafka 4 dropped old
# protocol versions; the Go and Python clients are tested against it (make test-e2e).
# gnupg only checked Kafka's download when the upstream image was built; removing it also removes
# sqlite-libs and 25 other packages Kafka never uses (P0-4: sqlite-libs had a fix not yet built for arm64).
FROM apache/kafka:4.4.0@sha256:833b867a9585a141da455dc2b57431c65cbccb27f11c91f694444cca9f777e0f
USER root
RUN apk upgrade --no-cache && apk del --no-cache gnupg
USER appuser
