# ---- build stage ----
FROM golang:1.23-alpine AS build
WORKDIR /src

# Cache deps first.
COPY go.mod go.sum ./
RUN go mod download

# Build a fully static binary (no CGO) so it runs on a scratch image.
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" \
    -o /out/coinkeep ./cmd/server

# ---- runtime stage ----
FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build /out/coinkeep /app/coinkeep
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/app/coinkeep"]
