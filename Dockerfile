# Stage 1: Builder
FROM golang:1.24-alpine AS builder
WORKDIR /app

# Copy vendored modules and go.mod first to leverage caching
COPY go.mod go.sum ./
COPY vendor ./vendor

# Copy rest of the source code
COPY . .

# Build the binary using vendored dependencies
RUN go build -mod=vendor -o server ./cmd/app

# Stage 2: Minimal runtime
FROM alpine:latest
WORKDIR /app

# Copy only the binary
COPY --from=builder /app/server /app/server

# Configs will be mounted as volume at runtime
# DO NOT commit credentials to the image!

# Install tzdata if needed
RUN apk add --no-cache tzdata ca-certificates

ENTRYPOINT ["/app/server"]
