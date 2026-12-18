# Build
# Empty TARGET* values build for the builder itself.
ARG BUILDPLATFORM
# Pinned by digest so the same source builds the same image. The tag is kept
# beside it for readability and is not what resolves.
FROM --platform=$BUILDPLATFORM golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS build
WORKDIR /go/src/github.com/ccharon/echoip

# Modules first, so this layer is reused until go.mod or go.sum change.
COPY go.mod go.sum ./
RUN go mod download
COPY . .

# Cross compiled from the builder platform, so nothing is emulated.
ARG TARGETOS TARGETARCH
ARG VERSION=dev

# Must build without cgo because libc is unavailable in runtime image
ENV CGO_ENABLED=0
# -trimpath keeps the builder paths out of the binary. -s -w leave out the
# symbol table and the DWARF debug data, a third of its size. Stack traces and
# profiles still name functions and lines, which come from the pclntab.
# nethttpomithttp2 leaves the HTTP/2 code of net/http out, 600 KB. The server
# has no TLS and so only ever speaks HTTP/1.1, nginx in front does HTTP/2 to
# the browsers. Only the MaxMind download loses it, a few requests per check.
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH go build -tags nethttpomithttp2 -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /out/echoip ./cmd/echoip

# The runtime image has no shell to create the data directory, and the
# unprivileged user needs to own it.
RUN mkdir /data

# Run
FROM scratch
EXPOSE 8080

# Needed to reach the MaxMind download endpoint over TLS
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /out/echoip /opt/echoip/
COPY --from=build --chown=65532:65532 /data /opt/echoip/data

# Nothing here needs root. A named volume inherits the ownership of the
# directory it covers, so the databases stay writable.
USER 65532:65532

WORKDIR /opt/echoip
VOLUME /opt/echoip/data
ENTRYPOINT ["/opt/echoip/echoip", "-a", "data/GeoLite2-ASN.mmdb", "-c", "data/GeoLite2-City.mmdb", "-r", "-C", "1000", "-H", "X-Real-IP"]
