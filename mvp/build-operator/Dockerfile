# Build the manager binary.
#
# The build context must be the kalfda repo root (the directory that
# contains mvp/ and git-poc/), because mvp/build-operator/go.mod has
#     replace github.com/kalfda/git-poc => ../../git-poc
# and that relative path must resolve inside the image too: the go.mod
# is copied to /workspace, so git-poc must exist at /git-poc.
#
#   podman build -f mvp/build-operator/Dockerfile -t <img> <repo-root>
FROM golang:1.25 AS builder
ARG TARGETOS
ARG TARGETARCH

WORKDIR /workspace
# the local replace target of github.com/kalfda/git-poc (../../git-poc
# from /workspace), so `go mod download` can follow it
COPY git-poc /git-poc
# Copy the Go Modules manifests
COPY mvp/build-operator/go.mod go.mod
COPY mvp/build-operator/go.sum go.sum
# cache deps before building and copying source so that we don't need to re-download as much
# and so that source changes don't invalidate our downloaded layer
RUN go mod download

# Copy the go source
COPY mvp/build-operator/cmd/main.go cmd/main.go
COPY mvp/build-operator/api/ api/
COPY mvp/build-operator/internal/ internal/

# Build
# the GOARCH has not a default value to allow the binary be build according to the host where the command
# was called. For example, if we call make docker-build in a local env which has the Apple Silicon M1 SO
# the BUILDPLATFORM arg will be linux/arm64 when for Apple x86 it will be linux/amd64. Therefore,
# by leaving it empty we can ensure that the container and binary shipped on it will have the same platform.
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -a -o manager cmd/main.go

# Use distroless as minimal base image to package the manager binary
# Refer to https://github.com/GoogleContainerTools/distroless for more details
FROM gcr.io/distroless/static:nonroot
WORKDIR /
COPY --from=builder /workspace/manager .
USER 65532:65532

ENTRYPOINT ["/manager"]
