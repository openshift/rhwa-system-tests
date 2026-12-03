ARG GO_IMAGE=docker.io/library/golang:1.26.5
FROM ${GO_IMAGE} AS builder
WORKDIR /src
COPY go.mod go.sum ./
COPY vendor/ vendor/
COPY internal/ internal/
COPY watcher-test/producer.go cmd/watcher-test-producer/main.go
RUN CGO_ENABLED=0 GOOS=linux go build -mod=vendor -trimpath -o /producer ./cmd/watcher-test-producer
FROM scratch
COPY --from=builder /producer /producer
USER 0:0
ENTRYPOINT ["/producer"]
CMD ["serve"]
