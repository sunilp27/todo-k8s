# ── Build Stage ──────────────────────────────────────────────────────────────
FROM golang:1.22-alpine AS builder

WORKDIR /app

# Copy module files first for Docker layer caching
COPY go.mod go.sum ./
RUN go mod download

# Copy source and build a static binary
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /todo-backend .

# ── Production Stage ────────────────────────────────────────────────────────
FROM gcr.io/distroless/static-debian12

# Copy the compiled binary from the builder
COPY --from=builder /todo-backend /todo-backend

EXPOSE 8080

# distroless runs as nonroot (uid 65534) by default
USER nonroot:nonroot

ENTRYPOINT ["/todo-backend"]
