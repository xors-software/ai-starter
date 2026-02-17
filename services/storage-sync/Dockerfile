FROM golang:1.22-alpine AS builder

WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
    -ldflags="-s -w" \
    -o /storage-sync \
    ./services/storage-sync/

FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=builder /storage-sync /storage-sync

USER nonroot:nonroot

ENTRYPOINT ["/storage-sync"]
