# syntax=docker/dockerfile:1
FROM golang:1.25-alpine AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ cmd/
COPY internal/ internal/

ARG TARGETOS=linux
ARG TARGETARCH=amd64
# CGO_ENABLED=0 works fine here: modernc.org/sqlite is pure Go (no cgo), and it's
# the whole reason it was picked over mattn/go-sqlite3 (see internal/state).
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
	go build -trimpath -ldflags="-s -w" -o /out/mfp-server ./cmd/server && \
	CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
	go build -trimpath -ldflags="-s -w" -o /out/mfp-migrate ./cmd/migrate

# distroless/static: no shell, but does ship CA certificates, which both binaries
# need for outbound TLS to Postgres and to R2.
FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=builder /out/mfp-server /out/mfp-migrate /usr/local/bin/

USER nonroot:nonroot

# Default to running the server. To run the migrate CLI instead:
#   docker run --rm --entrypoint /usr/local/bin/mfp-migrate <image> -config /etc/misskey-files-proxy/config.yaml -dry-run
ENTRYPOINT ["/usr/local/bin/mfp-server"]
CMD ["-config", "/etc/misskey-files-proxy/config.yaml"]
