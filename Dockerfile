# syntax=docker/dockerfile:1
# Go cross-compiles, so both architectures build at native speed.
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
ARG TARGETOS TARGETARCH VERSION=1.0.0-dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /out/media-depot ./cmd/media-depot
# The licenses of everything compiled into the program.
COPY LICENSE /out/licenses/LICENSE
RUN mkdir /out/licenses/go && cp /usr/local/go/LICENSE /out/licenses/go/ && \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Dir}}{{end}}{{end}}' ./cmd/media-depot | sort -u | \
    while read -r path dir; do mkdir -p "/out/licenses/$path" && cp "$dir"/LICENSE* "/out/licenses/$path/" || exit 1; done

# Nothing but the program, licenses and the TLS root certificates.
FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /out/licenses /licenses
COPY --from=build /out/media-depot /media-depot
# A soft limit: makes Go return memory to the system early on small machines.
ENV GOMEMLIMIT=64MiB
# There is no USER: the program takes over its two mounted folders, which Docker
# creates for root, then switches to user 1000 before doing anything else.
EXPOSE 8080
# Liveness only, so a missing drive or internet outage never restarts the container.
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --start-interval=1s CMD ["/media-depot", "healthcheck"]
ENTRYPOINT ["/media-depot"]
