FROM golang:1.22-alpine AS builder

WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
    -ldflags="-s -w" \
    -o /orchestrator \
    ./services/orchestrator/

FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=builder /orchestrator /orchestrator

USER nonroot:nonroot
EXPOSE 8080

ENTRYPOINT ["/orchestrator"]
