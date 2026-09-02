# ---- Build stage ----
FROM golang:1.25-alpine AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/go-myip .

# ---- Runtime stage ----
FROM alpine:3.20

RUN apk add --no-cache ca-certificates && \
    addgroup -S app && adduser -S app -G app

WORKDIR /app

COPY --from=builder /out/go-myip ./go-myip
COPY templates ./templates

# geoip/ is where the GeoLite2 databases get downloaded to at runtime; mount
# this as a volume in production so a restart doesn't lose the fallback copy.
RUN mkdir -p geoip && chown -R app:app /app

USER app

EXPOSE 8080

ENTRYPOINT ["./go-myip"]
