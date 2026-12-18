# Apache Kafka with the Alpine security updates released after this image. Kafka 4 dropped old
# protocol versions; the Go and Python clients are tested against it (make test-e2e).
# gnupg only checked Kafka's download when the upstream image was built; removing it also removes
# sqlite-libs and 25 other packages Kafka never uses (P0-4: sqlite-libs had a fix not yet built for arm64).
FROM apache/kafka:4.3.2@sha256:852a0d49fc4e656b022e7f23785411802c9a088c78a7c5e39f33969de9c227a7
USER root
RUN apk upgrade --no-cache && apk del --no-cache gnupg
USER appuser
