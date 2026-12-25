# syntax=docker/dockerfile:1
# Go cross-compiles, so both architectures build at native speed.
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
ARG TARGETOS TARGETARCH VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /out/media-depot ./cmd/media-depot

# Nothing but the program and the TLS root certificates.
FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /out/media-depot /media-depot
# A soft limit: makes Go return memory to the system early on small machines.
ENV GOMEMLIMIT=64MiB
USER 1000:1000
EXPOSE 8080
# Liveness only, so a missing drive or internet outage never restarts the container.
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --start-interval=1s CMD ["/media-depot", "healthcheck"]
ENTRYPOINT ["/media-depot"]
